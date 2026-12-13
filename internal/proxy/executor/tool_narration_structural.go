package executor

import (
	"regexp"
	"strings"

	"axonrouter/proxy/internal/toolconv"
)

// The STRUCTURAL rule.
//
// The sentence-shape detector that came before this file (#105, #111, #114,
// #116, #118) answered one question by reading the WORDS of a reply:
//
//	does this reply announce a step that has not happened yet?
//
// It decided that with markers — a promise frame, "start by", a temporal
// clause — and it was right about every sentence it was shown. It was also
// wrong in the only way that matters, because the set of ways a model can
// announce a step is OPEN: read, search, understand, assess, identify,
// triage, correlate, map, survey, and the next verb the model happens to
// choose. Five production incidents in one day (#105, #111, #114, #116,
// #118) each closed one hole and each exposed the next, and the shape of
// the fix was wrong: enumerating sentences is whack-a-mole, and the model
// holds the hammer.
//
// So the rule adds a SECOND question, asked of the reply's SHAPE rather
// than its vocabulary:
//
//	is this reply structurally a FINISHED ANSWER?
//
// and the structural signals that decide it are:
//
//  1. LENGTH and STRUCTURE. A final report is long, multi-paragraph, and
//     carries findings — file:line references, paths, lists, counts. A
//     narration death is one to three sentences.
//  2. CONVERSATION STATE. If the client just sent tool results, the task is
//     mid-flight: the client ran a tool and is waiting for the NEXT step,
//     so a short reply that delivers no finding is a preamble.
//  3. COMPLETION MARKERS versus open-ended promise markers. A reply that
//     announces it is going to TALK about what it found is an answer,
//     because talking IS the work the client asked for.
//
// The rule fires only when ALL of these hold:
//
//   - tools are declared in the request, AND
//   - the reply contains no tool call, AND
//   - the reply is NOT a plausible final answer.
//
// The last condition is the expensive one — a false positive spends a turn
// of the account's daily allowance AND throws a delivered answer away — so
// it is the part that gets the most care, and it is the part that carries
// the tests.
//
// This rule is provider-agnostic on purpose: the question is the same on
// every lane whose tools travel as a prompt convention rather than as a
// protocol parameter.

// toolNarrationFinalMinLength is the length below which a reply cannot be a
// final report.
//
// A report is never one sentence. The threshold is deliberately low — it is
// a floor, not a target — because the false-positive side is the expensive
// one: a long reply that delivers a finding is the answer the client is
// waiting for, and reprompting it throws that answer away.
const toolNarrationFinalMinLength = 240

// toolNarrationFinalMinWords is the word count below which a reply cannot be
// a final report.
//
// The character count alone is a weak signal, because a reply can be long in
// characters and short in substance (a run-on sentence). The word count is
// the same measurement in the unit a reader thinks in, and the two together
// are harder to satisfy by accident.
const toolNarrationFinalMinWords = 40

// toolNarrationFindingMarker matches the shapes a FINDING takes.
//
// A finding is not a word: it is a pointer. A file:line reference, a path,
// a count with a unit, a list of items, a code fence — these are the marks
// of a reply that carried RESULTS rather than intentions.
//
// The list is closed on purpose and for the same reason the promise-marker
// list is: these are the shapes a model produces when it reports, and the
// ways to merely INTEND are open, so the report side is the side that can be
// enumerated.
// toolNarrationLinkPattern matches a LINK.
//
// The pointer is the answer: a reply that carries one delivered something
// the client can act on, wherever in the reply it sits.
const toolNarrationLinkPattern = `https?://\S+`

// toolNarrationLink matches a link in a reply.
var toolNarrationLink = regexp.MustCompile(`(?i)` + toolNarrationLinkPattern)

