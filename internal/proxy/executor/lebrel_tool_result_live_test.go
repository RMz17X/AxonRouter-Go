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

	json "encoding/json/v2"

	"axonrouter/proxy/internal/lebrel"
)

// The live proof that a tool-result turn survives.
//
// The unit tests pin the folding; this one pins the thing only the real
// upstream can settle: that the folded conversation — the call as
// "[called <name> with <arguments>]", the result as "Tool result (<name>) …"
// — is a conversation lebrel.ai ANSWERS rather than refuses.
//
// The refusal is the failure this fixes, and it is the upstream's own: HTTP
// 400 `agent_request_failed`, "Agent request could not be completed", which
// is exactly what an agent client reports when its second turn fails.
//
// It is behind the `lebrellive` build tag and needs LEBREL_LIVE_ACCOUNT_JSON
// — one line of the bridge's accounts.jsonl. The credential is read, never
// printed.
//
//	LEBREL_LIVE_ACCOUNT_JSON="$(head -1 accounts.jsonl)" \
//	  go test -tags lebrellive ./internal/proxy/executor/ -run TestLiveLebrelToolResultTurn -v
func TestLiveLebrelToolResultTurn(t *testing.T) {
	raw := strings.TrimSpace(os.Getenv("LEBREL_LIVE_ACCOUNT_JSON"))
	if raw == "" {
		t.Skip("LEBREL_LIVE_ACCOUNT_JSON is not set")
	}
	accounts, err := lebrel.ParseAccountsJSONL([]byte(raw))
	if err != nil || len(accounts) == 0 {
		t.Fatalf("parse the live account: %v", err)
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
	// The conversation an agent client sends after it has run the tool the
	// model asked for.
	body := []byte(`{"model":"lebrel/deepseek-v4.1-flash-uncensored",` +
		`"messages":[` +
		`{"role":"user","content":"Read the file . and tell me what it says."},` +
		`{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function",` +
		`"function":{"name":"Read","arguments":"{\"path\":\".\"}"}}]},` +
		`{"role":"tool","tool_call_id":"call_1","name":"Read","content":"package main\n\nfunc main() {}\n"}],` +
		`"tools":[{"type":"function","function":{"name":"Read","description":"read a file",` +
		`"parameters":{"type":"object","properties":{"path":{"type":"string"}}}}}]}`)

	req := &Request{
		Ctx:          context.Background(),
		Client:       &http.Client{Timeout: 90 * time.Second},
		Provider:     "lebrel",
		Body:         body,
		ConnectionID: "lebrel-live-tool-result",
		ConnData:     connData,
	}
	recorder := httptest.NewRecorder()
	if err := ForwardLebrel(recorder, req); err != nil {
		t.Fatalf("the live tool-result turn failed: %v", err)
	}
	if recorder.Code != http.StatusOK {
		t.Fatalf("the live tool-result turn answered HTTP %d: %s", recorder.Code, recorder.Body.String())
	}
	answer := recorder.Body.String()
	if !strings.Contains(answer, "chat.completion") {
		t.Fatalf("the answer is not an OpenAI chat completion: %s", answer)
	}
	// The answer has to carry something a client can act on: prose, or a
	// call. An empty answer is the failure the retry exists to fix, and a
	// refusal would never have reached this point.
	var payload struct {
		Choices []struct {
			Message struct {
				Content   string `json:"content"`
				ToolCalls []any  `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("the answer is not a chat completion: %v", err)
	}
	if len(payload.Choices) != 1 {
		t.Fatalf("choices = %d, want 1: %s", len(payload.Choices), answer)
	}
	choice := payload.Choices[0]
	if strings.TrimSpace(choice.Message.Content) == "" && len(choice.Message.ToolCalls) == 0 {
		t.Fatalf("the live answer carries neither prose nor a call: %s", answer)
	}
	if choice.FinishReason != "stop" && choice.FinishReason != "tool_calls" {
		t.Errorf("finish_reason = %q, want stop or tool_calls", choice.FinishReason)
	}
	// The answer is printed: it is the proof, and it is the model's own
	// words. The credential is not in it.
	t.Logf("the live tool-result turn answered %s", answer)
}
