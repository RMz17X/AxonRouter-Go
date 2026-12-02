package providers

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// FreePiAccountHandle resolves the freepi.ai account handle behind a pasted
// session token — the paste-a-token door's only way to know whose row it is
// creating. A dead token, an error status, or a body without a handle must
// all resolve to "" so the caller falls back to its own naming.
func TestFreePiAccountHandle(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"handle is returned", http.StatusOK, `{"handle":"ricki@freepi.ai","tier":"free"}`, "ricki@freepi.ai"},
		{"error status yields empty", http.StatusUnauthorized, `{"error":"invalid token"}`, ""},
		{"body without handle yields empty", http.StatusOK, `{"tier":"free"}`, ""},
		{"invalid json yields empty", http.StatusOK, `not json`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got := r.Header.Get("Authorization"); !tokenSeen(got) {
					t.Errorf("Authorization = %q, want the bearer token", got)
				}
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer srv.Close()
			restore := freePiMeURL
			freePiMeURL = srv.URL
			t.Cleanup(func() { freePiMeURL = restore })

			if got := FreePiAccountHandle("fp-token-abc"); got != tt.want {
				t.Errorf("FreePiAccountHandle() = %q, want %q", got, tt.want)
			}
		})
	}
}

func tokenSeen(auth string) bool { return auth == "Bearer fp-token-abc" }

// An empty token must not produce a network call at all.
func TestFreePiAccountHandleEmptyToken(t *testing.T) {
	freePiMeURL = "http://127.0.0.1:1/me" // nothing listens here
	t.Cleanup(func() { freePiMeURL = FreePiMeURL })
	if got := FreePiAccountHandle(""); got != "" {
		t.Errorf("empty token = %q, want \"\"", got)
	}
}