var toolNarrationFindingMarker = regexp.MustCompile(
	`(?i)(?:` +
		// A LINK. The pointer IS the answer: "See https://example.com/docs
		// for the details" delivered a reference, and a rule that read it
		// as a preamble would reprompt it and throw the link away.
		` + toolNarrationLinkPattern + ` +
		// A file:line reference — the classic pointer at a finding.
		`\b[\w./-]+\.(?:go|py|ts|tsx|js|jsx|md|json|ya?ml|sh|sql|rs|java|c|h|cpp|css|html)\b` +
		// A PATH. It has to look like one.
		//
		// A bare slash is not enough: "collector routes/storage" is two nouns
		// the model was naming, not a file, and reading it as a pointer
		// turned the production narration into a delivery. So the path must
		// carry a FILE EXTENSION somewhere in it — "internal/proxy/executor
		// /tool_narration.go" — or be anchored at a slash, which is how a
		// root-relative path is written.
		`|` + `\b(?:[\w.-]+/){1,}[\w.-]*[\w-]\.(?:go|py|ts|tsx|js|jsx|md|json|ya?ml|sh|sql|rs|java|c|h|cpp|css|html|txt|cfg|ini|toml)\b` +
		`|` + `(?:^|[\s(])/(?:[\w.-]+/)*[\w.-]+` +
		// A code fence.
		//
		// A fence around PROSE is not a finding: "```\nI'll read the entry
		// point.\n```" is a promise with a fence around it, and reading the
		// fence as a finding would turn the promise into a delivery. So the
		// fence has to open a fence whose body carries code — a language
		// tag, or a line that is not prose.
		`|` + "```(?:\\w+\\n|\\n[^\\n]*[{}()=;]|\\n\\n)" +
		// A numbered or bulleted list item that CARRIES a pointer.
		//
		// A bullet in front of prose is not a finding: "- I'll start by
		// mapping the repository" is a promise with decoration in front of
		// it, and reading the bullet as a finding would turn the production
		// narration into a delivery. So the list item has to carry a path or
		// a link of its own.
		`|` + `(?m)^\s*(?:[-*+]\s+|\d+[.)]\s+)[^\n]*(?:\b(?:[\w.-]+/){1,}[\w.-]*[\w-]\.(?:go|py|ts|tsx|js|jsx|md|json|ya?ml|sh|sql|rs|java|c|h|cpp|css|html|txt|cfg|ini|toml)\b|https?://)` +
		// A count with a unit — "12 handler files", "3 errors".
		`|` + `\b\d+\s+(?:files?|errors?|tests?|lines?|handlers?|modules?|packages?|rows?|accounts?|tools?|endpoints?|routes?|calls?|turns?|items?|entries?|steps?|repos?|seconds?|ms)\b` +
		`)`)

// toolNarrationCompletionMarker matches the markers of a FINISHED answer.
//
// These are the shapes a reply takes when the model considers its work done:
// the model closing ("Done.", "Understood."), and a heading that names the
// shape of what follows ("Summary:", "Findings:"). A report announces its
// own shape.
//
// The completion markers are CLOSED and the promise markers are CLOSED, and
// the reason is the same on both sides: a reply has a small number of ways
// to say "I am done" and a small number of ways to say "I am starting", but
// an open number of ways to say "let me go and look at something".
var toolNarrationCompletionMarker = regexp.MustCompile(
	`(?i)(?:` +
		// "Done", "Understood", "Confirmed" — the model closing.
		`^\s*(?:done|understood|confirmed|complete|completed|finished)\b` +
		// A heading that names the shape of what follows — "Summary:",
		// "Findings:". A report announces its own shape.
		`|\b(?:summary|findings?|conclusion|overview|analysis|answer|result|verdict|recommendation)s?\s*:` +
		`)`)

// toolNarrationExplicitPromise reports whether the reply announces a step
// outright.
//
// It is the one signal that pre-empts the soft final-answer markers: a
// refusal and a question are answers, but a refusal or a question that
// ALSO names a step is that step's announcement.
//
// The marker set is closed — the promise frames, plus "start by" — because
// it names the SHAPE of the promise and not the act it names.
func toolNarrationExplicitPromise(text string) bool {
	if toolNarrationPromiseFrame.MatchString(text) {
		return true
	}
	return toolNarrationStartBy.MatchString(text)
}

