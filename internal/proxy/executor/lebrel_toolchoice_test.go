package executor

import "testing"

// A request that turned its tools off declares none.
//
// `tool_choice: "none"` means the client does not want a call, so the lane
// must not treat it as a tool request: no tool prompt, no tool recovery, and
// — the part that costs something — no narration retry, because a turn of
// the account's daily allowance spent on it is a turn spent for nothing.
func TestLebrelToolChoiceNoneDeclaresNoTools(t *testing.T) {
	tests := []struct {
		name string
		body string
		want int
	}{
		{
			name: "no tool_choice",
			body: `{"model":"m","messages":[],"tools":[{"type":"function","function":{"name":"read_file"}}]}`,
			want: 1,
		},
		{
			name: "tool_choice none",
			body: `{"model":"m","messages":[],"tool_choice":"none","tools":[{"type":"function","function":{"name":"read_file"}}]}`,
			want: 0,
		},
		{
			name: "tool_choice auto",
			body: `{"model":"m","messages":[],"tool_choice":"auto","tools":[{"type":"function","function":{"name":"read_file"}}]}`,
			want: 1,
		},
		{
			name: "tool_choice required",
			body: `{"model":"m","messages":[],"tool_choice":"required","tools":[{"type":"function","function":{"name":"read_file"}}]}`,
			want: 1,
		},
		{
			name: "tool_choice pins a function",
			body: `{"model":"m","messages":[],"tool_choice":{"type":"function","function":{"name":"read_file"}},"tools":[{"type":"function","function":{"name":"read_file"}}]}`,
			want: 1,
		},
		{
			name: "no tools at all",
			body: `{"model":"m","messages":[],"tool_choice":"none"}`,
			want: 0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := len(lebrelToolsFromBody([]byte(tt.body))); got != tt.want {
				t.Errorf("lebrelToolsFromBody() returned %d tools, want %d", got, tt.want)
			}
		})
	}
}
