package lebrel

import (
	"testing"
)

// The upstream answers 400 on a `system` role, so the system instruction is
// folded into the following user turn. This is the bridge's quirk and it is
// preserved: a client that sends a system prompt must still get an answer.
func TestNormalizeMessages(t *testing.T) {
	tests := []struct {
		name string
		in   []Message
		want []Message
	}{
		{
			name: "a plain user turn passes through",
			in:   []Message{{Role: "user", Content: "hello"}},
			want: []Message{{Role: "user", Content: "hello"}},
		},
		{
			name: "a system message is folded into the user turn",
			in:   []Message{{Role: "system", Content: "be brief"}, {Role: "user", Content: "hello"}},
			want: []Message{{Role: "user", Content: "System instructions:\nbe brief\n\nhello"}},
		},
		{
			name: "several system messages join into one block",
			in: []Message{
				{Role: "system", Content: "be brief"},
				{Role: "system", Content: "be kind"},
				{Role: "user", Content: "hello"},
			},
			want: []Message{{Role: "user", Content: "System instructions:\nbe brief\n\nbe kind\n\nhello"}},
		},
		{
			name: "a trailing system message is kept as a user turn",
			in:   []Message{{Role: "user", Content: "hello"}, {Role: "system", Content: "be brief"}},
			want: []Message{
				{Role: "user", Content: "hello"},
				{Role: "user", Content: "System instructions:\nbe brief"},
			},
		},
		{
			name: "an assistant turn becomes a user turn",
			in:   []Message{{Role: "assistant", Content: "hi"}},
			want: []Message{{Role: "user", Content: "hi"}},
		},
		{
			name: "an unknown role becomes a user turn",
			in:   []Message{{Role: "tool", Content: "result"}},
			want: []Message{{Role: "user", Content: "result"}},
		},
		{
			name: "an empty system message is dropped",
			in:   []Message{{Role: "system", Content: ""}, {Role: "user", Content: "hello"}},
			want: []Message{{Role: "user", Content: "hello"}},
		},
		{
			name: "an empty message list stays empty",
			in:   nil,
			want: []Message{},
		},
		{
			name: "the order is preserved",
			in: []Message{
				{Role: "system", Content: "rules"},
				{Role: "user", Content: "first"},
				{Role: "assistant", Content: "answer"},
				{Role: "user", Content: "second"},
			},
			want: []Message{
				{Role: "user", Content: "System instructions:\nrules\n\nfirst"},
				{Role: "user", Content: "answer"},
				{Role: "user", Content: "second"},
			},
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

// The output budget is read from the request, and the ceiling holds.
func TestMaxTokensFromBody(t *testing.T) {
	tests := []struct {
		name string
		body string
		want int
	}{
		{name: "max_tokens", body: `{"max_tokens":100}`, want: 100},
		{name: "max_completion_tokens", body: `{"max_completion_tokens":200}`, want: 200},
		{name: "max_tokens wins", body: `{"max_tokens":100,"max_completion_tokens":200}`, want: 100},
		{name: "no budget at all", body: `{}`, want: DefaultMaxTokens},
		{name: "a zero budget is the default", body: `{"max_tokens":0}`, want: DefaultMaxTokens},
		{name: "a negative budget is the default", body: `{"max_tokens":-5}`, want: DefaultMaxTokens},
		{name: "the ceiling holds", body: `{"max_tokens":99999}`, want: MaxTokensLimit},
		{name: "a malformed body is the default", body: `not json`, want: DefaultMaxTokens},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := MaxTokensFromBody([]byte(tt.body)); got != tt.want {
				t.Errorf("MaxTokensFromBody() = %d, want %d", got, tt.want)
			}
		})
	}
}

// The model is read out of the request and normalized onto the upstream's own
// id: the free models are served under their full `lebrel/…` name.
func TestModelFromBody(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		want    string
		wantErr bool
	}{
		{name: "a bare model is prefixed", body: `{"model":"deepseek-v4.1-flash-uncensored"}`, want: "lebrel/deepseek-v4.1-flash-uncensored"},
		{name: "a prefixed model passes through", body: `{"model":"lebrel/deepseek-v4.1-flash-uncensored"}`, want: "lebrel/deepseek-v4.1-flash-uncensored"},
		{name: "a doubled prefix is collapsed", body: `{"model":"lebrel/lebrel/deepseek-v4.1-flash-uncensored"}`, want: "lebrel/deepseek-v4.1-flash-uncensored"},
		{name: "a tripled prefix is collapsed", body: `{"model":"lebrel/lebrel/lebrel/glm-5.3-flash-uncensored"}`, want: "lebrel/glm-5.3-flash-uncensored"},
		{name: "the name is trimmed", body: `{"model":"  lebrel/glm-5.3-flash-uncensored  "}`, want: "lebrel/glm-5.3-flash-uncensored"},
		{name: "no model at all", body: `{}`, wantErr: true},
		{name: "a malformed body", body: `not json`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ModelFromBody([]byte(tt.body))
			if (err != nil) != tt.wantErr {
				t.Fatalf("ModelFromBody() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if got != tt.want {
				t.Errorf("ModelFromBody() = %q, want %q", got, tt.want)
			}
		})
	}
}

// The decrypted response is read for the assistant's text.
func TestExtractText(t *testing.T) {
	tests := []struct {
		name  string
		plain string
		want  string
	}{
		{
			name:  "one delta",
			plain: "data: {\"type\":\"text_delta\",\"delta\":\"hello\"}\n",
			want:  "hello",
		},
		{
			name:  "several deltas join",
			plain: "data: {\"type\":\"text_delta\",\"delta\":\"hello \"}\ndata: {\"type\":\"text_delta\",\"delta\":\"world\"}\n",
			want:  "hello world",
		},
		{
			name:  "a lifecycle frame is skipped",
			plain: "data: {\"type\":\"turn_start\"}\ndata: {\"type\":\"text_delta\",\"delta\":\"hello\"}\ndata: [DONE]\n",
			want:  "hello",
		},
		{
			name:  "a line that is not a data frame is skipped",
			plain: "event: message\ndata: {\"type\":\"text_delta\",\"delta\":\"hello\"}\n",
			want:  "hello",
		},
		{
			name:  "a malformed frame is skipped",
			plain: "data: {not json}\ndata: {\"type\":\"text_delta\",\"delta\":\"hello\"}\n",
			want:  "hello",
		},
		{
			name:  "an empty response",
			plain: "",
			want:  "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := extractText([]byte(tt.plain)); got != tt.want {
				t.Errorf("extractText() = %q, want %q", got, tt.want)
			}
		})
	}
}
