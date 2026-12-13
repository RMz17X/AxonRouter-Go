package executor

import "testing"

// The counter-cases the review asked for.
//
// The structural rule fires on a KIND of reply, so the answers of that KIND
// are what can break it. Two classes were missing from the corpus, and both
// were real regressions:
//
//   - a short ANSWER that carries no delivery marker, on a lane that
//     receives prompts in more than one language;
//   - a LEAD-IN in front of an answer.
//
// The corpus before this file had no member of either class, which is
// exactly why they got through.

// A short answer that carries no delivery marker.
//
// These are answers a client can read, and they carry none of the
// finality markers: no claim verb, no path, no finding, no report shape.
// The rule reaches every short reply that matches none of the markers, so
// without a counter-case these are reprompted — spending a turn of the
// account's daily allowance and risking the answer.
//
// The lane serves an uncensored model endpoint that plausibly receives
// prompts in more than one language, so a non-English answer is a real
// case and not a theoretical one.
func TestToolNarrationLeavesAMarkerlessAnswerAlone(t *testing.T) {
	answers := []string{
		"Run the tests first.",
		"Use the bash tool.",
		"Le port est 3177.",
		"Der Port ist 3177.",
		"El puerto es 3177.",
		"Use the left panel.",
		"Start from the second file.",
	}
	state := toolNarrationState{midFlight: true}
	for _, answer := range answers {
		if toolNarrationOnlyWithState(answer, state) {
			t.Errorf("toolNarrationOnlyWithState(%q, mid-flight) = true, want false — a markerless answer is still an answer", answer)
		}
	}
}

// The announcements the rule DOES have to reach.
//
// These are the counter-case to the one above: they are short, they carry
// no delivery marker either, and they are preambles. What separates them
// is the OPENING — an announcement opens on a gerund or on a
// fragment-initial function word, and an answer opens on something else.
func TestToolNarrationStillReachesTheAnnouncement(t *testing.T) {
	announcements := []string{
		"Continuing with the worker engine.",
		"Now the collector routes.",
		"Next, the bridge.",
		"Moving on to the journal.",
		"On to the storage layer.",
		"Reading the entry point next.",
		"Working through the collector routes now.",
	}
	state := toolNarrationState{midFlight: true}
	for _, announcement := range announcements {
		if !toolNarrationOnlyWithState(announcement, state) {
			t.Errorf("toolNarrationOnlyWithState(%q, mid-flight) = false, want true — an announcement must be reprompted", announcement)
		}
	}
}

// A LEAD-IN in front of an answer.
//
// "Okay. 42." is a lead-in followed by an answer, and the answer is what
// the client gets. The lead-in must not hide the answer's markers: the
// structural markers are anchored at the start of a reply, and a lead-in in
// front of them made a refusal and a question read as preambles.
func TestToolNarrationLeavesALeadInAnswerAlone(t *testing.T) {
	answers := []string{
		"Okay. 42.",
		"Sure! Yes.",
		"Alright. I cannot access the network.",
		"Got it. The port is 3177.",
		"Okay. Which file should I open first?",
	}
	state := toolNarrationState{midFlight: true}
	for _, answer := range answers {
		if toolNarrationOnlyWithState(answer, state) {
			t.Errorf("toolNarrationOnlyWithState(%q, mid-flight) = true, want false — a lead-in must not hide the answer", answer)
		}
	}
}

// A lead-in in front of a PROMISE is still a promise.
//
// The other side of the same strip: "Okay. I'll start by mapping the
// repository" announces the step, and the lead-in does not change that.
func TestToolNarrationStillReachesAPromiseBehindALeadIn(t *testing.T) {
	promises := []string{
		"Okay. I'll start by mapping the repository structure and the core paths before reading code.",
		"Sure! I'll start by understanding the codebase.",
		"Got it. Let me check the configuration file.",
	}
	state := toolNarrationState{midFlight: true}
	for _, promise := range promises {
		if !toolNarrationOnlyWithState(promise, state) {
			t.Errorf("toolNarrationOnlyWithState(%q, mid-flight) = false, want true — a lead-in must not hide the promise", promise)
		}
	}
}

// A reply that is nothing BUT a lead-in.
//
// "Okay." on its own delivered nothing and made no call, so it reads as a
// dead reply. The word-shaped rule has never caught it — a bare lead-in
// names no step — and the inverted rule leaves it exactly as it found it: a
// lead-in is a GREETING, and a greeting is a finished turn the client can
// read.
//
// The reply that IS caught on its own is the COURTESY closing, which names
// an offer the client can act on ("Let me know if you need anything
// else.") — that one is a dead reply the lane asks about.
func TestToolNarrationLeavesALoneLeadInAlone(t *testing.T) {
	leadIns := []string{
		"Okay.",
		"Sure!",
		"Alright.",
	}
	state := toolNarrationState{midFlight: true}
	for _, leadIn := range leadIns {
		if toolNarrationOnlyWithState(leadIn, state) {
			t.Errorf("toolNarrationOnlyWithState(%q, mid-flight) = true, want false — a bare lead-in is a greeting, and a greeting is an answer", leadIn)
		}
	}
}
