package executor

import "testing"

// The detector against the promise shapes that ESCAPED it.
//
// The production observation that started this (2026-12-13, production
// 1.10.148): an agent session on the lebrel native lane
// (deepseek-v4.1-flash-uncensored) ran ONE tool call and then answered with
//
//	"I'll start by mapping the repository structure and the core paths
//	 before reading code."
//
// and stopped there. The narration reprompt (#105/#106/#111) did not fire.
//
// The sentence itself is not the whole story, and these tests pin the two
// shapes around it:
//
//   - the verb list was the gate, so a promise whose verb the list did not
//     carry ("understanding", "identifying", "assessing") was read as an
//     answer and never retried;
//   - a promise that opens with a temporal clause ("Before reading the
//     code, ...") was read as a DELIVERY, because the claim list carries
//     "need" and "I need the entry point" looks like "the test needs
//     PostgreSQL".
//
// So the rule the detector applies is not "is this verb an action?" — that
// question has an open answer set and the list is always one verb short. The
// rule is "does this reply announce a step that has not happened yet?", and
// the step is announced by a MARKER, not by a verb.
//
// The false-positive side is the expensive one, and it is pinned in
// tool_narration_shapes_test.go: a genuine answer must never be retried. The
// cases below are the promises; the shapes file is the answers.

// The reported sentence, and the variants around it.
func TestToolNarrationOnlyCatchesTheMappingPromise(t *testing.T) {
	promises := []struct {
		name  string
		prose string
	}{
		{
			name:  "the reported production failure",
			prose: "I'll start by mapping the repository structure and the core paths before reading code.",
		},
		{
			name:  "the reported failure with the line break the client saw",
			prose: "I'll start by mapping the repository structure and the core paths\nbefore reading code.",
		},
		{
			name:  "the reported failure with a trailing sentence",
			prose: "I'll start by mapping the repository structure and the core paths before reading code. I'll then look at the main entry points and the routing layer to understand how requests flow.",
		},
		{
			name:  "the reported failure behind a lead-in",
			prose: "Okay, I'll start by mapping the repository structure and the core paths before reading code.",
		},
		{
			name:  "the reported failure behind markdown decoration",
			prose: "**I'll start by mapping the repository structure and the core paths before reading code.**",
		},
		{
			name:  "the reported failure as a list item",
			prose: "- I'll start by mapping the repository structure and the core paths before reading code.",
		},
		{
			// "I'll start by <verb-ing>" — the shape the report named.
			name:  "a start-by whose verb the action list did not carry",
			prose: "I'll start by understanding the codebase.",
		},
		{
			name:  "a start-by whose verb the action list did not carry, in a sentence",
			prose: "I'll start by identifying the entry points before reading any code.",
		},
		{
			name:  "a start-by with a verb the action list did not carry, plural",
			prose: "I'll start by assessing the current structure of the repository.",
		},
		{
			// "before <verb-ing>" — the other shape the report named.
			name:  "a promise that opens with a temporal clause",
			prose: "Before reading code, I need the entry point.",
		},
		{
			name:  "a promise that opens with a temporal clause and a purpose",
			prose: "Before understanding the routing, I need to read the entry point.",
		},
		{
			name:  "a promise that opens with a temporal clause and no frame",
			prose: "Before reading the configuration, the port has to be known.",
		},
		{
			// "mapping/exploring/reviewing the ... first" — the third shape
			// the report named. These already worked; they are pinned so a
			// change to the rule cannot lose them.
			name:  "a gerund that opens on the action and says first",
			prose: "Mapping the repository structure first.",
		},
		{
			name:  "a gerund that opens on the exploration and says first",
			prose: "Exploring the repository first.",
		},
		{
			name:  "a gerund that opens on the review and says first",
			prose: "Reviewing the core paths first.",
		},
		{
			// The promise's own verbs need not be actions: a promise to
			// UNDERSTAND is still a promise to do something.
			name:  "a promise to understand",
			prose: "I need to understand the routing before answering.",
		},
		{
			name:  "a promise to identify",
			prose: "Let me identify the handlers that serve the chat route.",
		},
		{
			name:  "a promise that opens with a temporal frame",
			prose: "Time to read the config and see what it says.",
		},
		{
			name:  "a we-frame promise",
			prose: "We need to check whether the port is bound.",
		},
		{
			name:  "a promise that names the step in a conditional",
			prose: "Once I have the call graph, I'll know where to look.",
		},
		{
			name:  "a promise that names the step in a plan",
			prose: "First I'll read the manifest, then I'll install the dependencies.",
		},
	}
	for _, tt := range promises {
		t.Run(tt.name, func(t *testing.T) {
			if !toolNarrationOnly(tt.prose) {
				t.Errorf("toolNarrationOnly(%q) = false, want true — a promise must be retried", tt.prose)
			}
		})
	}
}

