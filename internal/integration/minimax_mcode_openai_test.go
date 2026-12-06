//go:build integration

package integration

import (
	"net/http"
	"strings"
	"testing"

	json "encoding/json/v2"
)

// The mcode lanes answer in Claude Messages, but the caller that reported the
// leak speaks OpenAI: a /v1/chat/completions client on a minimax-code
// connection. That path is handled by the Claude Messages handlers, which
// translate each upstream event into chat.completion chunks — so the filter has
// to survive the translation, not just the relay.
//
// The unit suite drives handleClaudeMessagesStream directly; these cases go
// through the real router, the real conversion of an OpenAI request body into
// Claude Messages, and the real request-scoped gate, which is where the
// original leak lived.

// mmMarkup is the raw markup the model leaked, split at the byte the capture
// split it: `]<]minim` ends one content_block_delta and `ax[>[...` opens the
// next. Neither frame alone is recognizable, which is why a per-frame reader
// forwarded both.
const (
	mmProse      = "I read the runner."
	mmSplitAt    = "]<]minim"
	mmMarkupTail = `ax[>[<tool_call>]<]minimax[>[<invoke name="read">]<]minimax[>[<file_path>/workspaces/petanian/workers/runner.py]<]minimax[>[</file_path>]<]minimax[>[<intent>Read runner head]<]minimax[>[</intent>]<]minimax[>[<limit>50</limit>]<]minimax[>[</invoke>]<]minimax[>[</tool_call>`
)

// mmClaudeStream is the captured Claude Messages stream, re-serialized through
// the encoder so every embedded quote is escaped correctly.
func mmClaudeStream(t *testing.T) string {
	t.Helper()
	return strings.Join([]string{
		mmEvent(t, "message_start", map[string]any{
			"type": "message_start",
			"message": map[string]any{
				"id": "msg_mcode", "type": "message", "role": "assistant",
				"model": "MiniMax-M3.1-Flash", "content": []any{},
				"usage": map[string]any{"input_tokens": 10, "output_tokens": 1},
			},
		}),
		mmEvent(t, "content_block_start", map[string]any{
			"type": "content_block_start", "index": 0,
			"content_block": map[string]any{"type": "text", "text": ""},
		}),
		mmEvent(t, "content_block_delta", map[string]any{
			"type": "content_block_delta", "index": 0,
			"delta": map[string]any{"type": "text_delta", "text": mmProse + mmSplitAt},
		}),
		mmEvent(t, "content_block_delta", map[string]any{
			"type": "content_block_delta", "index": 0,
			"delta": map[string]any{"type": "text_delta", "text": mmMarkupTail},
		}),
		mmEvent(t, "content_block_stop", map[string]any{"type": "content_block_stop", "index": 0}),
		mmEvent(t, "message_delta", map[string]any{
			"type":  "message_delta",
			"delta": map[string]any{"stop_reason": "end_turn"},
			"usage": map[string]any{"output_tokens": 42},
		}),
		mmEvent(t, "message_stop", map[string]any{"type": "message_stop"}),
	}, "")
}

// mmClaudeJSON is the same reply in one document, the non-streaming shape.
func mmClaudeJSON(t *testing.T) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"id": "msg_mcode_json", "type": "message", "role": "assistant",
		"model": "MiniMax-M3.1-Flash",
		"content": []any{map[string]any{
			"type": "text", "text": mmProse + "\n" + mmSplitAt + mmMarkupTail,
		}},
		"stop_reason": "end_turn",
		"usage":       map[string]any{"input_tokens": 10, "output_tokens": 42},
	})
	if err != nil {
		t.Fatalf("marshal the Claude fixture: %v", err)
	}
	return string(body)
}

func mmEvent(t *testing.T, event string, payload map[string]any) string {
	t.Helper()
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal %s payload: %v", event, err)
	}
	return "event: " + event + "\ndata: " + string(data) + "\n\n"
}

// mmStreamResponder answers as the mavis gateway did: Claude Messages SSE, no
// matter that the caller asked in OpenAI's dialect.
func mmStreamResponder(t *testing.T) http.HandlerFunc {
	stream := mmClaudeStream(t)
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(stream))
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
	}
}

// mmOpenAIBody is an OpenAI chat request that declares a tool. The declaration
// matters twice over: it is what makes the gateway forward an Anthropic `tools`
// array, and it is what opens the MiniMax filter's gate.
func mmOpenAIBody(model string, stream bool) map[string]any {
	body := ChatBody(model, stream)
	body["tools"] = []map[string]any{{
		"type": "function",
		"function": map[string]any{
			"name":        "read",
			"description": "read a file",
			"parameters": map[string]any{
				"type":       "object",
				"properties": map[string]any{"file_path": map[string]any{"type": "string"}},
			},
		},
	}}
	return body
}

