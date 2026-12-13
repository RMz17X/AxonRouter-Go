package executor

import (
	"regexp"
	"strings"
)

// The reply's OPERATIVE ENDING.
//
// The production observation that shaped this (2026-12-13, production
// 1.10.150): a long analysis task on the lebrel native lane
// (deepseek-v4.1-flash-uncensored) ran 701 log lines and many tool calls,
// and then died on
//
//	"The repo is large (~26k lines Go + ~10k lines Python in core paths).
//	 Let me survey the highest-risk areas before reading in depth."
//
// EXIT:0, no final report. The first sentence states a fact about the repo
// and the second one announces a step.
//
// The detector of #114 read the FIRST sentence, found no promise in it, and
// classified the whole reply as a delivery — so the lane never reprompted,
// and the client got prose where a tool call was expected.
//
// The bug is POSITIONAL, and it has two halves:
//
//   - the promise in the SECOND sentence is invisible to the rule, because
//     the rule reads the head of the reply;
//   - the delivered opener SHIELDS the promise that follows it, because the
//     delivery guard and the general rule are both read over the head.
//
// So the ending is read too. The reply's operative ending is the step it is
// about to take, and a reply that delivers AND announces its next step has
// not answered: the delivered opener must not shield the trailing promise.
//
// The two directions are both pinned, because they are what a change to this
// rule can easily break:
//
//   - a reply that delivers and STOPS is the answer the client asked for,
//     and reprompting it spends a turn of the account's daily allowance to
//     throw that answer away;
//   - a reply that delivers and then promises to act is a promise.

// toolNarrationCourtesy matches a closing that names no step.
//
// "Let me know if you need anything else" is an OFFER, not an announced
// step: it does not say the model is about to do anything, so it is not the
// operative ending of a reply. After a delivery it is a courtesy at the end
// of the answer, and reprompting would throw that answer away.
//
// On its own it is still a dead reply — the model said nothing and made no
// call — and the head rules catch that case without this exception.
var toolNarrationCourtesy = regexp.MustCompile(`(?i)^let(?:['’]s| us| me)\s+know\b`)

// toolNarrationContrast splits a sentence at a CONTRASTIVE joint.
//
// "and" is not one of them: "Let me check the logs and the config" is ONE
// promise with two objects.
//
// "but" is one, because it CONTRADICTS: what follows it qualifies what came
// before it, and the promise before the joint is not operative. "I will run
// the integration suite next, but that needs a database" says why the model
// is not going to run anything, so the promise is not the ending.
var toolNarrationContrast = regexp.MustCompile(
	`(?i)\b(?:but|though|although|however|whereas|except|unless)\b`)

// toolNarrationTrailingPromise reports whether the reply ENDS with a promise
// to act.
//
// The reply has to have more than one sentence: a single sentence is the
// head's business, and the rules over the head see the whole of it — the
// promise and the delivery inside it.
func toolNarrationTrailingPromise(text string) bool {
	sentences := toolNarrationSentences(text)
	if len(sentences) < 2 {
		return false
	}
	sentence := sentences[len(sentences)-1]
	stripped := toolNarrationStripLeadIn(toolNarrationStripPrefix(sentence))
	if stripped == "" {
		return false
	}
	// A temporal promise names its step BEFORE the frame: "Before reading
	// code, I need the entry point."
	if toolNarrationTemporalPromise(stripped) {
		return true
	}
	// The contrastive joint decides which half of the sentence is
	// operative: the promise before it is qualified, so it is not the
	// ending.
	operative := stripped
	if loc := toolNarrationContrast.FindStringIndex(stripped); loc != nil {
		operative = strings.TrimSpace(stripped[loc[1]:])
	}
	if operative == "" {
		return false
	}
	match := toolNarrationPromiseFrame.FindStringIndex(operative)
	if match == nil {
		return false
	}
	// A courtesy closing names no step.
	if toolNarrationCourtesy.MatchString(operative[match[0]:]) {
		return false
	}
	after := operative[match[1]:]
	// The step has to be an ACTION: "I'll report what I find" is a report,
	// and talking IS the work the client asked for.
	if !toolNarrationActionFollows(after) {
		return false
	}
	// A delivery inside the promise answers in this turn: "I'll check the
	// API and it returns 200" delivered.
	return !toolNarrationDelivers(after)
}

// toolNarrationSentences splits a reply into its sentences.
//
// A sentence ends at a period followed by a space, or at a line break — the
// same convention the head split uses. An exclamation mark does NOT end
// one: "Sure! Let me check…" is one thought, and splitting on it would read
// the lead-in as a sentence of its own.
//
// The period is consumed, so the sentence after it is read whole.
func toolNarrationSentences(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		for _, part := range strings.Split(line, ". ") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			out = append(out, part)
		}
	}
	return out
}