// toolNarrationQuestion matches a QUESTION the model asks the client.
//
// A question is a finished turn: the model is asking for the instruction it
// needs, and the client is the one who answers it. A rule that read it as
// a preamble would reprompt the question and ask it again.
var toolNarrationQuestion = regexp.MustCompile(
	`(?i)\?\s*$`)

// toolNarrationDirectAnswer matches the shapes of a DIRECT answer.
//
// A question with a short answer is the shape where the reply has no room
// for a narration: "42", "Yes.", "cmd/axonrouter/main.go", "The port is
// 3177." These are not reports and they are not preambles, and a rule that
// reprompted them would spend a turn of the daily allowance to get the
// same answer again.
//
// The WHOLE reply has to be the answer. That is what keeps it apart from a
// lead-in: "Sure! Let me know if you need more" starts with a word from the
// list, and a rule that matched the word would call a dead reply an answer.
//
// One more shape is an answer, and it is a thing a model returns INSTEAD of
// prose: a LINK. "See https://example.com/docs for the details" delivered a
// pointer, and a rule that read it as a preamble would reprompt it and throw
// the link away.
//
// A CODE BLOCK is handled by the finding marker instead, because a fence
// around PROSE is not code: "```\nI'll read the entry point.\n```" is a
// promise with a fence around it, and the marker has to tell the two apart
// rather than treat every fence as a delivery.
var toolNarrationDirectAnswer = regexp.MustCompile(
	`(?i)^(?:` +
		`yes|no|maybe|true|false|null|nil|none|perhaps` +
		`|[\d\s.,%/+-]+` +
		"|`[^`]*`" +
		`|[\w.-]+(?:/[\w.-]+)+` +
		// A link on its own: the pointer IS the answer.
		`|https?://\S+` +
		`)(?:[.!])?$`)

// toolNarrationStructurallyFinal reports whether the reply is structurally
// a FINISHED answer.
//
// This is the question the structural rule asks, and every signal in it is a
// measurement or a closed marker — never "which verb did the model pick":
//
//   - a DELIVERY: some sentence of the reply states a finding;
//   - a REPORT PROMISE: the reply announces it is going to TALK about what
//     it found, and talking IS the work the client asked for;
//   - a COMPLETION MARKER: the model says it is done;
//   - a REPORT STRUCTURE: the reply is long, multi-paragraph, and carries
//     findings;
//   - a DIRECT ANSWER: the whole reply is a short answer to a short
//     question.
//
// The trailing promise is read FIRST, because a reply that delivers and then
// announces its next step has not answered — that is the shape #118 found,
// and a delivered opener must not shield the promise behind it.
func toolNarrationStructurallyFinal(prose string) bool {
	trimmed := strings.TrimSpace(prose)
	if trimmed == "" {
		return false
	}
	// The reply's operative ENDING decides before its content does: a
	// reply that ends on a promise to act is a promise, whatever it
	// opened with.
	if toolNarrationTrailingPromise(trimmed) {
		return false
	}
	if toolNarrationDeliveredAnywhere(trimmed) {
		return true
	}
	// A LINK is a delivery on its own, wherever it sits.
	//
	// "See https://example.com/docs for the details" delivered a pointer,
	// and the pointer is what the client asked for. A rule that read it as
	// a preamble would reprompt it and throw the link away.
	if toolNarrationLink.MatchString(trimmed) {
		return true
	}
	// A FINDING MARKER is a delivery on its own.
	//
	// The claim machinery reads SENTENCES, and a pointer is not a sentence:
	// "See https://example.com/docs for the details" delivers a link, and
	// "the entry point is cmd/AI Assistant/main.go" delivers a path, and
	// neither is a claim the sentence reader recognises.
	//
	// The marker is the pointer itself — a path, a file:line reference, a
	// link, a count with a unit, a list item, a code fence. A reply that
	// carries one has delivered something the client can use.
	if toolNarrationFindingMarker.MatchString(trimmed) {
		return true
	}
	if toolNarrationReportsInstead(trimmed) {
		return true
	}
	if toolNarrationCompletionMarker.MatchString(trimmed) {
		return true
	}
	// A refusal is an answer: the model told the client what it cannot do.
	//
	// A refusal does not pre-empt a promise, though: "I cannot check the
	// port without reading the config" refuses AND announces the step, and
	// the step is what the client is waiting for.
	if toolNarrationRefusal.MatchString(trimmed) && !toolNarrationExplicitPromise(trimmed) {
		return true
	}
	// A QUESTION back to the client is an answer too.
	//
	// "Which file should I open first?" is the model asking for the
	// instruction it needs, and that IS the reply the client asked for. A
	// rule that read it as a preamble would reprompt it — spending a turn
	// of the daily allowance to be asked the same question again.
	//
	// A question that announces a step is a promise: "Should I start by
	// reading the entry point?" names the step it is about to take.
	if toolNarrationQuestion.MatchString(trimmed) && !toolNarrationExplicitPromise(trimmed) {
		return true
	}
	if toolNarrationLooksLikeReport(trimmed) {
		return true
	}
	if toolNarrationDirectAnswer.MatchString(trimmed) {
		return true
	}
	return false
}

