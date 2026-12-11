package executor

import (
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"time"

	"axonrouter/proxy/internal/proxy"
)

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
func writeLebrelStream(w http.ResponseWriter, req *Request, chat *lebrelNativeChat, model string) error {
	flusher := proxy.WriteSSEHeaders(w)
	id := "chatcmpl-" + lebrelRandomID()
	created := time.Now().Unix()
	frames := []map[string]any{
		lebrelStreamFrame(id, created, model, map[string]any{"role": "assistant", "content": ""}, nil),
		lebrelStreamFrame(id, created, model, map[string]any{"content": chat.text}, nil),
		lebrelStreamFrame(id, created, model, map[string]any{}, "stop"),
	}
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
