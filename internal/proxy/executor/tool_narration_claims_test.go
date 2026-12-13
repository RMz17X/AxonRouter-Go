package executor

import "testing"

// The claims the PR body makes about the rule, verified in one place.
//
// Each of these was checked by hand while the rule was built, and each one
// is a claim the PR body makes about what the rule does.

// The rule decides by SHAPE, not by vocabulary.
//
// A promise whose action verb the repository has never seen is caught,
// because the promise FRAME is a closed shape.
func TestClaimTheRuleCatchesAnUnseenVerb(t *testing.T) {
	promises := []string{
		"I'll start by interrogating the collector routes.",
		"Let's juxtapose the worker engine against the bridge.",
		"I'm going to triangulate the storage layer.",
		"Time to contemplate the worker engine.",
		"Allow me to reconcile the two schemas.",
	}
	for _, promise := range promises {
		if !toolNarrationOnly(promise) {
			t.Errorf("toolNarrationOnly(%q) = false, want true — the rule reads the promise FRAME, not the verb", promise)
		}
	}
}

// The rule reaches a preamble that names NO step.
//
// This is the shape the word detector could not reach at all: there is no
// marker to read, so only the conversation state can decide it.
func TestClaimTheRuleReachesAHeaderlessPreamble(t *testing.T) {
	preambles := []string{
		"Continuing with the worker engine.",
		"Now the collector routes.",
		"Next, the bridge.",
		"Moving on to the journal.",
	}
	state := toolNarrationState{midFlight: true}
	for _, preamble := range preambles {
		if !toolNarrationOnlyWithState(preamble, state) {
			t.Errorf("toolNarrationOnlyWithState(%q, mid-flight) = false, want true — the state reaches what the words cannot", preamble)
		}
	}
}

// The rule does NOT reach ordinary chat.
//
// The same replies, without the state, are ordinary chat and are left
// alone. This is the false-positive side of the state rule.
func TestClaimTheRuleLeavesOrdinaryChatAlone(t *testing.T) {
	replies := []string{
		"Continuing with the worker engine.",
		"Now the collector routes.",
		"Hello.",
		"Thanks!",
	}
	for _, reply := range replies {
		if toolNarrationOnlyWithState(reply, toolNarrationState{}) {
			t.Errorf("toolNarrationOnlyWithState(%q, not mid-flight) = true, want false — ordinary chat is not a narration", reply)
		}
	}
}

// The rule carries no OPEN-ENDED verb list.
//
// The claim is that the promise frames are closed shapes and the segment
// scan's shared subject is found structurally. A fresh participle has to
// work, and it has to work for a PROMISE too — not only for a delivery.
func TestClaimAFreshParticipleWorksInBothDirections(t *testing.T) {
	// A delivery whose verb is fresh: the reply delivered, so it is left
	// alone.
	deliveries := []string{
		"I grepped the repo and located the handler in chat/route.go.",
		"I rummaged the tree and surfaced the entry point.",
	}
	state := toolNarrationState{midFlight: true}
	for _, delivery := range deliveries {
		if toolNarrationOnlyWithState(delivery, state) {
			t.Errorf("toolNarrationOnlyWithState(%q, mid-flight) = true, want false — a fresh participle is still a delivery", delivery)
		}
	}
	// A promise whose verb is fresh: the reply promised, so it is
	// reprompted. The frame carries it, whatever the verb is.
	promises := []string{
		"I'll start by interrogating the collector routes.",
		"Let me adjudicate the two schemas.",
	}
	for _, promise := range promises {
		if !toolNarrationOnlyWithState(promise, state) {
			t.Errorf("toolNarrationOnlyWithState(%q, mid-flight) = false, want true — a fresh participle is still a promise", promise)
		}
	}
}
