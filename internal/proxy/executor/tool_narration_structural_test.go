package executor

import "testing"

// The STRUCTURAL rule, against shapes the word detector cannot catch.
//
// The rule that came before this one read the WORDS of a reply. It was
// right about every sentence it was shown, and it was one sentence short
// of the next one, because the ways a model can announce a step are OPEN.
//
// The tests below are the ones that pin the new half:
//
//   - a promise whose ACTION VERB the rule has never seen, caught because
//     the promise FRAME is a closed shape;
//   - a preamble that names NO step at all, caught because the conversation
//     state says the client is waiting for the next step;
//   - the answers those two must not touch.

// A promise whose action verb the rule has never seen.
//
// These verbs are not in any list in this repository: interrogate,
// juxtapose, triangulate, adjudicate, harmonize, contemplate. If the rule
// were a verb list, these are the shapes that escape it — and they are the
// shapes that end the session.
//
// They are caught because the rule reads the FRAME of the promise ("I'll
// start by", "Let's", "I'm going to", "I need to", "Before …", "Time to"),
// and the frames are a closed set. A model can invent a new way to act; it
// cannot invent a new way to say "I am about to".
func TestToolNarrationCatchesAPromiseWhoseVerbTheRuleHasNeverSeen(t *testing.T) {
	promises := []string{
		"I'll start by interrogating the collector routes.",
		"I'll start by juxtaposing the worker engine against the bridge.",
		"Let's juxtapose the worker engine against the bridge.",
		"I'm going to triangulate the storage layer.",
		"I need to adjudicate between the two implementations.",
		"Before harmonizing the journal format, I need the bridge contract.",
		"Time to contemplate the worker engine.",
		"Allow me to reconcile the two schemas.",
		"We should extrapolate the trend from the collector routes.",
	}
	for _, promise := range promises {
		if !toolNarrationOnly(promise) {
			t.Errorf("toolNarrationOnly(%q) = false, want true — a promise must be reprompted whatever verb it names", promise)
		}
	}
}

// A preamble that names NO step at all.
//
// The word detector reads markers, so a reply with no marker is invisible
// to it. These are the shapes it misses, and they are exactly the shapes
// the production model produces when it narrates in a way nobody
// enumerated: "Continuing with the worker engine." names no step, delivers
// no finding, and ends the agent's turn.
//
// The conversation state is what decides them. The client just sent tool
// results, so it is waiting for the NEXT step, and a short reply that
// carries no finding is the model announcing itself instead of acting.
func TestToolNarrationCatchesAHeaderlessPreambleMidFlight(t *testing.T) {
	preambles := []string{
		"Continuing with the worker engine.",
		"Now the collector routes.",
		"Next, the bridge.",
		"Moving on to the journal.",
		"On to the storage layer.",
		"Starting with the collector routes.",
		"Proceeding to the bridge contract.",
	}
	state := toolNarrationState{midFlight: true}
	for _, preamble := range preambles {
		if !toolNarrationOnlyWithState(preamble, state) {
			t.Errorf("toolNarrationOnlyWithState(%q, mid-flight) = false, want true — a preamble must be reprompted", preamble)
		}
	}
}

// The same preambles, NOT mid-flight.
//
// This is the false-positive side of the state rule, and it is the side
// that costs money. Without tool results in the conversation, a short reply
// that delivers nothing is ordinary chat — the user asked a question, the
// model answered briefly — and reprompting it would spend a turn of the
// account's daily allowance to get the same answer again.
//
// So the state rule does NOT fire without the state. It is the
// conversation, not the reply, that says whether the task is mid-flight.
func TestToolNarrationLeavesAHeaderlessReplyAloneWhenItIsNotMidFlight(t *testing.T) {
	replies := []string{
		"Continuing with the worker engine.",
		"Now the collector routes.",
		"Next, the bridge.",
		"Moving on to the journal.",
	}
	for _, reply := range replies {
		if toolNarrationOnlyWithState(reply, toolNarrationState{}) {
			t.Errorf("toolNarrationOnlyWithState(%q, not mid-flight) = true, want false — ordinary chat is not a narration", reply)
		}
	}
}

// The state is read from the CONVERSATION.
//
// The client knows things the reply does not: whether it just sent tool
// results. That fact is what the rule reads, and it is read from the turn
// the client sent — not guessed from the reply.
func TestToolNarrationStateIsReadFromTheToolResultInTheConversation(t *testing.T) {
	// A conversation that carries a tool result is mid-flight.
	turns := []toolNarrationTurn{
		{role: "user", content: "analyze the repository"},
		{role: "user", content: "Tool result (read_file) package main"},
	}
	if state := toolNarrationStateFromTurns(turns); !state.midFlight {
		t.Error("the state is not mid-flight — the conversation carries a tool result")
	}
	// A conversation that does not is not.
	plain := []toolNarrationTurn{
		{role: "user", content: "analyze the repository"},
	}
	if state := toolNarrationStateFromTurns(plain); state.midFlight {
		t.Error("the state is mid-flight — the conversation carries no tool result")
	}
	// An empty conversation is not.
	if state := toolNarrationStateFromTurns(nil); state.midFlight {
		t.Error("the state is mid-flight — the conversation is empty")
	}
}

