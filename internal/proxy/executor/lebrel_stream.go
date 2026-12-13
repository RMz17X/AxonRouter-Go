package executor

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"time"

	"axonrouter/proxy/internal/proxy"
)

// lebrelStreamPreamble is the first bytes a streamed Lebrel turn puts on the
// wire.
//
// It is an SSE comment, which every client ignores: it is not an event, so it
// cannot corrupt the answer. It exists so that the turn's first byte does not
// have to wait for the upstream.
//
// The native lane is slow by nature. The reply arrives as one encrypted blob
// after several sequential upstream turns — the initial one plus up to
// lebrelMaxReprompts narration retries — and none of that work produces a
// client byte. Behind Cloudflare, which answers 504 when an origin has not
// responded within ~100 seconds, that silence is what the client sees: a
// status the gateway never chose and never logged. Writing this comment
// commits the response before the first upstream call, so the edge has its
// answer immediately and the client waits on a live stream instead of on a
// pending request.
const lebrelStreamPreamble = ": lebrel turn accepted\n\n"

// openLebrelStream commits the SSE response and writes the preamble.
//
// The returned writer is a heartbeat writer over w: while the upstream work
// runs it emits a keep-alive comment every DefaultHeartbeatInterval, so an
// intermediary never sees an idle connection during a slow turn. Its writes are
// serialized with the frames written later, so the keep-alive and the answer
// cannot interleave inside one SSE line.
//
// Callers must Close it when the stream is finished.
func openLebrelStream(ctx context.Context, w http.ResponseWriter) (*proxy.HeartbeatWriter, error) {
	flusher := proxy.WriteSSEHeaders(w)
	if _, err := io.WriteString(w, lebrelStreamPreamble); err != nil {
		return nil, fmt.Errorf("lebrel: write the stream preamble: %w", err)
	}
	if flusher != nil {
		flusher.Flush()
	}
	return proxy.NewHeartbeatWriter(ctx, w, 0), nil
}

// lebrelStreamFrame builds one streamed chunk.
//
// The chunk is the OpenAI chat-completion chunk: an id, the model, the
// created stamp and one choice carrying the delta.
func lebrelStreamFrame(id string, created int64, model string, delta map[string]any, finish any) map[string]any {
	return map[string]any{
		"id": id, "object": "chat.completion.chunk", "created": created, "model": model,
		"choices": []map[string]any{{"index": 0, "delta": delta, "finish_reason": finish}},
	}
}

// writeLebrelStream writes the streamed answer.
//
// The upstream answers in one decrypted blob, so the stream carries the
// whole reply in a single delta rather than faking a token stream. That is
// the bridge's behaviour, and it is the honest one.
//
// The response is already committed: openLebrelStream wrote the headers and
// the preamble before the upstream was dialled, so this function must not
// write a status of its own.
func writeLebrelStream(w http.ResponseWriter, req *Request, chat *lebrelNativeChat, model string, tools []deepSeekToolSpec) error {
	flusher, _ := w.(http.Flusher)
	id := "chatcmpl-" + lebrelRandomID()
	created := time.Now().Unix()
	prose, calls := lebrelToolCalls(chat.text, tools)
	frames := []map[string]any{
		lebrelStreamFrame(id, created, model, map[string]any{"role": "assistant", "content": ""}, nil),
	}
	if prose != "" {
		frames = append(frames, lebrelStreamFrame(id, created, model, map[string]any{"content": prose}, nil))
	}
	finish := "stop"
	if len(calls) > 0 {
		frames = append(frames, lebrelStreamFrame(id, created, model, map[string]any{"tool_calls": calls}, nil))
		finish = "tool_calls"
	}
	frames = append(frames, lebrelStreamFrame(id, created, model, map[string]any{}, finish))
	for _, frame := range frames {
		encoded, err := json.Marshal(frame)
		if err != nil {
			return fmt.Errorf("lebrel: encode the stream frame: %w", err)
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", encoded); err != nil {
			return fmt.Errorf("lebrel: write the stream frame: %w", err)
		}
		if flusher != nil {
			flusher.Flush()
		}
	}
	if _, err := fmt.Fprint(w, "data: [DONE]"+lebrelFrameSeparator); err != nil {
		return fmt.Errorf("lebrel: write the stream terminator: %w", err)
	}
	return nil
}

// writeLebrelStreamFailure finishes a stream whose turn failed after the
// preamble was already committed.
//
// The status is gone: the client was told 200 the moment the turn started. The
// failure therefore travels in-band, in the shape an OpenAI-compatible client
// already parses for a failed stream, followed by the terminator so the reader
// does not wait on a stream that will never close.
//
// The upstream error is the gateway's own JSON body, so it is relayed as-is.
func writeLebrelStreamFailure(w http.ResponseWriter, upstreamErr *proxy.UpstreamError) {
	flusher, _ := w.(http.Flusher)
	if upstreamErr != nil && len(upstreamErr.Body) > 0 {
		_, _ = fmt.Fprintf(w, "data: %s\n\n", upstreamErr.Body)
		if flusher != nil {
			flusher.Flush()
		}
	}
	_, _ = fmt.Fprint(w, "data: [DONE]"+lebrelFrameSeparator)
	if flusher != nil {
		flusher.Flush()
	}
}