// toolNarrationStructurallyPreamble reports whether the reply is a
// PREAMBLE: it promises the work instead of doing it, and the reply alone
// does not say so.
//
// This is the half of the structural rule that the word-shaped detector
// cannot reach, and it is deliberately narrow.
//
// The word-shaped detector reads the WORDS of a reply, so it misses a reply
// that announces nothing at all — "Continuing with the worker engine." names
// no step and delivers no finding, and the detector has no marker to read.
// That reply is a preamble, but ONLY when the conversation says the task is
// mid-flight: the client just sent tool results and is waiting for the next
// step, so a short reply carrying no finding is the model announcing
// itself instead of acting.
//
// Without that state the reply is left alone. A short reply that delivers
// nothing on a request that was not mid-flight is ordinary chat, and
// reprompting ordinary chat would spend a turn of the account's daily
// allowance on a conversation that never needed a tool.
func toolNarrationStructurallyPreamble(prose string, state toolNarrationState) bool {
	if !state.midFlight {
		return false
	}
	trimmed := strings.TrimSpace(prose)
	if trimmed == "" {
		// Nothing at all where a call was expected.
		return true
	}
	// A reply that delivered anything is not a preamble, whatever else it
	// says.
	if toolNarrationDeliveredAnywhere(trimmed) {
		return false
	}
	// A reply that is structurally a finished answer is not a preamble.
	// The delivery test above already ran, so this covers the rest of the
	// final-answer signals: a report promise, a completion marker, a
	// report structure, a direct answer.
	if toolNarrationStructurallyFinal(trimmed) {
		return false
	}
	// The reply must OPEN like an ANNOUNCEMENT.
	//
	// This is the signal that separates "Continuing with the worker
	// engine." — the model announcing the next step without naming it —
	// from "Run the tests first." — the model giving the client an
	// instruction, which is a finished turn and not a preamble.
	//
	// Without it the rule reaches every short reply that matches none of
	// the final-answer markers, and that includes answers a client can
	// only read in its own language: "Le port est 3177." and "Der Port
	// ist 3177." would both be reprompted, spending a turn of the daily
	// allowance and risking the answer.
	//
	// The announcement is recognised by its OPENING, and the opening is
	// either a GERUND ("Continuing with…", "Reading the…", "Moving on
	// to…") or a FRAGMENT-INITIAL FUNCTION WORD ("Now the…", "Next, the…",
	// "On to the…"). Both sets are closed: a gerund is a shape, and
	// function words are a closed set in every language.
	stripped := toolNarrationStripLeadIn(toolNarrationStripPrefix(trimmed))
	if !toolNarrationAnnouncementStart.MatchString(trimmed) &&
		!toolNarrationAnnouncementStart.MatchString(stripped) {
		return false
	}
	return true
}

