package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"axonrouter/proxy/internal/models"
)

func TestHedgeCoordinator_ClaimWinOnce(t *testing.T) {
	coord := newHedgeCoordinator(2)

	var cand0Canceled, cand1Canceled atomic.Bool
	ctx0, cancel0 := context.WithCancel(context.Background())
	ctx1, cancel1 := context.WithCancel(context.Background())

	go func() {
		<-ctx0.Done()
		cand0Canceled.Store(true)
	}()
	go func() {
		<-ctx1.Done()
		cand1Canceled.Store(true)
	}()

	coord.setCancel(0, cancel0)
	coord.setCancel(1, cancel1)

	// Candidate 0 claims win
	if !coord.claimWin(0) {
		t.Fatal("expected candidate 0 to claim win")
	}

	// Candidate 1 tries to claim win after candidate 0 already won
	if coord.claimWin(1) {
		t.Fatal("expected candidate 1 to fail claiming win after candidate 0 already won")
	}

	// Wait for context cancellation
	time.Sleep(20 * time.Millisecond)

	if cand0Canceled.Load() {
		t.Error("winner candidate 0 context should NOT be canceled")
	}
	if !cand1Canceled.Load() {
		t.Error("losing candidate 1 context MUST be canceled immediately")
	}
	if coord.getWinner() != 0 {
		t.Errorf("expected winner 0, got %d", coord.getWinner())
	}
}

func TestHedgedResponseWriter_WinnerCommitsAndStreams(t *testing.T) {
	rec := httptest.NewRecorder()
	coord := newHedgeCoordinator(2)

	hw0 := newHedgedResponseWriter(rec, coord, 0)
	hw1 := newHedgedResponseWriter(rec, coord, 1)

	hw0.Header().Set("X-Candidate", "0")
	hw0.Header().Set("Content-Type", "text/event-stream")

	hw1.Header().Set("X-Candidate", "1")

	// Candidate 0 writes 200 OK and SSE chunks
	hw0.WriteHeader(http.StatusOK)
	_, _ = hw0.Write([]byte("data: hello\n\n"))

	// Candidate 1 writes data (loser)
	hw1.WriteHeader(http.StatusOK)
	_, _ = hw1.Write([]byte("data: SHOULD NOT BE IN MASTER\n\n"))

	res := rec.Result()
	if res.StatusCode != http.StatusOK {
		t.Errorf("expected 200 OK, got %d", res.StatusCode)
	}
	if res.Header.Get("X-Candidate") != "0" {
		t.Errorf("expected header from candidate 0, got %s", res.Header.Get("X-Candidate"))
	}
	bodyStr := rec.Body.String()
	if bodyStr != "data: hello\n\n" {
		t.Errorf("expected master body to contain only candidate 0 chunks, got: %s", bodyStr)
	}
}

func TestShouldHedgeProvider_DefaultDahl(t *testing.T) {
	h := &ChatHandler{}

	enabled, delay, maxAttempts := h.shouldHedgeProvider("dahl")
	if !enabled {
		t.Error("expected dahl to have hedging enabled by default")
	}
	if delay != 80*time.Millisecond {
		t.Errorf("expected default 80ms delay, got %v", delay)
	}
	if maxAttempts != 2 {
		t.Errorf("expected default 2 max attempts, got %d", maxAttempts)
	}

	otherEnabled, _, _ := h.shouldHedgeProvider("openai")
	if otherEnabled {
		t.Error("expected other providers to not have hedging enabled by default")
	}
}

// gonka24 shares dahl's Gonka-node hedge policy (same cluster software, same
// queue fluctuation profile).
func TestShouldHedgeProvider_DefaultGonka24(t *testing.T) {
	h := &ChatHandler{}

	enabled, delay, maxAttempts := h.shouldHedgeProvider("gonka24")
	if !enabled {
		t.Error("expected gonka24 to have hedging enabled by default")
	}
	if delay != 80*time.Millisecond {
		t.Errorf("expected default 80ms delay, got %v", delay)
	}
	if maxAttempts != 2 {
		t.Errorf("expected default 2 max attempts, got %d", maxAttempts)
	}
}

func TestPickHedgeCandidates(t *testing.T) {
	nameA := "Account A"
	nameB := "Account B"
	nameC := "Account C"
	allConns := []*models.ProviderConnection{
		{ID: "c1", Provider: "dahl", Name: &nameA, IsActive: 1},
		{ID: "c2", Provider: "dahl", Name: &nameB, IsActive: 1},
		{ID: "c3", Provider: "dahl", Name: &nameC, IsActive: 0}, // inactive
	}

	h := &ChatHandler{}
	picked := h.pickHedgeCandidates(allConns, "dahl", "deepseek-v4-flash", 2)
	if len(picked) != 2 {
		t.Fatalf("expected 2 active candidates, got %d", len(picked))
	}
	if picked[0].ID != "c1" || picked[1].ID != "c2" {
		t.Errorf("unexpected candidates picked: %v, %v", picked[0].ID, picked[1].ID)
	}
}

