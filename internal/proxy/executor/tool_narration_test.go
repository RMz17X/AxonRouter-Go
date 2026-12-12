package executor

import "testing"

// The detector: a promise is retried, an answer is not.
//
// The tense is what separates the two, and a retry pushes the model towards
// a call — so a detector that catches one shape too many turns a finished
// answer into a wasted turn of the account's daily allowance.
//
// The production observation that started this (2026-12-12): an agent session
// on the lebrel native lane (deepseek-v4.1-flash-uncensored) ended after one
// narration sentence, with zero tool calls, even though the prompt already
// forbade narration alone. The huge agentic system prompt dilutes the rule,
// so the lane has to check the answer itself.
func TestToolNarrationOnlySeparatesAPromiseFromAnAnswer(t *testing.T) {
	tests := []struct {
		name  string
		prose string
		want  bool
	}{
		{
			name:  "the observed production failure",
			prose: "I'll start by orienting myself in the repository to understand its structure.",
			want:  true,
		},
		{
			name:  "a promise to check",
			prose: "Let me check the configuration file first.",
			want:  true,
		},
		{
			name:  "a promise in the past tense is a report",
			prose: "I checked the configuration file and it names two providers.",
			want:  false,
		},
		{
			name:  "a delivered answer mentioning a future action",
			prose: "The build passes. I will run the integration suite next, but that needs a database.",
			want:  false,
		},
		{
			name:  "a plain short answer",
			prose: "42",
			want:  false,
		},
		{
			name:  "an answer that promises to talk rather than to act",
			prose: "I'll explain how the router picks an account.",
			want:  false,
		},
		{
			name:  "an answer that reports a result",
			prose: "The router keeps 130 session accounts and rotates them round-robin.",
			want:  false,
		},
		{
			name:  "an empty answer where a call was expected",
			prose: "",
			want:  true,
		},
		{
			name:  "a promise with a typographic apostrophe",
			prose: "I’ll start by reading the entry point.",
			want:  true,
		},
		{
			name:  "a plan that names its steps",
			prose: "First I'll read the entry point, then the router, and then I'll report what they do.",
			want:  true,
		},
		{
			name:  "an action in the first person without the promise frame",
			prose: "Mapping the repository now so I know where the handlers live.",
			want:  true,
		},
		{
			name:  "a promise to look things up in the world",
			prose: "I'll search for the upstream's model list to confirm it.",
			want:  true,
		},
		{
			name:  "a promise behind a lead-in",
			prose: "Okay, I'll check the configuration file.",
			want:  true,
		},
		{
			name:  "a promise after an exclamation mark",
			prose: "Sure! Let me check the configuration.",
			want:  true,
		},
		{
			name:  "a gerund subject carrying a delivered finding",
			prose: "Reading the logs shows three errors in the router.",
			want:  false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := toolNarrationOnly(tt.prose); got != tt.want {
				t.Errorf("toolNarrationOnly(%q) = %v, want %v", tt.prose, got, tt.want)
			}
		})
	}
}
