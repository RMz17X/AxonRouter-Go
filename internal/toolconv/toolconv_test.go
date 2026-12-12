package toolconv

import "testing"

// The call line is the convention the tool prompt names, and the two lanes
// that render tool calls as prompt text share this spelling.
//
// A call without arguments renders without the "with" clause: "with " and
// nothing after it reads as a truncated call.
func TestRenderCall(t *testing.T) {
	tests := []struct {
		name string
		call string
		args string
		want string
	}{
		{
			name: "a call with arguments",
			call: "read",
			args: `{"path":"README.md"}`,
			want: `[called read with {"path":"README.md"}]`,
		},
		{
			name: "a call without arguments",
			call: "list",
			want: "[called list]",
		},
		{
			name: "a call without a name renders nothing",
			call: "",
			args: "{}",
			want: "",
		},
		{
			name: "empty arguments are not rendered",
			call: "read",
			args: "",
			want: "[called read]",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := RenderCall(tt.call, tt.args); got != tt.want {
				t.Errorf("RenderCall(%q, %q) = %q, want %q", tt.call, tt.args, got, tt.want)
			}
		})
	}
}

// The calls keep the order the model made them in: a client that runs them in
// order gets the same order.
func TestRenderCallsKeepsTheOrder(t *testing.T) {
	got := RenderCalls([]Call{
		{Name: "read", Arguments: `{"path":"a"}`},
		{Name: "list"},
		{Name: "grep", Arguments: `{"q":"x"}`},
	})
	want := "[called read with {\"path\":\"a\"}]\n" +
		"[called list]\n" +
		"[called grep with {\"q\":\"x\"}]"
	if got != want {
		t.Errorf("RenderCalls() = %q, want %q", got, want)
	}
}

// A call the model cannot name is a call it cannot have made, so it is not
// rendered at all.
func TestRenderCallsSkipsTheNameless(t *testing.T) {
	got := RenderCalls([]Call{
		{Arguments: "{}"},
		{Name: "read"},
	})
	if got != "[called read]" {
		t.Errorf("RenderCalls() = %q, want %q", got, "[called read]")
	}
}

// The result line names the tool that produced the text, so the model can
// tell a fetched fact from an ordinary user turn.
func TestRenderResult(t *testing.T) {
	tests := []struct {
		name string
		tool string
		text string
		want string
	}{
		{
			name: "a named result",
			tool: "read",
			text: "package main",
			want: "Tool result (read) package main",
		},
		{
			name: "an unnamed result still labels itself",
			tool: "",
			text: "42",
			want: "Tool result (tool) 42",
		},
		{
			name: "an empty result still renders",
			tool: "read",
			text: "",
			want: "Tool result (read)",
		},
		{
			name: "a whitespace-only result still renders",
			tool: "read",
			text: "  \n ",
			want: "Tool result (read)",
		},
		{
			name: "the text is trimmed",
			tool: "read",
			text: "  package main  ",
			want: "Tool result (read) package main",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := RenderResult(tt.tool, tt.text); got != tt.want {
				t.Errorf("RenderResult(%q, %q) = %q, want %q", tt.tool, tt.text, got, tt.want)
			}
		})
	}
}
