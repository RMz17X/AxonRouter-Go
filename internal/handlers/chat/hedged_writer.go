package chat

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// hedgedResponseWriter wraps http.ResponseWriter to buffer response headers and initial chunks
// until a candidate claims victory (first HTTP 200). Once claimed, it commits headers and
// flushes streaming data directly to the underlying client writer.
type hedgedResponseWriter struct {
	master       http.ResponseWriter
	coord        *hedgeCoordinator
	candidateIdx int
	header       http.Header
	statusCode   int
	isWinner     bool
	committed    bool
	mu           sync.Mutex
}

func newHedgedResponseWriter(master http.ResponseWriter, coord *hedgeCoordinator, candidateIdx int) *hedgedResponseWriter {
	return &hedgedResponseWriter{
		master:       master,
		coord:        coord,
		candidateIdx: candidateIdx,
		header:       make(http.Header),
	}
}

func (hw *hedgedResponseWriter) Header() http.Header {
	return hw.header
}

func (hw *hedgedResponseWriter) WriteHeader(statusCode int) {
	hw.mu.Lock()
	defer hw.mu.Unlock()
	if hw.committed {
		return
	}
	hw.statusCode = statusCode
	if statusCode == http.StatusOK && hw.coord.commitOnWrite {
		// Queue-bound providers (TokenHarbor) send response headers long
		// before the first token — headers arrive in a ~60s admission
		// tick while content can lag another minute or never come
		// (measured 2026-11-09). Headers are not admission there: record
		// the status and let the first body Write claim the win, so the
		// client rides the first ticket that actually produces output.
		return
	}
	if statusCode == http.StatusOK {
		if hw.coord.claimWin(hw.candidateIdx) {
			hw.isWinner = true
			hw.committed = true
			for k, vv := range hw.header {
				for _, v := range vv {
					hw.master.Header().Add(k, v)
				}
			}
			hw.master.WriteHeader(statusCode)
			if f, ok := hw.master.(http.Flusher); ok {
				f.Flush()
			}
		}
	}
}

func (hw *hedgedResponseWriter) Write(b []byte) (int, error) {
	hw.mu.Lock()
	defer hw.mu.Unlock()
	if !hw.committed {
		if hw.statusCode == 0 {
			hw.statusCode = http.StatusOK
		}
		if hw.statusCode == http.StatusOK {
			if hw.coord.claimWin(hw.candidateIdx) {
				hw.isWinner = true
				hw.committed = true
				for k, vv := range hw.header {
					for _, v := range vv {
						hw.master.Header().Add(k, v)
					}
				}
				hw.master.WriteHeader(hw.statusCode)
				if f, ok := hw.master.(http.Flusher); ok {
					f.Flush()
				}
			}
		}
	}
	if hw.isWinner {
		n, err := hw.master.Write(b)
		if f, ok := hw.master.(http.Flusher); ok {
			f.Flush()
		}
		return n, err
	}
	// Candidate lost or failed: silently discard writes so master stream remains pristine
	return len(b), nil
}

func (hw *hedgedResponseWriter) Flush() {
	hw.mu.Lock()
	defer hw.mu.Unlock()
	if hw.isWinner {
		if f, ok := hw.master.(http.Flusher); ok {
			f.Flush()
		}
	}
}

func (hw *hedgedResponseWriter) Unwrap() http.ResponseWriter {
	return hw.master
}

// hedgeCoordinator tracks candidates racing to complete a request and coordinates
// immediate cancellation of losing candidates once a winner emerges.
type hedgeCoordinator struct {
	mu          sync.Mutex
	winner      int
	cancels     []context.CancelFunc
	wonChan     chan struct{}
	claimedOnce atomic.Bool
	// commitOnWrite defers the win from response headers to the first
	// body bytes (see hedgedResponseWriter.WriteHeader).
	commitOnWrite bool
}

func newHedgeCoordinator(n int) *hedgeCoordinator {
	return newHedgeCoordinatorMode(n, false)
}