// toolNarrationAnnouncementStart matches the OPENING of a reply that
// announces the next step without naming it.
//
// The two shapes are a GERUND and a FRAGMENT-INITIAL FUNCTION WORD:
//
//   - "Continuing with the worker engine.", "Reading the entry point.",
//     "Moving on to the journal." — an action the model has NOT taken,
//     named as a fragment;
//   - "Now the collector routes.", "Next, the bridge.", "On to the
//     storage layer." — a fragment with no verb at all.
//
// The gerund has to CONTINUE, so a fragment that ends at the gerund
// ("Reading.") is not one of these: the continuation is what says the
// model is heading somewhere.
//
// The function words are closed, and that is the point: a model can invent
// a new way to ACT, but it cannot invent a new way to open a fragment.
var toolNarrationAnnouncementStart = regexp.MustCompile(
	`(?i)^(?:` +
		// A gerund that continues.
		`[a-z]{3,}ing\s+(?:with|on|to|in|into|through|across|over|under|around|at|from|` +
		`the|a|an|my|our|your|his|her|its|their|how|why|what|where)\b` +
		// A fragment-initial function word.
		`|\b(?:now|next|then|also|later|afterwards|on\s+to|into|onto|toward|towards)\b` +
		`)`)

// toolNarrationDeliveredAnywhere reports whether the reply states a finding.
//
// The word-shaped detector reads the HEAD of a reply and the trailing
// promise, because those are the two places a promise hides. A DELIVERY can
// hide anywhere, though: "The port is 3177. Let me know if you need more."
// states its finding in the first sentence and offers a courtesy in the
// second, and reading only the head of it would miss the finding.
//
// So the scan runs over the WHOLE reply first — the word detector's own
// verdict, which reads the head and the statement after it — and then over
// each SENTENCE, because a delivery can sit in a later sentence.
//
// The sentence-level scan reuses the detector's primitives rather than
// re-implementing them. A second implementation of "does this sentence
// deliver?" would drift from the first, and the drift would show up as a
// reply that one rule calls an answer and the other calls a promise.
func toolNarrationDeliveredAnywhere(text string) bool {
	for _, sentence := range toolNarrationSentences(text) {
		if toolNarrationSentenceDelivers(sentence) {
			return true
		}
	}
	return false
}

// toolNarrationConditionalOpener matches a clause that opens with a
// CONDITION.
//
// "Once I have the call graph, I'll know where to look" states what the
// model does not have yet. The first clause names the condition, and a
// condition is not a finding — so it cannot make the sentence a delivery on
// its own.
var toolNarrationConditionalOpener = regexp.MustCompile(
	`(?i)^(?:once|when|if|after|before|until|while|unless|whenever|` +
		`as soon as|provided that|given that|afterwards)\b`)