// The answers the structural rule must not touch.
//
// The structural rules are broad — they fire on a whole KIND of reply — so
// the answers of that KIND are pinned here. Every one of them is a reply
// that DELIVERED, and a delivered answer is the answer the client asked
// for.
func TestToolNarrationStructuralRuleLeavesDeliveredAnswersAlone(t *testing.T) {
	answers := []struct {
		name  string
		prose string
	}{
		{name: "a short direct answer", prose: "42"},
		{name: "a yes", prose: "Yes."},
		{name: "a path", prose: "cmd/axonrouter/main.go"},
		{name: "a short fact", prose: "The port is 3177."},
		{name: "a delivered finding", prose: "The file is empty."},
		{name: "a refusal", prose: "I cannot access the network."},
		{name: "a refusal with a reason", prose: "I can't access the network from here, so I cannot check the upstream's model list."},
		{name: "a done", prose: "Done."},
		{name: "a report with a heading", prose: "Summary:\n\n- the entry point is cmd/axonrouter/main.go\n- the router lives in internal/proxy"},
		{name: "a delivery with a courtesy", prose: "The port is 3177. Let me know if you need more."},
		{name: "a delivery with a past-tense action", prose: "I searched the repo for the handler and found it in chat/route.go."},
		{name: "a delivery that names two files", prose: "The detector is in tool_narration.go and the retry in lebrel_narration.go."},
	}
	state := toolNarrationState{midFlight: true}
	for _, tt := range answers {
		t.Run(tt.name, func(t *testing.T) {
			if toolNarrationOnlyWithState(tt.prose, state) {
				t.Errorf("toolNarrationOnlyWithState(%q, mid-flight) = true, want false — a delivered answer must not be reprompted", tt.prose)
			}
		})
	}
}

// A long report is never reprompted.
//
// This is the length signal of the structural rule, and it is pinned from
// both sides: a long reply that carries findings is the answer, and a
// second turn of the allowance would buy nothing.
func TestToolNarrationStructuralRuleLeavesALongReportAlone(t *testing.T) {
	report := "Findings:\n\n" +
		"1. internal/proxy/executor/tool_narration.go:398 reads the reply and decides whether it is a promise.\n" +
		"2. internal/proxy/executor/lebrel_narration.go:196 checks whether the reply carried a call.\n" +
		"3. The reprompt ladder is three deep, and every attempt escalates the wording.\n\n" +
		"```go\nif len(calls) > 0 {\n\treturn first, nil\n}\n```\n\n" +
		"The detector is in tool_narration.go and the retry is in lebrel_narration.go. " +
		"The rule itself is in tool_narration_structural.go, and it decides by shape rather than by vocabulary."
	state := toolNarrationState{midFlight: true}
	if toolNarrationOnlyWithState(report, state) {
		t.Error("a long report was reprompted — the client lost its answer")
	}
}

// A long report that OPENS with a promise is still a report.
//
// The promise frames the report, and the report is what the client asked
// for. The word detector has always made this call — a long answer has
// delivered something, whatever it opens with — and the structural rule
// keeps it.
func TestToolNarrationStructuralRuleLeavesALongReportThatOpensWithAPromiseAlone(t *testing.T) {
	report := "I'll start by reading the core paths, and here is what I found.\n\n" +
		"1. internal/proxy/executor/tool_narration.go:398 reads the reply.\n" +
		"2. internal/proxy/executor/lebrel_narration.go:196 checks for a call.\n" +
		"3. The retry ladder is three deep.\n\n" +
		"The detector is in tool_narration.go and the retry is in lebrel_narration.go. " +
		"There are 12 handler files in the chat package and 3 in the executor package, " +
		"and the narration metric is router_tool_narrations_total."
	if toolNarrationOnly(report) {
		t.Error("a long report that opens with a promise was reprompted — the client lost its answer")
	}
}

// An empty reply is a narration.
//
// There is nothing there to be an answer, so the turn is worth one more
// try. The rule is unchanged here: the empty-answer path is the same path
// the empty-answer retry of #106 already used.
func TestToolNarrationEmptyReplyIsANarration(t *testing.T) {
	if !toolNarrationOnly("") {
		t.Error("an empty reply was not reprompted — the turn produced nothing")
	}
	if !toolNarrationOnlyWithState("", toolNarrationState{midFlight: true}) {
		t.Error("an empty reply was not reprompted mid-flight")
	}
}

// The rule is CONSERVATIVE about ordinary chat.
//
// Most replies that carry no tool call are ordinary chat, and a rule that
// had to answer "promise or answer" for every one of them would be wrong
// often. So a short reply that delivers nothing, on a request that was not
// mid-flight, is left alone.
func TestToolNarrationLeavesOrdinaryChatAlone(t *testing.T) {
	chats := []string{
		"Hello.",
		"Thanks!",
		"How can I help you today?",
		"Sure, what would you like to know?",
	}
	for _, chat := range chats {
		if toolNarrationOnly(chat) {
			t.Errorf("toolNarrationOnly(%q) = true, want false — ordinary chat is not a narration", chat)
		}
	}
}
