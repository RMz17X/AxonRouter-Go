package lebrel

import (
	"bytes"
	json "encoding/json/v2"
	"strings"
)

// extractText reads the assistant's text out of the decrypted response.
//
// The upstream answers a stream of `data:` lines. The text turns arrive in
// the frames carrying a `text_delta` event, each with the delta's text in a
// `delta` field. A frame that does not carry that event is skipped: the
// stream also carries lifecycle frames (the turn's start, its usage, its
// end), and the upstream's own client ignores them.
//
// The upstream's rule, transcribed: a line that starts with `data:` AND
// contains the string `text_delta` contributes its `delta`.
func extractText(plain []byte) string {
	var out strings.Builder
	for _, line := range bytes.Split(plain, []byte("\n")) {
		trimmed := bytes.TrimSpace(line)
		if !bytes.HasPrefix(trimmed, []byte("data:")) {
			continue
		}
		if !bytes.Contains(trimmed, []byte("text_delta")) {
			continue
		}
		payload := bytes.TrimSpace(trimmed[len("data:"):])
		if len(payload) == 0 {
			continue
		}
		var frame struct {
			Delta string `json:"delta"`
		}
		if err := json.Unmarshal(payload, &frame); err != nil {
			continue
		}
		out.WriteString(frame.Delta)
	}
	return out.String()
}
