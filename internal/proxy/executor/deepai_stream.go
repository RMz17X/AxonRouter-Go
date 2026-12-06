package executor

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	json "encoding/json/v2"
)

// deepaiStreamBody relays the free lane's plain-text answer as OpenAI SSE
// deltas.
//
// The lane does not speak SSE: it writes raw text in whatever chunk sizes its
// own writer picks, so a multi-byte rune can straddle two reads. Marshalling
// each read straight into a frame turned every straddled rune into U+FFFD, so
// a Chinese or emoji answer arrived visibly corrupted. The carry below is the
// fix: only complete sequences are emitted, and the tail of a split rune waits
// for the next read.
func deepaiStreamBody(
	w http.ResponseWriter,
	flusher http.Flusher,
	body io.Reader,
	id string,
	created int64,
	model string,
) error {
	buf := make([]byte, 512)
	carry := make([]byte, 0, utf8.UTFMax)
	for {
		n, readErr := body.Read(buf)
		if n > 0 {
			text, rest := deepaiSplitUTF8(append(carry, buf[:n]...))
			carry = rest
			if err := deepaiEmitChunk(w, flusher, id, created, model, text, nil); err != nil {
				return err
			}
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				return fmt.Errorf("deepai: read upstream stream: %w", readErr)
			}
			break
		}
	}
	if len(carry) > 0 {
		// A truncated sequence at EOF: emit it rather than swallow the tail.
		// marshal replaces the invalid bytes with U+FFFD, so the loss is visible
		// instead of silent.
		if err := deepaiEmitChunk(w, flusher, id, created, model, string(carry), nil); err != nil {
			return err
		}
	}
	stop := "stop"
	if err := deepaiEmitChunk(w, flusher, id, created, model, "", &stop); err != nil {
		return err
	}
	if _, err := fmt.Fprint(w, "data: [DONE]\n\n"); err != nil {
		return fmt.Errorf("deepai: write done frame: %w", err)
	}
	flusher.Flush()
	return nil
}

// deepaiSplitUTF8 splits b after its last complete UTF-8 sequence and returns
// the printable prefix plus the trailing bytes of a rune that is not complete
// yet. Genuinely invalid bytes are not held back: they decode to U+FFFD either
// way, and waiting for more input would only delay the answer.
func deepaiSplitUTF8(b []byte) (string, []byte) {
	for i := 1; i <= utf8.UTFMax && i <= len(b); i++ {
		last := b[len(b)-i]
		if last < utf8.RuneSelf {
			break // an ASCII byte always ends a sequence
		}
		if !utf8.RuneStart(last) {
			continue // a continuation byte; keep walking back to its start
		}
		if !utf8.FullRune(b[len(b)-i:]) {
			return string(b[:len(b)-i]), b[len(b)-i:]
		}
		break
	}
	return string(b), nil
}

// deepaiEmitChunk writes one chat.completion.chunk frame. An empty content is
// omitted from the delta, which is what makes the terminal frame (finish_reason
// only) carry no whitespace delta.
func deepaiEmitChunk(
	w io.Writer,
	flusher http.Flusher,
	id string,
	created int64,
	model string,
	content string,
	finish *string,
) error {
	delta := map[string]any{}
	if content != "" {
		// json.Marshal rejects invalid UTF-8 outright, so a truncated tail (or
		// a lane that returns mojibake) would abort the stream instead of
		// degrading one character. ToValidUTF8 returns the same string when it
		// is already valid, so the happy path pays nothing.
		delta["content"] = strings.ToValidUTF8(content, "\uFFFD")
	}
	frame := map[string]any{
		"id":      id,
		"object":  "chat.completion.chunk",
		"created": created,
		"model":   model,
		"choices": []any{
			map[string]any{
				"index":         0,
				"delta":         delta,
				"finish_reason": finish,
			},
		},
	}
	raw, err := json.Marshal(frame)
	if err != nil {
		return fmt.Errorf("deepai: marshal stream chunk: %w", err)
	}
	if _, err := fmt.Fprintf(w, "data: %s\n\n", raw); err != nil {
		return fmt.Errorf("deepai: write stream chunk: %w", err)
	}
	flusher.Flush()
	return nil
}
