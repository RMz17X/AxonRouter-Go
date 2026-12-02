package oauth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// The sign-in session is single-use upstream, but its clock keeps running.
// A terminal poll verdict (already_used, denied, consent, expired, any other
// refusal) must drop the cached session immediately: otherwise every Connect
// click until the clock expiry hands the operator the same dead session and
// freepi answers each attempt with expired — three clicks at 09:45 reused the
// session minted at 09:26. Only the pending outcomes (network trouble, 429,
// 5xx, a pending poll) may keep the session.
func TestFreePiTerminalPollVerdictDropsCachedSession(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
	}{
		{"already_used clears the cache", http.StatusConflict, `{"code":"already_used"}`},
		{"denied clears the cache", http.StatusForbidden, `{"code":"denied"}`},
		{"consent_required clears the cache", http.StatusForbidden, `{"code":"consent_required"}`},
		{"expired clears the cache", http.StatusGone, `{"code":"expired"}`},
		{"a plain refusal clears the cache", http.StatusBadRequest, `{"code":"bad_request"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			forgetFreePiSession()
			t.Cleanup(forgetFreePiSession)

			// Seed the cache with a live session, the way a start call would.
			storeFreePiSession(map[string]any{
				"device_code": "sess-1",
				"session":     map[string]any{"session_id": "sess-1", "mode": "token"},
			}, 30*60*time.Second, time.Now())
			if _, ok := freePiCachedSession(time.Now()); !ok {
				t.Fatal("cache seed failed")
			}

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer srv.Close()
			prev := freePiAuthBase
			freePiAuthBase = srv.URL
			t.Cleanup(func() { freePiAuthBase = prev })

			_, _ = freepiPoll(context.Background(), "code-1", map[string]any{"session_id": "sess-1", "mode": "token"})

			if _, ok := freePiCachedSession(time.Now()); ok {
				t.Errorf("%s: the spent session is still cached — the next Connect click would reuse it", tt.name)
			}
		})
	}
}

// Pending outcomes keep the session: the modal is still showing its code and
// the next poll should continue where it left off.
func TestFreePiPendingPollKeepsCachedSession(t *testing.T) {
	forgetFreePiSession()
	t.Cleanup(forgetFreePiSession)

	storeFreePiSession(map[string]any{
		"device_code": "sess-1",
		"session":     map[string]any{"session_id": "sess-1", "mode": "token"},
	}, 30*60*time.Second, time.Now())

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"code":"upstream_error"}`))
	}))
	defer srv.Close()
	prev := freePiAuthBase
	freePiAuthBase = srv.URL
	t.Cleanup(func() { freePiAuthBase = prev })

	_, _ = freepiPoll(context.Background(), "code-1", map[string]any{"session_id": "sess-1", "mode": "token"})

	if _, ok := freePiCachedSession(time.Now()); !ok {
		t.Fatal("a pending poll must keep the cached session")
	}
}
