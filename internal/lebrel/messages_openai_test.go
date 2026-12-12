package lebrel

import (
	"encoding/json/jsontext"
	"testing"

	json "encoding/json/v2"
)

// The folding must happen on the path production runs.
//
// NormalizeOpenAIMessages is what the executor calls; NormalizeMessages is
// the rule. A test on the rule alone proves nothing about the request the
// upstream actually receives, so these cases go through the entry point the
// executor uses.
func TestNormalizeOpenAIMessagesFoldsTheRoles(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []Message
	}{
		{
			name: "a system message is folded into the user turn",
			in:   `[{"role":"system","content":"rules"},{"role":"user","content":"first"}]`,
			want: []Message{
				{Role: "user", Content: "System instructions:\nrules\n\nfirst"},
			},
		},
		{
			name: "several system messages join into one block",
			in:   `[{"role":"system","content":"one"},{"role":"system","content":"two"},{"role":"user","content":"go"}]`,
			want: []Message{
				{Role: "user", Content: "System instructions:\none\n\ntwo\n\ngo"},
			},
		},
		{
			name: "an assistant turn becomes a user turn",
			in:   `[{"role":"user","content":"hi"},{"role":"assistant","content":"hello"}]`,
			want: []Message{
				{Role: "user", Content: "hi"},
				{Role: "user", Content: "hello"},
			},
		},
		{
			name: "a role the upstream does not know becomes user",
			in:   `[{"role":"developer","content":"result"}]`,
			want: []Message{
				{Role: "user", Content: "result"},
			},
		},
		{
			name: "a tool turn becomes a labelled result",
			in:   `[{"role":"tool","content":"result"}]`,
			want: []Message{
				{Role: "user", Content: "Tool result (tool) result"},
			},
		},
		{
			name: "a trailing system message is kept as a user turn",
			in:   `[{"role":"user","content":"hi"},{"role":"system","content":"rules"}]`,
			want: []Message{
				{Role: "user", Content: "hi"},
				{Role: "user", Content: "System instructions:\nrules"},
			},
		},
		{
			name: "multi-part content is flattened to its text parts",
			in:   `[{"role":"user","content":[{"type":"text","text":"one"},{"type":"text","text":"two"}]}]`,
			want: []Message{
				{Role: "user", Content: "one\ntwo"},
			},
		},
		{
			name: "a plain user turn is untouched",
			in:   `[{"role":"user","content":"hi"}]`,
			want: []Message{
				{Role: "user", Content: "hi"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var raw []jsontext.Value
			if err := json.Unmarshal([]byte(tt.in), &raw); err != nil {
				t.Fatalf("decode the messages: %v", err)
			}
			got := NormalizeOpenAIMessages(raw)
			if len(got) != len(tt.want) {
				t.Fatalf("NormalizeOpenAIMessages() returned %d messages, want %d: %+v", len(got), len(tt.want), got)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("message %d = %+v, want %+v", i, got[i], tt.want[i])
				}
			}
			// The upstream answers 400 on a system role, so no message may
			// reach it carrying one.
			for i, message := range got {
				if message.Role == "system" {
					t.Errorf("message %d still carries a system role", i)
				}
			}
		})
	}
}

// The folding must not happen twice.
//
// The messages are folded on the way out of the request builder and again
// on the way onto the wire, so the second pass has to be a no-op on an
// already-folded list: a folded instruction must not be folded a second
// time into the next turn.
func TestNormalizeMessagesIsIdempotent(t *testing.T) {
	raw := []Message{
		{Role: "system", Content: "rules"},
		{Role: "user", Content: "first"},
		{Role: "assistant", Content: "answer"},
	}
	once := NormalizeMessages(raw)
	twice := NormalizeMessages(once)
	if len(once) != len(twice) {
		t.Fatalf("the second pass changed the length: %d then %d", len(once), len(twice))
	}
	for i := range once {
		if once[i] != twice[i] {
			t.Errorf("message %d = %+v after the second pass, want %+v", i, twice[i], once[i])
		}
	}
}
