package executor

import (
	"bufio"
	"bytes"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"axonrouter/proxy/internal/proxy"
)

type infinallEvent struct {
	text        string
	routedModel string
	contextUsed int
	errMsg      string
	done        bool
}

func infinallParseEventPayload(payload string) (infinallEvent, bool) {
	if payload == "[DONE]" {
		return infinallEvent{done: true}, true
	}
	if strings.HasPrefix(payload, `"`) {
		var text string
		if err := json.Unmarshal([]byte(payload), &text); err == nil {
			return infinallEvent{text: text}, true
		}
		return infinallEvent{}, false
	}
	if !strings.HasPrefix(payload, "{") {
		return infinallEvent{}, false
	}
	var obj struct {
		Type    string `json:"type"`
		Model   string `json:"model"`
		Used    int    `json:"used"`
		Message string `json:"message"`
		Error   any    `json:"error"`
	}
	if err := json.Unmarshal([]byte(payload), &obj); err != nil {
		return infinallEvent{}, false
	}
	switch obj.Type {
	case "model":
		if obj.Model != "" {
			return infinallEvent{routedModel: obj.Model}, true
		}
	case "context":
		return infinallEvent{contextUsed: obj.Used}, true
	case "error":
		msg := obj.Message
		if msg == "" && obj.Error != nil {
			msg = fmt.Sprint(obj.Error)
		}
		if msg == "" {
			msg = payload
		}
		return infinallEvent{errMsg: msg}, true
	}
	return infinallEvent{}, false
}

func infinallScanSSE(r io.Reader, emit func(infinallEvent)) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64<<10), 8<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		data, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		if data == "" {
			continue
		}
		ev, useful := infinallParseEventPayload(data)
		if !useful {
			continue
		}
		if ev.done {
			return nil
		}
		emit(ev)
		if ev.errMsg != "" {
			return nil
		}
	}
	return scanner.Err()
}

