//go:build lebrellive

package lebrel

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// The live proof that the native client reaches lebrel.ai.
//
// The upstream's free allowance is 20 chat turns per account per day, so
// this test spends exactly one: it runs the smallest possible turn on the
// account the operator points it at and checks that a real answer comes
// back.
//
// It is behind the `lebrellive` build tag and needs LEBREL_LIVE_ACCOUNT_JSON
// — one line of the bridge's accounts.jsonl, with the session cookie in it.
// The credential is read, never printed: the failure messages name the
// account's email and nothing else.
//
//	LEBREL_LIVE_ACCOUNT_JSON='{"email":"...","cookies":{...}}' go test -tags lebrellive ./internal/lebrel/ -run TestLiveChat -v
func TestLiveChat(t *testing.T) {
	raw := strings.TrimSpace(os.Getenv("LEBREL_LIVE_ACCOUNT_JSON"))
	if raw == "" {
		t.Skip("LEBREL_LIVE_ACCOUNT_JSON is not set")
	}
	accounts, err := ParseAccountsJSONL([]byte(raw))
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

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	client := NewClient()
	result, err := client.Chat(ctx, account.Cookies, []Message{
		{Role: "user", Content: "Reply with exactly one word: ok"},
	}, ModelDeepSeek, 16)
	if err != nil {
		t.Fatalf("the live turn failed: %v", err)
	}
	text := strings.TrimSpace(result.Text)
	if text == "" {
		t.Fatalf("the live turn returned no text (free turns left: %s)", result.FreeTurnsLeft)
	}
	// The answer is printed: it is the proof, and it is the model's own
	// words on a one-word prompt. The credential is not in it.
	t.Logf("the live turn answered %q through the native client", text)
}

// The system-message folding, proven against the live upstream.
//
// The upstream answers 400 on a `system` role, so this rule is the one
// worth a live turn: a request that carries a system role must come back
// with an answer, not a refusal. It spends one turn of the allowance, on
// the same one-word prompt.
func TestLiveChatWithASystemMessage(t *testing.T) {
	raw := strings.TrimSpace(os.Getenv("LEBREL_LIVE_ACCOUNT_JSON"))
	if raw == "" {
		t.Skip("LEBREL_LIVE_ACCOUNT_JSON is not set")
	}
	accounts, err := ParseAccountsJSONL([]byte(raw))
	if err != nil || len(accounts) == 0 {
		t.Fatalf("parse the live account: %v", err)
	}
	account := accounts[0]
	client := NewClient()
	result, err := client.Chat(t.Context(), account.Cookies, []Message{
		{Role: "system", Content: "You answer with one word."},
		{Role: "user", Content: "Reply with exactly one word: ok"},
	}, ModelDeepSeek, 16)
	if err != nil {
		t.Fatalf("the live turn with a system message failed: %v", err)
	}
	text := strings.TrimSpace(result.Text)
	if text == "" {
		t.Fatal("the live turn returned no text")
	}
	t.Logf("the live turn with a system message answered %q", text)
}