// assertNoMCodeMarkup fails when any fragment of the raw markup survived into
// the client's body.
func assertNoMCodeMarkup(t *testing.T, body []byte) {
	t.Helper()
	for _, marker := range []string{"]<]minimax[>[", "<tool_call>", "<invoke name=", "</invoke>", mmSplitAt} {
		if strings.Contains(string(body), marker) {
			t.Errorf("raw MiniMax markup %q reached the client:\n%s", marker, truncate(body))
		}
	}
}

// TestMiniMaxCodeOpenAICompatibleStreamToolCall is the reported case: an
// OpenAI-compatible client on a mcode connection. The markup arrives split
// across two content_block_delta frames, the gateway has to translate the whole
// stream into chat.completion chunks, and the recovered call must arrive as
// delta.tool_calls rather than as prose.
func TestMiniMaxCodeOpenAICompatibleStreamToolCall(t *testing.T) {
	env := newEnv(t)
	upstream := env.NewUpstream(t, mmStreamResponder(t))
	addMCodeConnection(t, env, "conn-mcode-openai-stream", upstream)

	res := env.Post(t, "/v1/chat/completions", mmOpenAIBody("minimax-code/MiniMax-M3.1-Flash", true))
	if res.Status != http.StatusOK {
		t.Fatalf("POST /v1/chat/completions = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}
	if ct := res.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q, want an event stream", ct)
	}
	body := string(res.Body)
	assertNoMCodeMarkup(t, res.Body)
	if !strings.Contains(body, mmProse) {
		t.Errorf("the prose before the markup was dropped:\n%s", body)
	}
	if !strings.Contains(body, `"tool_calls"`) {
		t.Errorf("no delta.tool_calls reached the OpenAI client:\n%s", body)
	}
	if !strings.Contains(body, `"name":"read"`) {
		t.Errorf("the recovered call lost its name:\n%s", body)
	}
	if !strings.Contains(body, "runner.py") {
		t.Errorf("the recovered call lost its argument:\n%s", body)
	}
	if !strings.Contains(body, `"finish_reason":"tool_calls"`) {
		t.Errorf("finish_reason was not retargeted to tool_calls:\n%s", body)
	}

	// The gateway must have spoken Claude Messages upstream: this is the mcode
	// lane, and the tool the OpenAI client declared has to arrive in Anthropic's
	// shape for the model to be able to call it at all.
	sent := upstream.Last(t)
	if got := sent.Model(t); got != "MiniMax-M3.1-Flash" {
		t.Errorf("upstream model = %q, want MiniMax-M3.1-Flash", got)
	}
	if !strings.Contains(string(sent.Body), `"input_schema"`) {
		t.Errorf("the OpenAI tool was not converted into a Claude tool:\n%s", truncate(sent.Body))
	}
}

// TestMiniMaxCodeOpenAICompatibleNonStreamToolCall covers the same client
// without streaming, where the whole reply is one Claude document the gateway
// translates into a chat.completion before the filter sees it.
func TestMiniMaxCodeOpenAICompatibleNonStreamToolCall(t *testing.T) {
	env := newEnv(t)
	upstream := env.NewUpstream(t, JSONResponder(http.StatusOK, mmClaudeJSON(t)))
	addMCodeConnection(t, env, "conn-mcode-openai-json", upstream)

	res := env.Post(t, "/v1/chat/completions", mmOpenAIBody("minimax-code/MiniMax-M3.1-Flash", false))
	if res.Status != http.StatusOK {
		t.Fatalf("POST /v1/chat/completions = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}
	assertNoMCodeMarkup(t, res.Body)

	var completion struct {
		Object  string `json:"object"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content   *string `json:"content"`
				ToolCalls []struct {
					Type     string `json:"type"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	res.Decode(t, &completion)
	if completion.Object != "chat.completion" {
		t.Errorf("object = %q, want chat.completion — the reply must stay OpenAI-shaped", completion.Object)
	}
	if len(completion.Choices) != 1 {
		t.Fatalf("choices = %d, want 1", len(completion.Choices))
	}
	choice := completion.Choices[0]
	if len(choice.Message.ToolCalls) != 1 {
		t.Fatalf("tool_calls = %+v, want the one recovered call", choice.Message.ToolCalls)
	}
	call := choice.Message.ToolCalls[0]
	if call.Function.Name != "read" {
		t.Errorf("tool name = %q, want read", call.Function.Name)
	}
	if !strings.Contains(call.Function.Arguments, "runner.py") {
		t.Errorf("tool arguments = %q, want the captured file path", call.Function.Arguments)
	}
	if choice.FinishReason != "tool_calls" {
		t.Errorf("finish_reason = %q, want tool_calls", choice.FinishReason)
	}
	if choice.Message.Content == nil || !strings.Contains(*choice.Message.Content, mmProse) {
		t.Errorf("content = %v, want the prose before the markup preserved", choice.Message.Content)
	}
}