func infinallStreamToClient(w http.ResponseWriter, req *Request, upstream io.Reader, requestedModel, responseID string) error {
	hw := proxy.NewHeartbeatWriter(req.Ctx, w, 0)
	defer func() { _ = hw.Close() }()
	flusher := proxy.WriteSSEHeaders(hw)

	created := time.Now().Unix()
	startTime := req.StartTime
	if startTime.IsZero() {
		startTime = time.Now()
	}
	routed := requestedModel

	var emitErr error
	emitChunk := func(delta map[string]any, finish any) error {
		if emitErr != nil {
			return emitErr
		}
		if req.TTFT != nil && *req.TTFT == 0 {
			*req.TTFT = time.Since(startTime).Milliseconds()
		}
		chunk := map[string]any{
			"id":      responseID,
			"object":  "chat.completion.chunk",
			"created": created,
			"model":   routed,
			"choices": []map[string]any{{"index": 0, "delta": delta, "finish_reason": finish}},
		}
		encoded, err := json.Marshal(chunk)
		if err != nil {
			emitErr = err
			return err
		}
		frame := fmt.Appendf(nil, "data: %s\n\n", encoded)
		if _, err := hw.Write(frame); err != nil {
			emitErr = err
			return err
		}
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	}

	var streamErr string
	scanErr := infinallScanSSE(upstream, func(ev infinallEvent) {
		switch {
		case ev.routedModel != "":
			routed = ev.routedModel
		case ev.errMsg != "":
			streamErr = ev.errMsg
		case ev.text != "":
			if req.ResponseBuf != nil {
				_, _ = req.ResponseBuf.Write([]byte(ev.text))
			}
			_ = emitChunk(map[string]any{"content": ev.text}, nil)
		}
	})
	if scanErr != nil {
		_, _ = hw.Write(proxy.BuildStreamErrorBytes(http.StatusBadGateway, "infinall: "+scanErr.Error(), proxy.SSEFormatOpenAI))
		_, _ = hw.Write([]byte("data: [DONE]\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
		return scanErr
	}
	if emitErr != nil {
		return emitErr
	}
	if streamErr != "" {
		_, _ = hw.Write(proxy.BuildStreamErrorBytes(http.StatusBadGateway, "infinall: "+streamErr, proxy.SSEFormatOpenAI))
		_, _ = hw.Write([]byte("data: [DONE]\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
		return proxy.UpstreamFailure(http.StatusBadGateway, "infinall: "+streamErr)
	}

	_ = emitChunk(map[string]any{}, "stop")
	_, err := hw.Write([]byte("data: [DONE]\n\n"))
	if flusher != nil {
		flusher.Flush()
	}
	return err
}

func infinallCollectUpstream(upstream io.Reader, requestedModel string) (text, routed string, ctxUsed int, err error) {
	var sb strings.Builder
	var streamErr string
	routed = requestedModel

	scanErr := infinallScanSSE(upstream, func(ev infinallEvent) {
		switch {
		case ev.routedModel != "":
			routed = ev.routedModel
		case ev.contextUsed > 0:
			ctxUsed = ev.contextUsed
		case ev.errMsg != "":
			streamErr = ev.errMsg
		case ev.text != "":
			sb.WriteString(ev.text)
		}
	})
	if scanErr != nil {
		return "", routed, ctxUsed, proxy.UpstreamFailure(http.StatusBadGateway, "infinall: "+scanErr.Error())
	}
	if streamErr != "" {
		return "", routed, ctxUsed, proxy.UpstreamFailure(http.StatusBadGateway, "infinall run error: "+streamErr)
	}
	return sb.String(), routed, ctxUsed, nil
}

func infinallCollectToClient(w http.ResponseWriter, req *Request, upstream io.Reader, requestedModel, responseID string) error {
	text, routed, ctxUsed, err := infinallCollectUpstream(upstream, requestedModel)
	if err != nil {
		return err
	}
	return infinallWriteCompletionJSON(w, req, text, routed, responseID, ctxUsed)
}

func infinallWriteCompletionJSON(w http.ResponseWriter, req *Request, text, routed, responseID string, ctxUsed int) error {
	completionTokens := max(1, len(text)/4)
	body := map[string]any{
		"id":      responseID,
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   routed,
		"choices": []map[string]any{{
			"index":         0,
			"message":       map[string]any{"role": "assistant", "content": text},
			"finish_reason": "stop",
		}},
		"usage": map[string]any{
			"prompt_tokens":     ctxUsed,
			"completion_tokens": completionTokens,
			"total_tokens":      ctxUsed + completionTokens,
		},
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return proxy.UpstreamFailure(http.StatusInternalServerError, "infinall: marshal response: "+err.Error())
	}
	return jsonResponse(req.Ctx, w, bytes.NewReader(encoded), req.TranslateResp, req.ResponseBuf)
}

func infinallToolTurnToClient(w http.ResponseWriter, req *Request, upstream io.Reader, requestedModel, responseID string, tools []deepSeekToolSpec) error {
	text, routed, ctxUsed, err := infinallCollectUpstream(upstream, requestedModel)
	if err != nil {
		return err
	}

	calls := deepSeekExtractToolCalls(text, tools)
	valid := make([]deepSeekToolRequest, 0, len(calls))
	for _, call := range calls {
		if geminiWebValidToolArguments(tools, call.Name, call.Arguments) {
			valid = append(valid, call)
		}
	}

	if len(valid) > 0 {
		raws := make([]string, 0, len(valid))
		for _, call := range valid {
			raws = append(raws, call.Raw)
		}
		preamble := strings.TrimSpace(deepSeekSurroundingText(text, raws...))
		if req.IsStream {
			return deepSeekWriteStreamedToolCalls(w, req, routed, valid, preamble)
		}
		return deepSeekWriteToolCalls(w, req, routed, valid, preamble)
	}

	if req.IsStream {
		return deepSeekWriteStreamedMessage(w, req, routed, map[string]any{
			"role":    "assistant",
			"content": text,
		}, nil)
	}
	return infinallWriteCompletionJSON(w, req, text, routed, responseID, ctxUsed)
}
