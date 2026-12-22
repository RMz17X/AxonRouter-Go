package chat

import (
	"net/http"
	"strings"
	"sync/atomic"
)

// committedResponseWriter wraps http.ResponseWriter to track whether
// response headers have been sent to the client (i.e., WriteHeader or
// first Write has been called). This is used by fallback logic to
// determine if a retry is safe.
type committedResponseWriter struct {
	http.ResponseWriter
	committed int32 // atomic: 1 if headers have been sent
	// stream records that the client asked for an event stream, so a terminal
	// error written before any byte went out can be framed as SSE instead of a
	// bare JSON document the client cannot split into events.
	stream bool
	// responsesClient records whether this request originated from the /v1/responses
	// endpoint, allowing terminal stream errors (e.g. context_length_exceeded) to be
	// emitted as native response.failed events.
	responsesClient bool
	// dataWritten records that a DATA frame reached the client, as opposed to
	// an SSE comment.
	//
	// A comment is not an event: the client reads no answer from it, so a
	// stream that carries nothing but comments can still be served by
	// another account on the same response. The two are different facts and
	// the rotation needs the second one.
	dataWritten int32 // atomic: 1 if a data frame was written
}

func newCommittedResponseWriter(w http.ResponseWriter) *committedResponseWriter {
	return &committedResponseWriter{ResponseWriter: w}
}

func (cw *committedResponseWriter) WriteHeader(code int) {
	atomic.StoreInt32(&cw.committed, 1)
	cw.ResponseWriter.WriteHeader(code)
}

func (cw *committedResponseWriter) Write(b []byte) (int, error) {
	atomic.StoreInt32(&cw.committed, 1)
	if writeCarriesData(b) {
		atomic.StoreInt32(&cw.dataWritten, 1)
	}
	return cw.ResponseWriter.Write(b)
}

// writeCarriesData reports whether a write carries an event rather than a
// comment.
//
// An SSE comment is a line that starts with a colon. A write whose
// non-empty lines ALL start with a colon is comment-only: the client
// ignores every byte of it, so the stream has produced no event yet. Any
// other non-empty line — a `data:` frame, an `event:` line, a bare field —
// marks data written.
func writeCarriesData(b []byte) bool {
	for _, line := range strings.Split(string(b), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if !strings.HasPrefix(trimmed, ":") {
			return true
		}
	}
	return false
}

// IsCommitted returns true if response headers have been sent.
func (cw *committedResponseWriter) IsCommitted() bool {
	return atomic.LoadInt32(&cw.committed) == 1
}

// OnlyPreamble reports that the response was committed but carries no data
// frame — only SSE comments.
//
// The status is gone in that state, but the client has read no answer, so
// the request can still be served on the SAME response by another account.
func (cw *committedResponseWriter) OnlyPreamble() bool {
	return cw.IsCommitted() && atomic.LoadInt32(&cw.dataWritten) == 0
}

// Flush implements http.Flusher if the underlying writer supports it.
func (cw *committedResponseWriter) Flush() {
	if f, ok := cw.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