// toolNarrationSentenceDelivers reports whether ONE sentence delivers.
//
// It applies the detector's own rules to that sentence alone:
//
//   - a temporal clause that PROMISES is not a delivery — "Before reading
//     the configuration, the port has to be known" names the step to be
//     taken, and the modal says it has not happened yet;
//   - a statement after the sentence's own head delivers when it asserts;
//   - a promise that OPENS the sentence delivers only when the same
//     sentence asserts something after it — "I'll check the API and it
//     returns 200";
//   - a statement that OPENS the sentence delivers when one of its clauses
//     asserts on its own — "The port is 3177".
func toolNarrationSentenceDelivers(sentence string) bool {
	stripped := toolNarrationStripLeadIn(toolNarrationStripPrefix(sentence))
	if stripped == "" {
		return false
	}
	// A sentence that ANNOUNCES a step states no finding, whatever claim verb
	// its object carries.
	//
	// This runs before the segment scan because the GERUND governs the whole
	// sentence: "Starting with the entrypoints and the modules the brief
	// names" is one announcement, and the clause split cuts it in half at
	// the conjunction. The first half opens on the gerund and names the
	// step; the second half carries the claim verb "names" INSIDE the
	// announcement's own object. Read segment by segment, the second half
	// looks like a subject and a claim — a finding — and the announcement is
	// read as a delivery.
	//
	// The production sentence that died on 2026-12-13 is exactly that
	// shape, and it is the second sentence of the reply that shielded the
	// first one.
	if toolNarrationAnnouncesStep(stripped) {
		return false
	}
	if toolNarrationTemporalPromise(stripped) {
		return false
	}
	head, rest := toolNarrationSplitFirstSentence(stripped)
	// A statement after the head delivers when it asserts on its own.
	if rest != "" && !toolNarrationPromisesHere(rest) && toolNarrationClaim.MatchString(rest) {
		return true
	}
	// A promise that opens the sentence delivers only when the SAME
	// sentence asserts something after it.
	if toolNarrationPromiseFrame.FindStringIndex(head) != nil {
		return toolNarrationDelivers(head)
	}
	// A statement that opens the sentence delivers when it states a finding.
	//
	// The detector's own delivery machinery decides that, because it knows
	// the shapes the clause split alone gets wrong: "I searched the repo
	// for the handler and found it in chat/route.go" asserts in its SECOND
	// clause, and a naive split reads "found it in chat/route.go" as a
	// clause with no subject and calls it nothing.
	//
	// A CONDITION is the one thing that does not count. The first clause
	// of a conditional names a condition rather than a fact — "Once I have
	// the call graph, I'll know where to look" states what the model does
	// not have yet — so the conditional's own frame is not a delivery.
	if toolNarrationConditionalOpener.MatchString(head) {
		return toolNarrationConditionalDelivers(head)
	}
	return toolNarrationSegmentsDeliver(head)
}

// toolNarrationRefusal matches a REFUSAL.
//
// "I cannot access the network" is an answer, not a preamble: the model
// told the client what it cannot do, and that is the end of its turn. A
// rule that read it as a preamble would reprompt a reply that delivered
// nothing but did answer the question, and would spend a turn of the
// account's daily allowance to be told the same thing again.
//
// The refusal is closed on purpose — a model refuses in a small number of
// ways — and it is the last closed list this rule carries, because a
// refusal is a REPORT: it tells the client what the answer is.
var toolNarrationRefusal = regexp.MustCompile(
	`(?i)^(?:i\s+(?:can(?:not|'t)|could\s+not|cannot|won't|will\s+not)\b|` +
		`i(?:'m| am)\s+(?:not\s+able|unable)\b|` +
		`(?:there\s+is|there's)\s+no\s+(?:way|access|network|internet|connection|tool|file)\b|` +
		`unfortunately[, ]|sorry[, ]|` +
		`no\s+(?:network|internet|access|connection)\b)`)

// toolNarrationConditionalDelivers reports whether the REST of a
// conditional sentence states a finding.
//
// The condition itself is not a finding — it names what the model does not
// have yet — so the scan starts after it.
func toolNarrationConditionalDelivers(head string) bool {
	clauses := toolNarrationClauseSplit.Split(head, -1)
	for _, clause := range clauses[1:] {
		if toolNarrationClauseAsserts(clause) {
			return true
		}
	}
	return false
}