// Gonka nodes get an admission budget like TokenHarbor: their 429s are
// instant, so total silence is a stall, and the budget also moves the race
// to commit-on-first-write (first token wins, not first header).
func TestHedgeAdmissionTimeout_Gonka(t *testing.T) {
	h := &ChatHandler{}
	for _, tt := range []struct {
		provider string
		want     time.Duration
	}{
		{"dahl", 30 * time.Second},
		{"gonka24", 30 * time.Second},
		{"tokenharbor", 90 * time.Second},
		{"deepseek", 0},
	} {
		if got := h.HedgeAdmissionTimeout(tt.provider); got != tt.want {
			t.Errorf("HedgeAdmissionTimeout(%q) = %v, want %v", tt.provider, got, tt.want)
		}
	}
}

func TestHedgeAuthFailFast(t *testing.T) {
	ue := func(status int, msg string) *upstreamError {
		return &upstreamError{
			StatusCode: status,
			Body:       []byte(`{"error":{"message":"` + msg + `"}}`),
		}
	}

	t.Run("three identical credential errors trip the threshold", func(t *testing.T) {
		trips := newHedgeAuthFailFast()
		for i := 0; i < hedgeAuthFailFastThreshold-1; i++ {
			if trips.record(ue(http.StatusUnauthorized, "invalid api key")) {
				t.Fatalf("tripped early at count %d", i+1)
			}
		}
		if !trips.record(ue(http.StatusUnauthorized, "invalid api key")) {
			t.Fatal("expected threshold trip on the third identical error")
		}
	})

	t.Run("different messages never trip", func(t *testing.T) {
		trips := newHedgeAuthFailFast()
		for _, msg := range []string{"bad key", "key revoked", "no project"} {
			if trips.record(ue(http.StatusUnauthorized, msg)) {
				t.Fatal("differing messages must not accumulate into a trip")
			}
		}
	})

	t.Run("status is part of the identity", func(t *testing.T) {
		trips := newHedgeAuthFailFast()
		for i := 0; i < hedgeAuthFailFastThreshold-1; i++ {
			trips.record(ue(http.StatusUnauthorized, "same sentence"))
		}
		if trips.record(ue(http.StatusForbidden, "same sentence")) {
			t.Fatal("401 and 403 with the same text are different conditions")
		}
	})

	t.Run("non-credential statuses are not counted", func(t *testing.T) {
		trips := newHedgeAuthFailFast()
		for i := 0; i < hedgeAuthFailFastThreshold+2; i++ {
			if trips.record(ue(http.StatusTooManyRequests, "rate limited")) {
				t.Fatal("429 must never trip the auth fail-fast")
			}
		}
	})

	t.Run("nil error is a no-op", func(t *testing.T) {
		trips := newHedgeAuthFailFast()
		if trips.record(nil) {
			t.Fatal("nil upstream error must not trip")
		}
	})

	t.Run("tripped reports the shared state", func(t *testing.T) {
		trips := newHedgeAuthFailFast()
		if trips.tripped() {
			t.Fatal("fresh counter must not report tripped")
		}
		for i := 0; i < hedgeAuthFailFastThreshold; i++ {
			trips.record(ue(http.StatusUnauthorized, "invalid api key"))
		}
		if !trips.tripped() {
			t.Fatal("counter at threshold must report tripped")
		}
		var nilTrips *hedgeAuthFailFast
		if nilTrips.tripped() || nilTrips.record(ue(http.StatusUnauthorized, "invalid api key")) {
			t.Fatal("nil counter must never trip")
		}
	})
}

// free-pi's harvested fleet (1.4k+ accounts on prod) gets the tokenharbor
// treatment scaled down: race a fresh slice of the pool instead of waiting
// behind one account that may be an expired harvest.
func TestShouldHedgeProvider_DefaultFreePI(t *testing.T) {
	h := &ChatHandler{}

	enabled, delay, maxAttempts := h.shouldHedgeProvider("fp")
	if !enabled {
		t.Error("expected free-pi to have hedging enabled by default")
	}
	if delay != 75*time.Millisecond {
		t.Errorf("expected 75ms delay, got %v", delay)
	}
	if maxAttempts != 8 {
		t.Errorf("expected 8 max attempts, got %d", maxAttempts)
	}

	// The raw id and the alias must resolve to the same policy.
	if e2, d2, m2 := h.shouldHedgeProvider("free-pi"); !e2 || d2 != delay || m2 != maxAttempts {
		t.Errorf("free-pi policy = (%v, %v, %d), want it identical to fp", e2, d2, m2)
	}
}
