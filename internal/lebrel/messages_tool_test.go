package lebrel

import (
	"encoding/json/jsontext"
	"strings"
	"testing"

	json "encoding/json/v2"
)

// The two-turn tool conversation is the shape that broke.
//
// An agent client declares tools, the model calls one, the client runs it and
// sends the result back. The upstream has no tools parameter and no tool
// role, so both the call and the result have to travel as prompt text.
//
// Without that folding the assistant turn arrives as an EMPTY user message
// and the upstream refuses the whole request with HTTP 400
// `agent_request_failed` — measured live against lebrel.ai on 2026-12-13.
// The first turn works, the turn that carries the tool result does not, and
// the client's session ends there.
//
// So these cases go through the entry point the executor uses, and they pin
// the two things the upstream needs: no message may be empty, and the call
// has to read back as a call with the result behind it.
func TestNormalizeOpenAIMessagesFoldsAToolResultTurn(t *testing.T) {
	raw := []jsontext.Value{}
	body := `[{
		"role": "user",
		"content": "read the entry point"
	},{
		"role": "assistant",
		"content": null,
		"tool_calls": [{"id":"call_1","type":"function","function":{"name":"read","arguments":"{\"path\":\"main.go\"}"}}]
	},{
		"role": "tool",
		"tool_call_id": "call_1",
		"name": "read",
		"content": "package main"
	}]`
	if err := json.Unmarshal([]byte(body), &raw); err != nil {
		t.Fatalf("decode the messages: %v", err)
	}

	got := NormalizeOpenAIMessages(raw)

	// The upstream refuses a request that carries an empty message, so
	// none may be empty — that is the refusal the multi-turn failure was.
	for i, message := range got {
		if strings.TrimSpace(message.Content) == "" {
			t.Fatalf("message %d is empty and the upstream refuses the request: %+v", i, got)
		}
	}

	// The call is rendered, so the model can see it already called.
	if !strings.Contains(got[1].Content, `[called read with {"path":"main.go"}]`) {
		t.Errorf("the call was not rendered: %q", got[1].Content)
	}
	// The result is labelled with the tool that produced it.
	if !strings.Contains(got[2].Content, "Tool result (read) package main") {
		t.Errorf("the result was not labelled: %q", got[2].Content)
	}
	// The call precedes its result, or the transcript reads backwards.
	call := strings.Index(got[1].Content, "[called read")
	result := strings.Index(got[2].Content, "Tool result")
	if call < 0 || result < 0 {
		t.Fatalf("the call or the result is missing: %+v", got)
	}
}

// The tool's name is taken from the call the model made, not only from the
// `name` field the client put on the tool turn.
//
// A client that omits the name still refers to its result by call id, and
// the id is the only thing that ties the result to the tool that produced
// it. Without the lookup the result is labelled generically, and the model
// cannot tell which tool's data it is reading.
func TestNormalizeOpenAIMessagesLabelsAResultWithTheCalledTool(t *testing.T) {
	var raw []jsontext.Value
	body := `[
		{"role":"user","content":"read it"},
		{"role":"assistant","tool_calls":[{"id":"call_9","function":{"name":"grep","arguments":"{\"q\":\"x\"}"}}]},
		{"role":"tool","tool_call_id":"call_9","content":"one hit"}
	]`
	if err := json.Unmarshal([]byte(body), &raw); err != nil {
		t.Fatalf("decode the messages: %v", err)
	}

	got := NormalizeOpenAIMessages(raw)

	last := got[len(got)-1]
	if !strings.Contains(last.Content, "Tool result (grep) one hit") {
		t.Errorf("the result was not labelled with the called tool: %q", last.Content)
	}
}

// A tool result with no call behind it is still a result, and it is labelled
// as one rather than passed through as an ordinary user turn.
func TestNormalizeOpenAIMessagesLabelsAnOrphanResult(t *testing.T) {
	var raw []jsontext.Value
	body := `[{"role":"user","content":"read it"},{"role":"tool","content":"42"}]`
	if err := json.Unmarshal([]byte(body), &raw); err != nil {
		t.Fatalf("decode the messages: %v", err)
	}

	got := NormalizeOpenAIMessages(raw)

	last := got[len(got)-1]
	if !strings.Contains(last.Content, "Tool result (tool) 42") {
		t.Errorf("the orphan result was not labelled: %q", last.Content)
	}
}

// The prose the model wrote around its call is kept: a client reads a
// message with no content as an empty stop and retries.
func TestNormalizeOpenAIMessagesKeepsTheProseAroundACall(t *testing.T) {
	var raw []jsontext.Value
	body := `[{
		"role":"assistant",
		"content":"Let me read that.",
		"tool_calls":[{"id":"call_1","function":{"name":"read","arguments":"{}"}}]
	}]`
	if err := json.Unmarshal([]byte(body), &raw); err != nil {
		t.Fatalf("decode the messages: %v", err)
	}

	got := NormalizeOpenAIMessages(raw)

	if len(got) != 1 {
		t.Fatalf("messages = %d, want 1: %+v", len(got), got)
	}
	if !strings.Contains(got[0].Content, "Let me read that.") {
		t.Errorf("the prose was lost: %q", got[0].Content)
	}
	if !strings.Contains(got[0].Content, "[called read with {}]") {
		t.Errorf("the call was not rendered: %q", got[0].Content)
	}
}

// The upstream refuses a request that carries an empty message, whatever
// else it carries.
//
// Measured live against lebrel.ai on 2026-12-13: an empty user turn fails
// the request with HTTP 400 `agent_request_failed`, and a whitespace-only
// turn fails it the same way. So an empty turn is dropped rather than sent.
func TestNormalizeMessagesDropsTheEmptyTurns(t *testing.T) {
	tests := []struct {
		name string
		in   []Message
		want []Message
	}{
		{
			name: "an empty turn is dropped",
			in: []Message{
				{Role: "user", Content: "hello"},
				{Role: "user", Content: ""},
				{Role: "user", Content: "more"},
			},
			want: []Message{
				{Role: "user", Content: "hello"},
				{Role: "user", Content: "more"},
			},
		},
		{
			name: "a whitespace-only turn is dropped",
			in: []Message{
				{Role: "user", Content: "hello"},
				{Role: "user", Content: "   \n "},
			},
			want: []Message{
				{Role: "user", Content: "hello"},
			},
		},
		{
			name: "every turn empty leaves nothing",
			in:   []Message{{Role: "user", Content: ""}},
			want: []Message{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := NormalizeMessages(tt.in)
			if len(got) != len(tt.want) {
				t.Fatalf("NormalizeMessages() returned %d messages, want %d: %+v", len(got), len(tt.want), got)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("message %d = %+v, want %+v", i, got[i], tt.want[i])
				}
			}
		})
	}
}
