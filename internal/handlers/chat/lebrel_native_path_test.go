package chat

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The native Lebrel lane must survive the gateway's own request path.
//
// The native connection carries session accounts, not an API key. The
// gateway's forwarding frame refuses a connection with no API key before it
// ever reaches the executor ("no API key found", 401) — a rule that is right
// for a provider whose credential IS the key, and wrong for the native lane,
// whose credential is the account pool.
//
// The executor-level live test cannot catch this: it calls the executor
// directly, so it never walks the frame that decides whether a request is
// allowed to reach the provider at all.
func TestNativeLebrelReachesTheExecutorWithoutAnAPIKey(t *testing.T) {
	h := NewChatHandler(nil)
	rec := httptest.NewRecorder()
	err := h.tryForwardWithConnection(forwardRequestParams{
		Ctx: context.Background(), W: rec, Provider: "lebrel",
		Model:        "lebrel/deepseek-v4.1-flash-uncensored",
		ConnectionID: "conn-native",
		ConnData: &ConnectionData{
			ProviderSpecificData: map[string]any{
				"lebrelAccounts": []any{map[string]any{
					"email":   "a@example.com",
					"cookies": map[string]any{"__Secure-lebrel_identity.session_token": "the-session-value"},
				}},
			},
		},
		Body:     []byte(`{"model":"lebrel/deepseek-v4.1-flash-uncensored","messages":[{"role":"user","content":"hi"}]}`),
		IsStream: false, TranslateResponse: false, Endpoint: "/v1/chat/completions",
	})
	// The request must NOT be refused for a missing API key. It will fail
	// later — there is no upstream in this test — but it has to fail at
	// the upstream, not at the credential check.
	if err == nil {
		t.Fatal("expected the upstream attempt to fail without a real upstream")
	}
	var ue *upstreamError
	if !errors.As(err, &ue) {
		t.Fatalf("expected an *upstreamError, got %T: %v", err, err)
	}
	if ue.StatusCode == http.StatusUnauthorized && strings.Contains(string(ue.Body), "no API key found") {
		t.Fatalf("the native lane was refused for a missing API key: %s", string(ue.Body))
	}
	// The native lane's own refusal (the pool is empty / no account) is
	// fine; what must not happen is the credential check above.
}