func newHedgeCoordinatorMode(n int, commitOnWrite bool) *hedgeCoordinator {
	return &hedgeCoordinator{
		winner:        -1,
		cancels:       make([]context.CancelFunc, n),
		wonChan:       make(chan struct{}),
		commitOnWrite: commitOnWrite,
	}
}

func (c *hedgeCoordinator) setCancel(idx int, cancel context.CancelFunc) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cancels[idx] = cancel
	if c.winner != -1 && c.winner != idx && cancel != nil {
		cancel()
	}
}

func (c *hedgeCoordinator) claimWin(idx int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.winner != -1 {
		return false
	}
	c.winner = idx
	if !c.claimedOnce.Swap(true) {
		close(c.wonChan)
	}
	// Cancel all losing candidates immediately to close their upstream connections
	for i, cancel := range c.cancels {
		if i != idx && cancel != nil {
			cancel()
		}
	}
	return true
}

func (c *hedgeCoordinator) getWinner() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.winner
}

type hedgeCandidateResult struct {
	idx      int
	connID   string
	connName string
	err      error
	duration time.Duration
}

// admissionTimeoutError marks a hedged request whose admission budget ran
// out before any candidate committed. It unwraps to the client-facing
// upstreamError (429, which the error masker turns into a retryable 503),
// so callers can distinguish "the client must retry now" from an ordinary
// fast candidate failure via isAdmissionTimeout.
type admissionTimeoutError struct {
	ue *upstreamError
}

func (e *admissionTimeoutError) Error() string { return e.ue.Error() }
func (e *admissionTimeoutError) Unwrap() error { return e.ue }

func isAdmissionTimeout(err error) bool {
	var ate *admissionTimeoutError
	return errors.As(err, &ate)
}

// hedgeAuthFailFast tracks identical credential failures across one hedged
// run — a single race, or every wave of a waves run (port of OBF's
// FAILFAST_IDENTICAL_AUTH_ERRORS). The same 401/403 sentence from several
// different accounts describes a global upstream condition (IP banned,
// endpoint moved, provider-wide auth outage), not a per-account fault:
// every remaining candidate would answer identically, so the race aborts
// and the last error goes to the caller's classifier instead of the
// sequential loop burning the rest of the pool on it.
type hedgeAuthFailFast struct {
	mu    sync.Mutex
	count map[string]int
}

// hedgeAuthFailFastThreshold is OBF's FAILFAST_IDENTICAL_AUTH_ERRORS default.
const hedgeAuthFailFastThreshold = 3

func newHedgeAuthFailFast() *hedgeAuthFailFast {
	return &hedgeAuthFailFast{count: make(map[string]int)}
}

// record counts one credential failure and reports whether the threshold is
// reached. Called from the single result loop; the mutex keeps that invariant
// cheap to preserve should the loop ever go concurrent. A nil receiver
// never trips: executeHedged always passes a real counter, but a future
// caller must not be able to panic the race by passing nil.
func (t *hedgeAuthFailFast) record(ue *upstreamError) bool {
	if t == nil {
		return false
	}
	if ue == nil || (ue.StatusCode != http.StatusUnauthorized && ue.StatusCode != http.StatusForbidden) {
		return false
	}
	key := fmt.Sprintf("%d\x00%s", ue.StatusCode, extractErrorText(ue.Body))
	t.mu.Lock()
	defer t.mu.Unlock()
	t.count[key]++
	return t.count[key] >= hedgeAuthFailFastThreshold
}

// tripped reports whether the threshold has been reached for any one
// identical credential sentence. The waves runner uses it to stop the
// whole run once the shared counter has proved the condition global,
// instead of re-walking the pool one tripping wave at a time.
func (t *hedgeAuthFailFast) tripped() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, n := range t.count {
		if n >= hedgeAuthFailFastThreshold {
			return true
		}
	}
	return false
}
