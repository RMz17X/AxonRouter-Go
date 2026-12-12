package lebrel

import (
	"testing"
)

// The Responses dialect.
//
// The gateway's own /v1/responses entry converts a Responses request into
// the Chat shape before it reaches this lane, so a Responses client is
// normally served. But the lane reads `messages` and nothing else: a body
// that carries `input` reaches it as an empty conversation, and the client
// is told the request carries no message.
//
// That is the same failure the tool-result turn had, one layer up: the
// request is well formed, the lane cannot read it, and the client gets a
// refusal it cannot act on.
//
// So the lane reads the dialect the client spoke, the way the tool history
// is read in whichever shape it arrives.

// lebrelResponsesBody builds a Responses-shaped request body.
func lebrelResponsesBody(items string) []byte {
	return []byte(`{"model":"lebrel/deepseek-v4.1-flash-uncensored","input":[` + items + `]}`)
}

// A Responses item list is read as the conversation it carries.
func TestNormalizeOpenAIHistoryReadsTheResponsesDialect(t *testing.T) {
	body := lebrelResponsesBody(
		`{"role":"user","content":[{"type":"input_text","text":"write proof.txt"}]},` +
			`{"type":"function_call","call_id":"call_1","name":"write","arguments":"{\"path\":\"proof.txt\"}"},` +
			`{"type":"function_call_output","call_id":"call_1","output":"Created file successfully: proof.txt"}`)

	got := NormalizeOpenAIHistory(body)
	if len(got) != 3 {
		t.Fatalf("NormalizeOpenAIHistory() returned %d messages, want 3: %+v", len(got), got)
	}
	if got[0].Content != "write proof.txt" {
		t.Errorf("the user turn = %q, want the user's text", got[0].Content)
	}
	// The call reads back as a call.
	if !containsText(got[1].Content, "[called write") {
		t.Errorf("the call is not rendered: %q", got[1].Content)
	}
	// And the result as a result, labelled with the tool that produced it.
	if !containsText(got[2].Content, "Tool result (write)") {
		t.Errorf("the result is not labelled: %q", got[2].Content)
	}
	if !containsText(got[2].Content, "Created file successfully: proof.txt") {
		t.Errorf("the result's output is missing: %q", got[2].Content)
	}
}

// A Responses request whose input is a bare string is one user turn.
func TestNormalizeOpenAIHistoryReadsAStringInput(t *testing.T) {
	body := []byte(`{"model":"lebrel/deepseek-v4.1-flash-uncensored","input":"write proof.txt"}`)

	got := NormalizeOpenAIHistory(body)
	if len(got) != 1 {
		t.Fatalf("NormalizeOpenAIHistory() returned %d messages, want 1: %+v", len(got), got)
	}
	if got[0].Content != "write proof.txt" {
		t.Errorf("the user turn = %q, want the user's text", got[0].Content)
	}
}

// A Chat request is still read as a Chat request.
//
// The dialect is chosen by what the body carries, not by a guess: a body
// with `messages` is a Chat request and must be read that way.
func TestNormalizeOpenAIHistoryPrefersTheChatDialect(t *testing.T) {
	body := []byte(`{"model":"lebrel/x","messages":[{"role":"user","content":"hello"}],` +
		`"input":[{"role":"user","content":[{"type":"input_text","text":"ignored"}]}]}`)

	got := NormalizeOpenAIHistory(body)
	if len(got) != 1 {
		t.Fatalf("NormalizeOpenAIHistory() returned %d messages, want 1: %+v", len(got), got)
	}
	if got[0].Content != "hello" {
		t.Errorf("the user turn = %q, want the chat dialect's text", got[0].Content)
	}
}

// A body with neither dialect carries no conversation.
func TestNormalizeOpenAIHistoryOfAnEmptyBody(t *testing.T) {
	got := NormalizeOpenAIHistory([]byte(`{"model":"lebrel/x"}`))
	if len(got) != 0 {
		t.Fatalf("NormalizeOpenAIHistory() returned %d messages, want 0: %+v", len(got), got)
	}
}

// containsText reports whether text holds the substring.
func containsText(text, substr string) bool {
	return len(substr) == 0 || (len(text) >= len(substr) && indexOfText(text, substr) >= 0)
}

// indexOfText returns the index of substr in text, or -1.
func indexOfText(text, substr string) int {
	for i := 0; i+len(substr) <= len(text); i++ {
		if text[i:i+len(substr)] == substr {
			return i
		}
	}
	return -1
}
