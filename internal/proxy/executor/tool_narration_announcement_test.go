package executor

import "testing"

// The production death of 2026-12-13, 23:50 WIB.
//
// The reply the client got, verbatim:
//
//	"I'll map the structure, then read the core paths. Starting with the
//	 entrypoints and the modules the brief names."
//
// The FIRST sentence is a promise the detector already read. The SECOND one
// shielded it: "Starting with the entrypoints and the modules the brief
// names" is an ANNOUNCEMENT — a gerund clause naming the step the model is
// about to take — and the claim verb "names" sits inside its own object, so
// the clause machinery read it as a finding.
//
// The reply therefore counted as a delivery, the lane never reprompted, and
// the client got prose where a tool call was expected.
func TestToolNarrationCatchesTheProductionAnnouncementThatShieldedAPromise(t *testing.T) {
	const production = "I'll map the structure, then read the core paths. " +
		"Starting with the entrypoints and the modules the brief names."
	if !toolNarrationOnly(production) {
		t.Errorf("toolNarrationOnly(%q) = false, want true — the announcement must not shield the promise", production)
	}
}

// The same reply, mid-flight.
//
// The conversation state may only make a narration MORE certain, never less.
func TestToolNarrationCatchesTheProductionAnnouncementMidFlight(t *testing.T) {
	const production = "I'll map the structure, then read the core paths. " +
		"Starting with the entrypoints and the modules the brief names."
	state := toolNarrationState{midFlight: true}
	if !toolNarrationOnlyWithState(production, state) {
		t.Errorf("toolNarrationOnlyWithState(%q, mid-flight) = false, want true", production)
	}
}

// The announcement ALONE is a promise too.
//
// The reply that died carried a promise in front of the announcement, and
// the promise was already read. The announcement is the half that was NOT,
// and it has to stand on its own: a client that receives only the
// announcement has the same dead session.
//
// The gerunds here are the ones the word-shaped rule reads on their own —
// "starting" and "reading" are the shapes it already knows. The announcement
// whose verb it does NOT know ("continuing") is reached by the structural
// rule and only when the conversation says the task is mid-flight; that is
// the rule of #120 and this change does not touch it.
func TestToolNarrationCatchesTheAnnouncementOnItsOwn(t *testing.T) {
	announcements := []string{
		"Starting with the entrypoints and the modules the brief names.",
		"Reading the entry point and the modules the brief names.",
		"Mapping the entry point and the modules the brief names.",
	}
	for _, announcement := range announcements {
		if !toolNarrationOnly(announcement) {
			t.Errorf("toolNarrationOnly(%q) = false, want true — an announcement is a promise", announcement)
		}
	}
}

// The FALSE-POSITIVE side.
//
// This is the expensive mistake: a reprompt of a delivered answer spends a
// turn of the account's daily allowance AND throws the answer away. So the
// change has to keep apart a gerund clause that ANNOUNCES a step from a
// gerund clause that DELIVERS a finding — and the difference is whether the
// clause carries a main verb of its own.
//
// The corpus of delivered answers is what a false positive would break, and
// every one of these carries a claim verb inside a gerund-led clause.
//
// The behaviour of every case here is UNCHANGED by this fix: the rule reads
// the same before and after it, and the cases are here to pin that.
func TestToolNarrationLeavesAGerundClauseThatDeliversAlone(t *testing.T) {
	deliveries := []string{
		// The gerund is the SUBJECT and the clause has a main verb of its own.
		"Reading the logs shows three errors in the router.",
		"Listing the files includes 12 entries.",
		"Opening the config exposes the port.",
		"Searching the repo requires two passes.",
		// A colon carries the finding itself.
		"Listing the files: 12 handler files.",
		// A dash carries the finding itself.
		"Reading the file - 42 lines.",
		// A purpose clause followed by a main verb.
		"Reading the file to understand the routing shows the answer is 42.",
		"Running the tests to verify the build passes.",
		// A gerund clause with a claim verb inside its object, but with a
		// main verb of its own: it delivered.
		"Starting with the entrypoints shows three modules in the brief.",
	}
	state := toolNarrationState{midFlight: true}
	for _, delivery := range deliveries {
		if toolNarrationOnlyWithState(delivery, state) {
			t.Errorf("toolNarrationOnlyWithState(%q, mid-flight) = true, want false — a delivered answer must not be reprompted", delivery)
		}
	}
}

// The same, without the state.
func TestToolNarrationLeavesAGerundClauseThatDeliversAloneNotMidFlight(t *testing.T) {
	deliveries := []string{
		"Reading the logs shows three errors in the router.",
		"Listing the files includes 12 entries.",
		"Listing the files: 12 handler files.",
		"Reading the file - 42 lines.",
		"Starting with the entrypoints shows three modules in the brief.",
	}
	for _, delivery := range deliveries {
		if toolNarrationOnly(delivery) {
			t.Errorf("toolNarrationOnly(%q) = true, want false — a delivered answer must not be reprompted", delivery)
		}
	}
}

// A promise that DELIVERS in the same turn is still a delivery.
//
// The announcement rule must not fire on the reply whose second sentence
// states a finding the model actually produced.
func TestToolNarrationLeavesAPromiseThatDeliversAlone(t *testing.T) {
	deliveries := []string{
		"I'll check the API. It returns 200.",
		"I'll check the logs. The build passes.",
		"I'll read the config; it names two providers.",
		"I'll check the API and it returns 200.",
	}
	for _, delivery := range deliveries {
		if toolNarrationOnly(delivery) {
			t.Errorf("toolNarrationOnly(%q) = true, want false — the promise delivered in the same turn", delivery)
		}
	}
}
