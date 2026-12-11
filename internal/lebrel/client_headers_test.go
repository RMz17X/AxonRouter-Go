package lebrel

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The outbound request's shape is the contract with the upstream.
//
// The unit tests can prove that the crypto round-trips and that the rules
// fold correctly, but they cannot prove that the request the upstream
// receives is the one the upstream expects. This pins the headers on the
// wire: the browser identity, the session cookie, and the encryption
// envelope's own headers.
//
// The upstream is a web app behind a bot-check layer. A request that
// arrives without the origin it came from is the shape a scraper sends.
func TestChatSendsTheBrowserIdentity(t *testing.T) {
	var got *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Clone(r.Context())
		// The client reads the answer as a sealed chunk stream, so the
		// fake only has to answer with something the client can fail on
		// after the headers have been recorded.
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()

	client := NewClient(WithBaseURL(srv.URL))
	_, _ = client.Chat(t.Context(), map[string]string{
		SessionCookieName: "the-session-value",
	}, []Message{{Role: "user", Content: "hi"}}, ModelDeepSeek, 16)

	if got == nil {
		t.Fatal("the upstream was never called")
	}
	if origin := got.Header.Get("Origin"); origin != srv.URL {
		t.Errorf("Origin = %q, want %q", origin, srv.URL)
	}
	if referer := got.Header.Get("Referer"); referer != srv.URL+"/hub" {
		t.Errorf("Referer = %q, want %q", referer, srv.URL+"/hub")
	}
	if ua := got.Header.Get("User-Agent"); ua == "" {
		t.Error("the request carries no User-Agent")
	}
	if cookie := got.Header.Get("Cookie"); !strings.Contains(cookie, "the-session-value") {
		t.Errorf("the request carries no session cookie: %q", cookie)
	}
}

// EVERY session cookie goes on the wire.
//
// A hand-built Cookie header replaces the jar rather than merging with it,
// so sending only the first matching name silently drops the others — and
// the upstream authorises the encrypted endpoint with more than one cookie.
func TestSessionCookieHeaderSendsEverySessionCookie(t *testing.T) {
	tests := []struct {
		name    string
		cookies map[string]string
		want    []string
	}{
		{
			name: "the secure session cookie alone",
			cookies: map[string]string{
				SessionCookieName: "the-value",
			},
			want: []string{SessionCookieName + "=the-value"},
		},
		{
			name: "both session cookie names travel",
			cookies: map[string]string{
				SessionCookieName:               "the-value",
				"lebrel_identity.session_token": "the-other-value",
			},
			want: []string{
				SessionCookieName + "=the-value",
				"lebrel_identity.session_token=the-other-value",
			},
		},
		{
			name: "a session token under another name travels too",
			cookies: map[string]string{
				SessionCookieName:            "the-value",
				"__clerk_db_jwt":             "the-jwt",
				"custom_session_token_extra": "the-extra",
			},
			want: []string{
				SessionCookieName + "=the-value",
				"custom_session_token_extra=the-extra",
			},
		},
		{
			name:    "no session at all means no header",
			cookies: map[string]string{"__clerk_db_jwt": "the-jwt"},
			want:    nil,
		},
		{
			name:    "an empty mapping means no header",
			cookies: nil,
			want:    nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := sessionCookieHeader(tt.cookies)
			if len(tt.want) == 0 {
				if got != "" {
					t.Errorf("sessionCookieHeader() = %q, want empty", got)
				}
				return
			}
			for _, entry := range tt.want {
				if !strings.Contains(got, entry) {
					t.Errorf("sessionCookieHeader() = %q, want it to carry %q", got, entry)
				}
			}
		})
	}
}