// The other side of the same rule.
//
// A reply that announces a step by TALKING about it is a finished answer,
// not a promise: "I'll explain how to run the tests" says what it is going
// to say, and the client asked for words. The verbs that do this are a
// CLOSED class — a model can invent a new way to act, but the ways to
// merely report are a small and stable set — so the detector names them
// rather than naming every way to act.
//
// These are the answers the rule must not break. A false positive here
// spends a second turn of the account's daily allowance and then throws the
// delivered answer away.
func TestToolNarrationOnlyLeavesTheReportingAnswersAlone(t *testing.T) {
	answers := []struct {
		name  string
		prose string
	}{
		{
			name:  "a promise to explain",
			prose: "I'll explain how to run the integration tests.",
		},
		{
			name:  "a promise to describe",
			prose: "I'll describe the layout of the executor package.",
		},
		{
			name:  "a promise to summarise",
			prose: "I'll summarize what I found in the router.",
		},
		{
			name:  "a promise to mention",
			prose: "I'll mention that the port is 3177.",
		},
		{
			name:  "a promise to note",
			prose: "I'll note that the integration test needs PostgreSQL.",
		},
		{
			name:  "a promise to report",
			prose: "I'll report what the log says.",
		},
		{
			name:  "a promise to show",
			prose: "I'll show you the entry point.",
		},
		{
			name:  "a start-by whose step is a report",
			prose: "I'll start by explaining the architecture of the lane.",
		},
		{
			name:  "a promise to tell",
			prose: "I'll tell you where the handler lives.",
		},
		{
			// A temporal clause that looks like a promise but states a
			// finding: the gerund is the subject and the sentence has a
			// main verb, so it delivered.
			name:  "a temporal clause that delivered",
			prose: "Before reading the config, the port is already 3177.",
		},
		{
			name:  "a temporal clause that delivered a count",
			prose: "After listing the directory, there are 12 handler files.",
		},
		{
			// A first-person NEED that is a requirement, not an intention
			// to act: the model is telling the client what it needs.
			name:  "a stated requirement",
			prose: "The integration suite needs PostgreSQL, so it is skipped here.",
		},
		{
			// A temporal clause that delivered a finding: the gerund is
			// the subject and the sentence has a main verb.
			name:  "a temporal clause that delivered a finding",
			prose: "Before the change, the handler returned 500. Now it returns 200.",
		},
		{
			name:  "a temporal clause that delivered a count",
			prose: "After the migration, the pool holds 130 accounts.",
		},
		{
			// A reply that names a file and what it holds. The model
			// delivers the pointer, which is what the client asked for.
			name:  "an answer that points at a file",
			prose: "Here is the entry point: cmd/axonrouter/main.go.",
		},
		{
			// An answer that names two files and what each holds.
			name:  "an answer that names two files",
			prose: "The detector is in tool_narration.go and the retry in lebrel_narration.go.",
		},
		{
			// A delivered error message, quoted.
			name:  "an answer that quotes an error",
			prose: "The error is `agent_request_failed`: the upstream refused the request shape.",
		},
	}
	for _, tt := range answers {
		t.Run(tt.name, func(t *testing.T) {
			if toolNarrationOnly(tt.prose) {
				t.Errorf("toolNarrationOnly(%q) = true, want false — a delivered answer must not be retried", tt.prose)
			}
		})
	}
}