// toolNarrationSegmentSubject reads the subject a LATER segment inherits.
//
// A segment that opens with a finite verb has no subject of its own: "I
// searched the repo for the handler and found it in chat/route.go" — the
// second clause shares the subject of the first, and without the shared
// subject the claim "found" would look like a clause with no subject, which
// the machinery reads as "not a delivery".
//
// The subject is carried across the joint, and it is found STRUCTURALLY:
//
//   - the sentence opens with a FIRST-PERSON PRONOUN → the later clause
//     shares that pronoun. The pronoun set is closed and tiny, and it is
//     the only thing the obligation rule needs to tell apart: "I need the
//     entry point" promises, and "the integration suite needs PostgreSQL"
//     delivers;
//   - otherwise the clause's own subject is what the claim machinery
//     already knows how to read.
//
// There is deliberately no list of past participles here. An earlier
// version of this rule carried one — "searched", "looked", "opened" — and
// that was the verb list this whole change exists to remove: a model that
// says "I grepped the repo and located the handler" would have slipped
// past it. The pronoun rule needs no vocabulary at all.
func toolNarrationSegmentSubject(segment string) string {
	trimmed := strings.TrimSpace(segment)
	if trimmed == "" {
		return ""
	}
	// The sentence opens with a first-person pronoun, so the later clause
	// shares it.
	if loc := toolNarrationFirstPersonOpener.FindStringIndex(trimmed); loc != nil {
		return trimmed[:loc[1]]
	}
	// The claim machinery reads the part in front of the claim verb, so
	// the clause's own verb ends the subject.
	if loc := toolNarrationClaim.FindStringIndex(trimmed); loc != nil {
		return strings.TrimSpace(trimmed[:loc[0]])
	}
	// The segment opens with a finite verb: "rummaged the tree and
	// surfaced the entry point". The subject of the segment is whatever
	// came before that verb, and the first segment's subject reaches
	// across the joint.
	//
	// The verb is found by its SHAPE — a word ending in "-ed" — and not by
	// a list of participles. The list would be the verb list this change
	// exists to remove: a model that reaches for "grepped" or "trawled"
	// would slip past a list that carried "searched".
	if loc := toolNarrationFiniteVerb.FindStringIndex(trimmed); loc != nil {
		return strings.TrimSpace(trimmed[:loc[0]])
	}
	return trimmed
}

// toolNarrationFiniteVerb matches a FINITE VERB at the start of a segment.
//
// The shape is a word that ends in "-ed" — the English form of a past
// tense verb — and the match is on the SHAPE, not on a list of spellings.
// A model can reach for a fresh participle ("grepped", "trawled",
// "rummaged") and the shape still matches.
//
// The "-ed" test has one false friend: a past-participle ADJECTIVE
// ("the mapped files", "the collected rows"). The subject in front of it
// is a noun phrase, which is exactly what the caller wants, so the false
// friend costs nothing.
var toolNarrationFiniteVerb = regexp.MustCompile(`(?i)\b[a-z]{3,}ed\b`)

// toolNarrationFirstPersonOpener matches a sentence that opens with a
// first-person pronoun.
//
// The set is closed and tiny, and it is the only vocabulary the shared
// subject needs.
var toolNarrationFirstPersonOpener = regexp.MustCompile(`(?i)^(?:i|we|my|our)\b`)

// toolNarrationSegmentsDeliver reports whether a statement asserts.
//
// The statement is split at the joints where a second clause can begin —
// a conjunction, a comma, a semicolon, a colon, a dash — and each segment
// is read on its own.
//
// The first segment carries the SUBJECT, so the segment after a conjunction
// has no subject of its own: "I searched the repo for the handler and
// found it in chat/route.go" splits into a subject clause and a verb
// clause, and the verb clause is the delivery. So the subject of a later
// segment is taken from the segment before it — the sentence's subject
// reaches across the conjunction.
//
// A segment that asserts in the TENSE the claim list carries is a delivery.
// A segment whose verb the claim list does not carry — "I grepped the repo
// and located the handler" — is not read as one, and that is deliberate:
// the claim list is the closed set of ways a model SAYS that something is
// the case, and a verb outside it is more likely to be a narration's
// action than a delivery's finding. Such a reply is still not reprompted:
// it names a path, and the finding marker reads the path.
func toolNarrationSegmentsDeliver(statement string) bool {
	segments := toolNarrationClauseSplit.Split(statement, -1)
	subject := ""
	for _, segment := range segments {
		trimmed := strings.TrimSpace(segment)
		if trimmed == "" {
			continue
		}
		if toolNarrationClauseAssertsWithSubject(subject, trimmed) {
			return true
		}
		// A segment that ASSERTS with a finite verb the claim list does
		// not carry is still a delivery.
		//
		// "I rummaged the tree and surfaced the entry point" asserts in
		// its second clause, and "surfaced" is not on the claim list. The
		// verb is recognised by its SHAPE — a finite past-tense verb with
		// a subject in front of it — and not by a list of spellings, so a
		// model that reaches for a fresh participle does not slip past.
		//
		// The subject has to be there: "surfaced the entry point" alone
		// is a fragment, and a fragment with no subject asserts nothing.
		if subject != "" && toolNarrationFiniteVerb.MatchString(trimmed) &&
			!toolNarrationSubordinate.MatchString(trimmed) {
			return true
		}
		// The segment's own leading noun phrase becomes the subject for
		// the next one.
		subject = toolNarrationSegmentSubject(trimmed)
	}
	return false
}

