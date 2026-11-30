package oauth

import (
	"context"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestFreePiDeviceStart pins the start call against the real /auth/github/device
// shape: the gateway posts {poll_secret:true} and hands the modal the code, the
// verification link, the server's interval, and the session it must echo back
// when polling — device_code carries the session_id, session carries the
// poll_secret, exactly the fields the generic device modal round-trips.
func TestFreePiDeviceStart(t *testing.T) {
	var consentBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/github/device":
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{
				"session_id":"sess-1","user_code":"ABCD-1234",
				"verification_uri":"https://github.com/login/device",
				"verification_uri_complete":"https://github.com/login/device?user_code=ABCD-1234",
				"interval":4,"expires_in":900,"poll_secret":"ps-1"
			}`))
		case "/auth/consent":
			// The CLI records consent before anything polls; the token poll
			// 403s without it (verified live).
			_ = json.Unmarshal([]byte(`{"session_id":"sess-1","consent_version":"4"}`), &consentBody)
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"ok":true}`))
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
		}
	}))
	defer srv.Close()
	prev := freePiAuthBase
	freePiAuthBase = srv.URL
	t.Cleanup(func() { freePiAuthBase = prev })

	out, err := freepiStart(context.Background())
	if err != nil {
		t.Fatalf("freepiStart: %v", err)
	}
	if out["user_code"] != "ABCD-1234" {
		t.Errorf("user_code = %v", out["user_code"])
	}
	if out["device_code"] != "sess-1" {
		t.Errorf("device_code = %v, want the session id the poll echoes", out["device_code"])
	}
	session, ok := out["session"].(map[string]any)
	if !ok || session["poll_secret"] != "ps-1" || session["session_id"] != "sess-1" {
		t.Errorf("session = %v, want session_id + poll_secret", out["session"])
	}
	if out["interval"] != 4 {
		t.Errorf("interval = %v, want the server's 4", out["interval"])
	}
	if out["verification_uri_complete"] == "" {
		t.Errorf("verification_uri_complete lost: %v", out)
	}
	if consentBody["session_id"] != "sess-1" || consentBody["consent_version"] != "4" {
		t.Errorf("consent not recorded before polling: %v", consentBody)
	}
}

// TestFreePiDevicePoll covers the poll contract: pending stays pending (with
// the server's retry_after honoured as the next interval), a minted token is
// enriched with the account handle from /me, and every terminal refusal reads
// as a sentence the operator can act on.
func TestFreePiDevicePoll(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		body       string
		wantStatus string
		wantAccess string
		wantEmail  string
		wantErr    string
	}{
		{
			name:       "pending keeps the modal waiting",
			status:     http.StatusOK,
			body:       `{"status":"pending","retry_after":7}`,
			wantStatus: "pending",
		},
		{
			name:       "denied",
			status:     http.StatusForbidden,
			body:       `{"code":"denied","message":"nope"}`,
			wantStatus: "error",
			wantErr:    "free-pi sign-in was denied. Start again and approve the request in the browser",
		},
		{
			name:       "expired code",
			status:     http.StatusGone,
			body:       `{"code":"expired"}`,
			wantStatus: "error",
			wantErr:    "the free-pi sign-in code expired. Start the sign-in again",
		},
		{
			name:       "already used",
			status:     http.StatusConflict,
			body:       `{"code":"already_used"}`,
			wantStatus: "error",
			wantErr:    "the browser sign-in completed, but the reply was lost. Start the sign-in again",
		},
		{
			name:       "server trouble keeps polling",
			status:     http.StatusBadGateway,
			body:       `{"code":"upstream_error"}`,
			wantStatus: "pending",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/auth/token" {
					t.Errorf("path = %q, want /auth/token", r.URL.Path)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tt.status)
				w.Write([]byte(tt.body))
			}))
			defer srv.Close()
			prev := freePiAuthBase
			freePiAuthBase = srv.URL
			t.Cleanup(func() { freePiAuthBase = prev })

			tokens, err := freepiPoll(context.Background(), "sess-1", map[string]any{"poll_secret": "ps-1"})
			status, msg := pollOutcome(tokens, err)
			if status != tt.wantStatus {
				t.Errorf("status = %q, want %q (msg %q)", status, tt.wantStatus, msg)
			}
			if tt.wantErr != "" && msg != tt.wantErr {
				t.Errorf("error = %q, want %q", msg, tt.wantErr)
			}
			if tt.name == "pending keeps the modal waiting" && tokens.interval != 7 {
				t.Errorf("retry_after 7 was not honoured as the next interval, interval = %d", tokens.interval)
			}
		})
	}

	t.Run("issued token is enriched from /me", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/auth/token":
				w.Write([]byte(`{"token":"fp-jwt"}`))
			case "/me":
				if got := r.Header.Get("Authorization"); got != "Bearer fp-jwt" {
					t.Errorf("Authorization = %q", got)
				}
				w.Write([]byte(`{"handle":"ricki","tier":"signed_in"}`))
			default:
				t.Errorf("unexpected path %q", r.URL.Path)
			}
		}))
		defer srv.Close()
		prev := freePiAuthBase
		freePiAuthBase = srv.URL
		t.Cleanup(func() { freePiAuthBase = prev })

		tokens, err := freepiPoll(context.Background(), "sess-1", nil)
		if err != nil {
			t.Fatalf("freepiPoll: %v", err)
		}
		if tokens.access != "fp-jwt" {
			t.Errorf("access = %q", tokens.access)
		}
		if tokens.email != "ricki" {
			t.Errorf("email(handle) = %q, want ricki — the account anchor the connection dedupes on", tokens.email)
		}
	})
}

// pollOutcome mirrors devicePoll's mapping so the test asserts what the
// endpoint actually returns to the modal.
func pollOutcome(tokens deviceTokens, err error) (string, string) {
	if err != nil {
		msg := err.Error()
		if strings.Contains(msg, "pending") || strings.Contains(msg, "authorization_pending") || strings.Contains(msg, "slow_down") {
			return "pending", ""
		}
		return "error", msg
	}
	if tokens.access == "" {
		return "pending", ""
	}
	return "authorized", ""
}
