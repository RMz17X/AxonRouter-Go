//go:build lebrellive

package executor

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"axonrouter/proxy/internal/lebrel"
)

// The live proof that the whole native lane works: the executor, the pool
// and the client together, against the real upstream.
//
// The test runs the provider's own forwarder with a connection that carries
// one session account, and checks that a client sees an OpenAI-shaped
// answer with the model's own words in it.
//
// It is behind the `lebrellive` build tag and needs
// LEBREL_LIVE_ACCOUNT_JSON — one line of the bridge's accounts.jsonl. The
// credential is read, never printed.
//
//	LEBREL_LIVE_ACCOUNT_JSON='{"email":"...","cookies":{...}}' go test -tags lebrellive ./internal/proxy/executor/ -run TestLiveLebrelNative -v
func TestLiveLebrelNative(t *testing.T) {
	raw := strings.TrimSpace(os.Getenv("LEBREL_LIVE_ACCOUNT_JSON"))
	if raw == "" {
		t.Skip("LEBREL_LIVE_ACCOUNT_JSON is not set")
	}
	accounts, err := lebrel.ParseAccountsJSONL([]byte(raw))
	if err != nil {
		t.Fatalf("parse the live account: %v", err)
	}
	if len(accounts) == 0 {
		t.Fatalf("the live account line carried no account")
	}
	account := accounts[0]
	if !account.HasSession() {
		t.Fatalf("the live account %s carries no session cookie", account.Email)
	}

	connData := map[string]any{
		LebrelAccountsKey: []any{map[string]any{
			"email":    account.Email,
			"password": account.Password,
			"cookies":  map[string]any{lebrel.SessionCookieName: account.SessionCookie()},
		}},
	}
	body := []byte(`{"model":"lebrel/deepseek-v4.1-flash-uncensored","messages":[{"role":"user","content":"Reply with exactly one word: ok"}],"max_tokens":16}`)

	recorder := httptest.NewRecorder()
	req := &Request{
		Ctx:          context.Background(),
		Client:       &http.Client{Timeout: 90 * time.Second},
		Provider:     "lebrel",
		Body:         body,
		ConnectionID: "lebrel-live",
		ConnData:     connData,
	}
	if err := ForwardLebrel(recorder, req); err != nil {
		t.Fatalf("the live native lane failed: %v", err)
	}
	if recorder.Code != http.StatusOK {
		t.Fatalf("the live native lane answered HTTP %d: %s", recorder.Code, recorder.Body.String())
	}
	answer := recorder.Body.String()
	if !strings.Contains(answer, "chat.completion") {
		t.Fatalf("the answer is not an OpenAI chat completion: %s", answer)
	}
	if !strings.Contains(answer, "ok") {
		t.Fatalf("the answer carries no model text: %s", answer)
	}
	// The answer is printed: it is the proof, and it is the model's own
	// words on a one-word prompt.
	t.Logf("the live native lane answered %s", answer)
}