// toolNarrationLooksLikeReport reports whether the reply is STRUCTURALLY a
// final report.
//
// The three signals are all measurements, not vocabulary:
//
//   - LENGTH: a report is longer than the floor, in characters and in words.
//   - PARAGRAPHS: a report is multi-paragraph; a preamble is one or two
//     sentences.
//   - FINDINGS: a report carries pointers — file:line references, paths,
//     lists, counts.
//
// The length floor is a floor, not a target: a reply that is long enough
// has already shown the client something, and the cost of a false positive
// (a discarded answer and a spent turn) is higher than the cost of a false
// negative (one dead session).
func toolNarrationLooksLikeReport(text string) bool {
	if len(text) < toolNarrationFinalMinLength {
		return false
	}
	if len(strings.Fields(text)) < toolNarrationFinalMinWords {
		return false
	}
	// A report is multi-paragraph. One blank-line-separated break is the
	// smallest shape that reads as one.
	if strings.Contains(text, "\n\n") {
		return true
	}
	// A single block that still carries findings is a report too: the
	// marker test above already ran, so this catches the case where the
	// findings are spread across a long paragraph.
	return toolNarrationFindingMarker.MatchString(text)
}

// toolNarrationState is the CONVERSATION STATE the reply answers.
//
// It is the one signal that does not come from the reply itself, and it is
// what makes the difference between "a preamble" and "a terse answer".
//
// The client knows things the reply does not: whether it just sent tool
// results, and so whether it is waiting for the next step. A rule that
// reads only the reply has to guess; a rule that reads the state does not.
type toolNarrationState struct {
	// midFlight is true when the client just sent tool results. The task
	// is mid-flight: the client ran a tool and is waiting for the model to
	// do the NEXT thing, so a short reply that delivers no finding is a
	// preamble.
	midFlight bool
}

// toolNarrationStateFromTurns reads the conversation state out of the turns
// the client sent.
//
// The state is read from the conversation, not from the reply, because it is
// a fact about the REQUEST:
//
//   - a TOOL RESULT in the history means the client has already run a tool
//     and is waiting for the next step: the task is mid-flight.
//
// The tool result is recognised by the convention this repository renders it
// with (internal/toolconv), so the marker is read from there rather than
// spelled out again.
//
// The turn type is named here rather than imported, because this rule is
// provider-agnostic: the lebrel lane and the deepseek-web lane both carry
// turns, and neither of their message types belongs in this file.
func toolNarrationStateFromTurns(turns []toolNarrationTurn) toolNarrationState {
	state := toolNarrationState{}
	for _, turn := range turns {
		if turn.role == toolNarrationToolRole || toolconv.IsResult(turn.content) {
			state.midFlight = true
		}
	}
	return state
}

// toolNarrationTurn is one turn of the conversation the reply answers.
//
// Only the two fields the state rule reads are carried: the role, and the
// text.
type toolNarrationTurn struct {
	role    string
	content string
}

// toolNarrationToolRole is the role a rendered tool result carries.
//
// The upstream has no tool role — a result travels as a user turn whose text
// is the rendered result — so the role alone does not identify one. The
// rendered text does, and the two are checked together.
const toolNarrationToolRole = "tool"
