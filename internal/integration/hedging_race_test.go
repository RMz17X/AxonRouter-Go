//go:build integration

package integration

import (
	"net/http"

	"axonrouter/proxy/internal/db"
	"axonrouter/proxy/internal/handlers/chat"
	"strings"
	"testing"
	"time"
)

// slowResponder holds the response for delay before answering with body.
// It models a queue-bound candidate whose first token is late.
func slowResponder(delay time.Duration, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(delay)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}
}

// Gonka nodes hedge by default (IsGonkaNode), so a two-connection env races
// its accounts with an 80ms stagger and commits on the first written body
// byte — the admission budget turns commit-on-first-write on for Gonka.

// TestHedgedRace_FirstWrittenBodyWins pins the race semantics end to end: the
// candidate picked first is slow to produce output, the staggered companion
// answers fast, and the client rides the fast answer without waiting out the
// slow one. A header-only win or a sequential wait would both fail this.
func TestHedgedRace_FirstWrittenBodyWins(t *testing.T) {
	env := newEnv(t)
	slow := env.NewUpstream(t, slowResponder(1500*time.Millisecond, `{"id":"slow","choices":[{"message":{"content":"slow-reply"}}]}`))
	fast := env.NewUpstream(t, JSONResponder(http.StatusOK, `{"id":"fast","choices":[{"message":{"content":"fast-reply"}}]}`))
	// Lower priority is picked first: the slow account is candidate 0, the
	// fast one launches 80ms later as the speculative companion.
	env.AddConnectionWithPriority(t, "conn-slow", "gonka24", "Gonka24 Slow", slow, "sk-slow", 1)
	env.AddConnectionWithPriority(t, "conn-fast", "gonka24", "Gonka24 Fast", fast, "sk-fast", 2)

	start := time.Now()
	res := env.Post(t, "/v1/chat/completions", ChatBody("gonka24/glm-5.3-flash", false))
	elapsed := time.Since(start)

	if res.Status != http.StatusOK {
		t.Fatalf("hedged race status = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}
	if !strings.Contains(string(res.Body), "fast-reply") {
		t.Fatalf("client body = %s, want the fast candidate's reply", truncate(res.Body))
	}
	if got := slow.Count(); got != 1 {
		t.Errorf("slow upstream received %d requests, want 1 (it must be raced, not skipped)", got)
	}
	if got := fast.Count(); got != 1 {
		t.Errorf("fast upstream received %d requests, want 1", got)
	}
	// The slow candidate holds the response for 1.5s; a sequential wait or a
	// header-commit stall would push the request past that. The race must
	// have been decided by the fast candidate's first written byte.
	if elapsed >= 1400*time.Millisecond {
		t.Fatalf("hedged race took %v, want it decided well before the slow candidate's 1.5s answer", elapsed)
	}
}

// TestHedgedRace_NoOutputCandidateLoses pins the phantom-success fix: a
// candidate that returns 200 headers but never writes a body does not win
// the race. Before the fix such a candidate ended the race as a nil error
// with nothing on the wire; now it is recorded as a failure and the next
// candidate still serves the client.
func TestHedgedRace_NoOutputCandidateLoses(t *testing.T) {
	env := newEnv(t)
	phantom := env.NewUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		// No body write: under commit-on-first-write this candidate can
		// never claim the win.
	})
	real := env.NewUpstream(t, JSONResponder(http.StatusOK, `{"id":"real","choices":[{"message":{"content":"real-reply"}}]}`))
	env.AddConnectionWithPriority(t, "conn-phantom", "gonka24", "Gonka24 Phantom", phantom, "sk-phantom", 1)
	env.AddConnectionWithPriority(t, "conn-real", "gonka24", "Gonka24 Real", real, "sk-real", 2)

	res := env.Post(t, "/v1/chat/completions", ChatBody("gonka24/glm-5.3-flash", false))

	if res.Status != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}
	if !strings.Contains(string(res.Body), "real-reply") {
		t.Fatalf("client body = %s, want the real candidate's reply — a header-only candidate must not end the race", truncate(res.Body))
	}
	if got := real.Count(); got != 1 {
		t.Errorf("real upstream received %d requests, want 1", got)
	}
}

// TestHedgeAdmissionTimeout_StrategyOverride pins the operator's instant
// revert knob: a provider strategy's HedgeAdmissionMs replaces the derived
// admission budget (positive), turns it off entirely (negative), or falls
// back to the derived default (zero). The budget also switches the race to
// commit-on-first-write, so this one setting shapes both behaviours.
func TestHedgeAdmissionTimeout_StrategyOverride(t *testing.T) {
	env := newEnv(t)
	h := &chat.ChatHandler{Repo: env.Repo}

	if got := h.HedgeAdmissionTimeout("dahl"); got != 30*time.Second {
		t.Fatalf("default dahl budget = %v, want the derived 30s", got)
	}

	setStrategy := func(ms int) {
		t.Helper()
		if err := env.Repo.SetProviderStrategy("dahl", db.ProviderStrategy{HedgeAdmissionMs: &ms}); err != nil {
			t.Fatalf("set provider strategy: %v", err)
		}
	}

	setStrategy(45000)
	if got := h.HedgeAdmissionTimeout("dahl"); got != 45*time.Second {
		t.Errorf("override 45000 = %v, want 45s", got)
	}
	setStrategy(-1)
	if got := h.HedgeAdmissionTimeout("dahl"); got != 0 {
		t.Errorf("override -1 = %v, want 0 (budget off)", got)
	}
	setStrategy(0)
	if got := h.HedgeAdmissionTimeout("dahl"); got != 30*time.Second {
		t.Errorf("override 0 = %v, want the derived 30s default", got)
	}
}
