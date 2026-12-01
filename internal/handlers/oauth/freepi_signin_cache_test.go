package oauth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestFreePiConnectStartReusesOneSession covers the rate-limit fix: the sign-in
// endpoints are limited by the gateway's IP, so a second Connect click must reuse
// the session already on screen instead of buying another attempt.
func TestFreePiConnectStartReusesOneSession(t *testing.T) {
	var starts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/auth/connect/start" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		atomic.AddInt32(&starts, 1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"session_id":"sess-1","poll_secret":"ps","confirm_code":"ABCD-EFGH",` +
			`"connect_url":"https://freepi.ai/connect#t=x","expires_in":1800,"interval":2}`))
	}))
	defer srv.Close()
	forgetFreePiSession()
	t.Cleanup(forgetFreePiSession)

	prevBase := freePiAuthBase
	freePiAuthBase = srv.URL
	t.Cleanup(func() { freePiAuthBase = prevBase })

	first, err := freepiConnectStart(t.Context())
	if err != nil {
		t.Fatalf("first start: %v", err)
	}
	second, err := freepiConnectStart(t.Context())
	if err != nil {
		t.Fatalf("second start: %v", err)
	}
	if got := atomic.LoadInt32(&starts); got != 1 {
		t.Fatalf("upstream starts = %d, want 1 (the second click must reuse the open session)", got)
	}
	if first["device_code"] != second["device_code"] {
		t.Fatalf("reused session id = %v, want %v", second["device_code"], first["device_code"])
	}
	// The cached copy must not share its nested map with the first caller: the
	// poll path mutates `session` (mode/poll_secret).
	firstSession, _ := first["session"].(map[string]any)
	secondSession, _ := second["session"].(map[string]any)
	secondSession["mode"] = "mutated"
	if firstSession["mode"] == "mutated" {
		t.Fatal("cached payload shares its nested session map with the caller")
	}
}

// TestFreePiConnectStart429ExplainsItself checks the 429 sentence: it has to say
// whose limit it is and that a pasted token needs no sign-in at all.
func TestFreePiConnectStart429ExplainsItself(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"code":"rate_limited","message":"Too many attempts","retry_after_seconds":240}`))
	}))
	defer srv.Close()
	forgetFreePiSession()
	t.Cleanup(forgetFreePiSession)

	prevBase := freePiAuthBase
	freePiAuthBase = srv.URL
	t.Cleanup(func() { freePiAuthBase = prevBase })

	_, err := freepiConnectStart(t.Context())
	if err == nil {
		t.Fatal("expected an error for a 429")
	}
	msg := err.Error()
	for _, want := range []string{"rate-limiting this gateway's IP", "240 seconds", "paste a session token"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("message %q is missing %q", msg, want)
		}
	}
}

// TestFreePiSessionExpiryWindow pins the freshness rule: a session with less than
// the reuse window left is not handed out again.
func TestFreePiSessionExpiryWindow(t *testing.T) {
	now := time.Now()
	forgetFreePiSession()
	t.Cleanup(forgetFreePiSession)

	storeFreePiSession(map[string]any{"device_code": "s"}, 120*time.Second, now)
	if _, ok := freePiCachedSession(now); !ok {
		t.Fatal("a fresh session should be reusable")
	}
	if _, ok := freePiCachedSession(now.Add(100 * time.Second)); ok {
		t.Fatal("a session inside the reuse window must not be handed out")
	}
	// A lifetime that cannot survive the window must not be cached at all.
	forgetFreePiSession()
	storeFreePiSession(map[string]any{"device_code": "s"}, 10*time.Second, now)
	if _, ok := freePiCachedSession(now); ok {
		t.Fatal("a short-lived session must not be cached")
	}
}
