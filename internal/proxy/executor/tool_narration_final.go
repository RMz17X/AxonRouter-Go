package executor

import (
	"regexp"
	"strings"
)

// The INVERTED rule.
//
// Nine production narration deaths in two days (#105, #111, #114, #116, #118,
// #120, #121, #123, #125) each closed one sentence shape and each exposed the
// next one, because every fix ENUMERATED the ways a model can announce a
// step — and that set is open. The enumeration is gone.
//
// The rule now reads:
//
//	a tool-declared turn whose reply carries no tool call is REPROMPTED
//	unless the reply is POSITIVELY a final answer.
//
// The question is no longer "does this reply announce a step?" — that
// question is answered by an open-ended vocabulary and cannot be closed. The
// question is now "does this reply PROVE that it delivered something?", and
// that question is answered by a CLOSED, structural set:
//
//  1. a DELIVERED FINDING — some sentence of the reply states a fact;
//  2. a POINTER — a path, a file:line reference, a link, a count with a
//     unit, a list item that carries one, or a code fence;
//  3. a REPORT — a long, multi-paragraph or ranked reply;
//  4. a DIRECT ANSWER — the whole reply is a short answer, or it carries a
//     concrete value (a number, an inline code span);
//  5. a REFUSAL — the model told the client what it cannot do;
//  6. a QUESTION — the model is asking the client for the instruction it
//     needs;
//  7. a COMPLETION MARKER — "Done.", "Summary:";
//  8. a REPORT PROMISE — the reply announces it is going to TALK about what
//     it found, and talking IS the work the client asked for;
//  9. a CLIENT-ADDRESSED REPLY — a greeting ("Hello.") or an instruction to
//     the client ("Run the tests first.").
//
// Everything else is a preamble by default, whatever its wording.
//
// The promise machinery is still here — it decides whether a reply announces
// an ACTION (never final) or a promise to TALK (final), and it tells a
// greeting from an announcement — but it no longer decides the verdict on
// its own. That is the inversion.
//
// The false-positive side stays the expensive one, and it is why the delivery
// signals come FIRST and in full: a reprompt of a delivered answer spends a
// turn of the account's daily allowance AND throws the answer away.
//
// The state still decides one thing: an ANNOUNCEMENT — a reply that opens on
// a gerund or on a fragment-initial function word ("Continuing with the
// worker engine.", "Next, the bridge.") — is the model's next step, and the
// client is waiting for it only when the conversation says the task is
// mid-flight. Without that state it is ordinary chat.

// toolNarrationFragmentVerb matches a FINITE VERB.
//
// A finite verb carries the tense: "is", "are", "was", "have", "can", "will".
// A bare infinitive ("run", "use", "start") and a participle ("reading",
// "mapping") are NOT finite, so the sentence that carries one is a FRAGMENT:
// a greeting, an instruction, a courtesy.
//
// The list is closed and tiny, and it is the auxiliary set rather than a verb
// inventory: the question it answers is "does this sentence STATE
// something?", and a statement needs a tense. A model can invent new ways to
// ACT; it cannot invent a new auxiliary.
var toolNarrationFragmentVerb = regexp.MustCompile(
	`(?i)\b(?:is|are|was|were|be|been|being|has|have|had|do|does|did|` +
		`can|could|will|would|shall|should|may|might|must)\b`)

// toolNarrationConcreteValue matches a CONCRETE VALUE.
//
// "a direct short answer that contains a concrete value" is one of the
// delivery signals the rule accepts, and the value is what makes it
// checkable without reading the sentence: a number, or an inline code span.
//
// The reply's LANGUAGE is not the test. A short answer in another language
// carries the same value — "Le port est 3177." states a port — and the
// production lane serves a model endpoint that plausibly receives prompts in
// more than one language. Reading the value instead of the verb is what keeps
// that answer out of the reprompt path.
//
// The code span is INLINE only: a fenced block is three backticks and a
// newline, and the fence around PROSE is not a delivery ("```\nI'll read the
// entry point.\n```" is a promise with a fence around it). An inline span
// carries no newline, so the fence cannot match it.
var toolNarrationConcreteValue = regexp.MustCompile(`(?i)\b\d+(?:[.,]\d+)?\b|` + "`[^`\n]+`")

// toolNarrationClientAddressOpeners matches the opening of a reply that
// GREETS the client.
//
// The set is closed and tiny, and it is closed for the same reason every
// other list in this rule is: a model can invent new ways to ACT, and the
// ways to merely SAY HELLO are the same handful every time.
//
// The LEAD-INS are part of it, and they have to be: "Okay." on its own is a
// greeting, and the reply it stands alone in is a finished turn the client
// can read.
var toolNarrationClientAddressOpeners = regexp.MustCompile(
	`(?i)^(?:hello|hi|hey|thanks|thank\s+you|welcome|bye|goodbye|cheers|` +
		`regards|sorry|excuse\s+me|good\s+(?:morning|afternoon|evening)|` +
		`okay|ok|sure|alright|all\s+right|of\s+course|absolutely|certainly|` +
		`got\s+it|understood|understood\s+then|perfect|fine|great|nice)\b`)

// toolNarrationImperativeHead matches the head of an INSTRUCTION.
//
// An instruction to the client is a VERB followed by its object or by its
// preposition: "Run the tests first.", "Use the bash tool.", "Start from
// the second file."
//
// The test is POSITIONAL rather than a verb list: the head is a word and the
// word after it is a determiner or a preposition. That is what tells an
// instruction from a LABEL — a noun phrase that names the task and
// instructs nobody ("Repository bug analysis", which is what the production
// turn of 2026-12-14 answered with).
//
// The head has to be a BARE INFINITIVE. A GERUND is a noun, so "Triangulating
// the collector routes" is a noun phrase and not an instruction, and a
// participle is an adjective: "Continuing with the worker engine" is the
// model's own next step.
//
// The FUNCTION WORDS are instructions too — "Next, the bridge." names the
// client's next step — and they are read with the same positional test: the
// word after the function word is the determiner or the preposition.
//
// The determiner and preposition sets are closed and small. The prepositions
// are the ones that introduce an object or a direction, which is what
// distinguishes "Start from the second file." from "Repository bug
// analysis".
// toolNarrationObjectWord matches the word that follows an instruction's
// head.
//
// It is a determiner or a preposition, and the set is closed and small. The
// prepositions are the ones that introduce an object or a direction, which
// is what distinguishes "Start from the second file." from "Repository bug
// analysis".
const toolNarrationObjectWord = `the|a|an|this|that|these|those|your|my|our|its|his|her|their|them|us|me|it|` +
	`from|with|into|onto|on|at|for|to|by|in|over|under|through|across|around|` +
	`against|between|among|after|before|during|without|within|about|up|down|` +
	`out|off|per|via|plus|than|as|now|first|next|then|lastly|finally|once|again`

// toolNarrationImperativeHead matches the head of an INSTRUCTION.
//
// An instruction to the client is a VERB followed by its object or by its
// preposition: "Run the tests first.", "Use the bash tool.", "Start from
// the second file."
//
// The test is POSITIONAL rather than a verb list: the head is a word and the
// word after it is a determiner or a preposition. That is what tells an
// instruction from a LABEL — a noun phrase that names the task and
// instructs nobody ("Repository bug analysis", which is what the production
// turn of 2026-12-14 answered with).
//
// The head has to be a BARE INFINITIVE. A GERUND is a noun, so "Triangulating
// the collector routes" is a noun phrase and not an instruction, and a
// participle is an adjective: "Continuing with the worker engine" is the
// model's own next step. The exclusion is a separate, positive test
// (toolNarrationNonFiniteHead) because RE2 has no negative lookahead.
//
// The FUNCTION WORDS are instructions too — "Next, the bridge." names the
// client's next step — and they are read with the same positional test: the
// word after the function word is the determiner or the preposition.
var toolNarrationImperativeHead = regexp.MustCompile(
	`(?i)^[a-z]{2,}\s+(?:` + toolNarrationObjectWord + `)\b`)

// toolNarrationFunctionWordHead matches a FUNCTION WORD followed by the
// determiner or the preposition.
//
// "Next, the bridge.", "Now the collector routes.", "On to the storage
// layer." — the function word is what says the sentence is an instruction
// rather than a noun phrase.
var toolNarrationFunctionWordHead = regexp.MustCompile(
	`(?i)^(?:now|next|then|first|finally|also|later|afterwards|on\s+to|into|onto|to)\b,?\s+(?:` +
		toolNarrationObjectWord + `)\b`)

// toolNarrationNonFiniteHead reports whether the reply's head is a GERUND or
// a PARTICIPLE.
//
// A gerund is a NOUN and a participle is an ADJECTIVE, so neither of them
// can be the head of an instruction:
//
//   - "Triangulating the collector routes" — a noun phrase, and the model's
//     own next step;
//   - "Continuing with the worker engine" — the same.
//
// An instruction's head is a BARE INFINITIVE ("Run the tests first."), and
// that is the only remaining shape.
//
// RE2 has no negative lookahead, so the exclusion is a separate positive
// test rather than a "not a gerund" inside the imperative pattern.
func toolNarrationNonFiniteHead(head string) bool {
	word := head
	if idx := strings.IndexAny(word, " \t"); idx > 0 {
		word = word[:idx]
	}
	return toolNarrationGerundWord.MatchString(word) ||
		regexp.MustCompile(`(?i)^[a-z]{3,}ed$`).MatchString(word)
}

// toolNarrationPositivelyFinal reports whether the reply is POSITIVELY a
// final answer.
//
// This is the gate the inverted rule asks. A reply that is not positively
// final is a preamble as far as the lane is concerned, and a preamble with no
// tool call ends the agent's turn with prose where a call was expected.
//
// The order matters, and it is the order the false-positive side forces:
//
//  1. the operative ENDING: a reply that ends on a promise to act has not
//     answered — that is the shape #118 found, and a delivered opener must
//     not shield the promise behind it;
//  2. a DELIVERED FINDING: some sentence states a fact;
//  3. a STATEMENT AFTER THE HEAD: the second sentence asserts, so the reply
//     answered in the same turn;
//  4. an ACTION: the model announced what it was about to do, so it has not
//     answered, whatever else it carries;
//  5. a GERUND CLAUSE: the sentence names the step and carries no finding;
//  6. everything else that is final: a pointer, a report, a concrete value,
//     a refusal, a question, a completion marker, a promise to TALK, a
//     reply addressed to the client.
//
// The action check sits ABOVE the other final signals because a promise is
// the thing the client is waiting for: "I'll read the config to confirm
// whether the port is 3177." carries a number, and it is still a promise —
// the number is the thing the promise is ABOUT. A promise that DELIVERS in
// the same turn ("I'll check the API. It returns 200.") is caught by the
// delivery check above it, so it stays an answer.
func toolNarrationPositivelyFinal(prose string, state toolNarrationState) bool {
	trimmed := strings.TrimSpace(prose)
	if trimmed == "" {
		// Nothing at all: the turn produced no answer, so it is worth one
		// more try.
		return false
	}
	// The operative ENDING decides before the content does.
	if toolNarrationTrailingPromise(trimmed) {
		return false
	}
	// A DELIVERED FINDING: some sentence states a fact.
	if toolNarrationDeliveredAnywhere(trimmed) {
		return true
	}
	// A STATEMENT AFTER THE HEAD: the reply says something after its first
	// sentence, and that something ASSERTS.
	//
	// "I don't call tools myself; the client runs them. What I produce is
	// the call itself." is answered in its SECOND sentence, and the
	// sentence-level scan does not see it: the second sentence opens on
	// "What", and "what" is a subordinate opener, so the claim machinery
	// reads the "What I produce" subject as a clause that asserts nothing.
	//
	// The shape is a general one — the reply's HEAD opens a thought and its
	// second sentence states a fact — so it is a delivery signal of its
	// own, and it is checked before the action test because a reply that
	// answers in the same turn has answered.
	//
	// Two things keep it from swallowing a promise: a PROMISE in the second
	// sentence is not a statement ("I'll check the logs. Then I'll report
	// what I find." is a plan), and an ANNOUNCEMENT in the second sentence
	// is not a statement either ("Starting with the entrypoints and the
	// modules the brief names" names the step the model is about to take).
	if toolNarrationStatesAfterHead(trimmed) {
		return true
	}
	// An ACTION: the model announced what it was about to do, so it has not
	// answered.
	if toolNarrationAnnouncesAction(trimmed) {
		return false
	}
	// A GERUND CLAUSE: the sentence names the step the model is about to
	// take and carries no finding with it.
	//
	// This is the shape the old enumeration reached through a LIST of
	// gerunds, and the list is what this inversion exists to end. The test
	// is structural — the sentence opens on a gerund and carries no main
	// verb — so "Triangulating the collector routes against the worker
	// engine." is a preamble whatever verb the model picked.
	if toolNarrationGerundClause(trimmed) {
		return false
	}
	// The rest of the final-answer signals.
	if toolNarrationStructurallyFinal(trimmed) {
		return true
	}
	// A long reply is a report whether or not it carries findings: the
	// client is reading a page, and a second turn of the allowance would
	// buy nothing.
	if len(trimmed) >= toolNarrationFinalMinLength &&
		len(strings.Fields(trimmed)) >= toolNarrationFinalMinWords {
		return true
	}
	// A CONCRETE VALUE: the reply carries a number or an inline code span.
	if toolNarrationConcreteValue.MatchString(trimmed) {
		return true
	}
	// A CLIENT-ADDRESSED reply: a greeting, an instruction, a courtesy.
	if toolNarrationAddressesClient(trimmed, state) {
		return true
	}
	return false
}

// toolNarrationStatesAfterHead reports whether the reply STATES something in
// its SECOND sentence.
//
// The reply's head opens a thought and the sentence after it delivers the
// fact:
//
//	"I don't call tools myself; the client runs them. What I produce is
//	 the call itself."
//
// The second sentence is a delivery, and the sentence-level scan
// (toolNarrationDeliveredAnywhere) misses it: the sentence opens on "What",
// and "what" is a subordinate opener, so the claim machinery reads the
// "What I produce" subject as a clause that asserts nothing.
//
// The test is the claim machinery's own: the sentence after the head carries
// a claim verb, and it is not a subordinate clause of the promise the head
// opened.
//
// Two shapes are NOT a statement:
//
//   - a PROMISE: "I'll check the logs. Then I'll report what I find." is a
//     plan, and the plan is not an answer;
//   - an ANNOUNCEMENT: "Starting with the entrypoints and the modules the
//     brief names" names the step the model is about to take, and the claim
//     verb inside its object ("names") is the thing the step is ABOUT.
func toolNarrationStatesAfterHead(trimmed string) bool {
	_, rest := toolNarrationSplitFirstSentence(toolNarrationStripPrefix(trimmed))
	if rest == "" {
		return false
	}
	if toolNarrationPromisesHere(rest) || toolNarrationAnnouncesStep(rest) {
		return false
	}
	// The rest of the reply is read as a whole: a later sentence may carry
	// the finding even when the one right after the head does not.
	return toolNarrationClaim.MatchString(rest)
}

// toolNarrationAnnouncesAction reports whether the reply announces an ACTION
// step of the model's own.
//
// It is the promise machinery, and it is deliberately narrower than the old
// verdict: it says "this reply is about to DO something", which is what
// separates a promise to act from a promise to talk. It is no longer the
// verdict by itself — the delivery signals decide that — and it is used for
// three things: to tell a promise to talk from a promise to do both, to tell
// a fragment addressed to the client from a fragment that announces the next
// step, and to decide that a promise is not final.
//
// The length guard is gone. A long reply is a report, and the report signal
// decides it before this runs.
func toolNarrationAnnouncesAction(prose string) bool {
	trimmed := strings.TrimSpace(prose)
	if trimmed == "" {
		return false
	}
	if toolNarrationTrailingPromise(trimmed) {
		return true
	}
	// The decoration goes first: a numbered list marker carries its own
	// ". ", and splitting on that would read "1" as the first sentence and
	// lose the promise that follows it.
	head, rest := toolNarrationSplitFirstSentence(toolNarrationStripPrefix(trimmed))
	// A statement after the promise means the model answered in this turn:
	// "I'll check the API. It returns 200." delivered the answer.
	//
	// Another PROMISE after it is not a statement: "I'll check the logs.
	// Then I'll report what I find" is a plan, and it announced the plan
	// instead of answering.
	//
	// An ANNOUNCEMENT after it is not a statement either. "Starting with the
	// entrypoints and the modules the brief names" names the step the model
	// is about to take, and the claim verb inside its object ("names") is the
	// thing the step is ABOUT, not a finding the model stated.
	if rest != "" && !toolNarrationPromisesHere(rest) && !toolNarrationAnnouncesStep(rest) &&
		toolNarrationClaim.MatchString(rest) {
		return false
	}
	stripped := toolNarrationStripLeadIn(head)
	// A lead-in that is its own sentence ("Okay. I'll check the logs.")
	// promises in the NEXT sentence; the head alone carries nothing.
	if stripped == "" && rest != "" {
		return toolNarrationAnnouncesAction(rest)
	}
	// A promise that opens with a TEMPORAL clause names its step before the
	// frame: "Before reading code, I need the entry point."
	if toolNarrationTemporalPromise(stripped) {
		return true
	}
	if match := toolNarrationPromiseFrame.FindStringIndex(stripped); match != nil {
		after := stripped[match[1]:]
		// A delivery can follow the promise IN THE SAME SENTENCE: "I'll
		// check the API and it returns 200." answered in this turn.
		if toolNarrationDelivers(after) {
			return false
		}
		if toolNarrationActionFollows(after) {
			return true
		}
	}
	// The action stated in the first person, without the promise frame.
	if toolNarrationGerundPromise(stripped) {
		return true
	}
	// The general rule: the reply announces a step that has not happened yet.
	//
	// Everything above is a SPECIAL CASE of this, and each of them is
	// narrower because a general rule is only safe when the exceptions are
	// explicit. What is left here is a reply that announces a future step
	// WITHOUT opening with a frame or a gerund — the shapes the verb lists
	// missed:
	//
	//   - "I'll start by understanding the codebase" — a start-by whose verb
	//     is not an action the list carries;
	//   - "Before harmonizing the journal format, I need the bridge
	//     contract" — a temporal clause whose frame is not "I need to".
	//
	// The guards are the delivery scan and the report scan: a reply that
	// states a finding has already answered, whatever else it opens with,
	// and a reply that announces it is going to TALK is not an action.
	return toolNarrationFutureStatement(stripped) &&
		!toolNarrationDelivered(stripped) &&
		!toolNarrationReportsInstead(stripped)
}

// toolNarrationGerundClause reports whether the reply is a GERUND CLAUSE.
//
// A gerund clause is a sentence that opens on a gerund and carries no main
// verb of its own: "Triangulating the collector routes against the worker
// engine." names the step the model is about to take and delivers nothing.
//
// The old rule reached these through a LIST of gerunds — checking, reading,
// mapping, orienting — and the list is the whack-a-mole this inversion
// exists to end: "Triangulating", "Adjudicating" and "Reconciling" are not
// on it, and a model that reaches for the next one slips past.
//
// The test is STRUCTURAL instead:
//
//   - the sentence OPENS on a gerund — a word ending in "-ing";
//   - the sentence carries NO MAIN VERB, so it states no finding;
//   - the sentence carries no FINITE VERB, so it asserts nothing;
//   - the sentence carries no colon or dash, because those carry the
//     finding itself ("Listing the files: 12 handler files." delivered).
//
// A gerund followed by a PREPOSITION is the ANNOUNCEMENT shape, and the
// conversation state owns that one: "Continuing with the worker engine." is
// ordinary chat when the task is not mid-flight, and the client's next step
// when it is. So a gerund clause is a gerund followed by something that is
// not one of those prepositions.
func toolNarrationGerundClause(text string) bool {
	stripped := toolNarrationStripLeadIn(toolNarrationStripPrefix(text))
	if stripped == "" {
		return false
	}
	// A colon or a dash carries the finding itself.
	if strings.Contains(stripped, ":") || strings.Contains(stripped, " - ") {
		return false
	}
	// The sentence has to OPEN on a gerund.
	head := stripped
	if idx := strings.IndexAny(head, " \t"); idx > 0 {
		head = head[:idx]
	}
	if !toolNarrationGerundWord.MatchString(head) {
		return false
	}
	// A gerund followed by a preposition is the ANNOUNCEMENT shape, and the
	// state rule owns it.
	if toolNarrationAnnouncementPreposition.MatchString(stripped) {
		return false
	}
	// A main verb means the sentence delivered: "Reading the logs shows
	// three errors in the router" reported.
	if toolNarrationMainVerb.MatchString(stripped) {
		return false
	}
	// A finite verb means the sentence asserted something.
	if toolNarrationFragmentVerb.MatchString(stripped) || toolNarrationFiniteVerb.MatchString(stripped) {
		return false
	}
	return true
}

// toolNarrationGerundWord matches a GERUND by its shape.
//
// A word that ends in "-ing" is a gerund. The test is the shape of the word
// rather than a list of spellings: a model can invent new gerunds, and they
// all end the same way.
//
// The minimum length keeps a short word out: "ing", "thing" and "string" are
// not gerunds, and a reply that opens on one of them is not a gerund clause.
var toolNarrationGerundWord = regexp.MustCompile(`(?i)^[a-z]{3,}ing$`)

// toolNarrationAnnouncementPreposition matches the PREPOSITION a gerund
// announcement carries.
//
// "Continuing with the worker engine.", "Moving on to the journal.", "Now
// the collector routes." — the gerund is followed by a preposition, and
// that is the shape the conversation state owns.
//
// The set is closed and small, and it is closed for the same reason every
// other list in this rule is: a model can invent new ways to ACT, and the
// ways to open a fragment are the same handful every time.
var toolNarrationAnnouncementPreposition = regexp.MustCompile(
	`(?i)^[a-z]{3,}ing\s+(?:with|on|to|in|into|through|across|over|under|around|at|from)\b`)

// toolNarrationPlan reports whether the reply is a PLAN.
//
// A plan is a list of steps with no delivery in it: "First the entry point,
// then the router, then the bridge." The reply names what the model is
// about to do and delivers nothing the client can use.
//
// The test is STRUCTURAL rather than a marker list. A plan is a chain of
// FRAGMENTS joined by commas or dashes, and every fragment has to be a
// fragment — it carries no finite verb of its own. That is what tells a
// plan from an answer:
//
//   - "First the entry point, then the router, then the bridge." — three
//     fragments, no finite verb anywhere: a plan.
//   - "No, the tool is not declared in that request." — the first fragment
//     has a finite verb ("is"), so it is a statement, not a plan.
//   - "Before reading the config, the port is already 3177." — the same: the
//     first fragment has a finite verb.
//
// The chain has to be at least three fragments, because two is ordinary
// prose: "Run the tests, then tell me." is an instruction, and "The port is
// 3177, as configured." is a delivery.
//
// The words that chain the steps are a closed set — the same function words
// the announcement rule already reads — and the rule reads them only to
// find the JOINTS. A model can invent new ways to ACT; it cannot invent a
// new way to chain three fragments with commas.
func toolNarrationPlan(prose string) bool {
	trimmed := strings.TrimSpace(prose)
	if trimmed == "" {
		return false
	}
	// The chain has to be inside ONE sentence: a report is a list of
	// sentences and it is a report, not a plan.
	sentences := toolNarrationSentences(trimmed)
	if len(sentences) != 1 {
		return false
	}
	fragments := strings.Split(sentences[0], ",")
	if len(fragments) < 3 {
		return false
	}
	for _, fragment := range fragments {
		trimmedFragment := toolNarrationStripLeadIn(toolNarrationStripPrefix(fragment))
		if trimmedFragment == "" {
			return false
		}
		// A fragment with a finite verb STATES something, and a statement
		// in the chain makes the chain an answer.
		if toolNarrationFragmentVerb.MatchString(trimmedFragment) {
			return false
		}
	}
	return true
}

// toolNarrationAddressesClient reports whether the reply is a finished turn
// addressed to the CLIENT rather than a step of the model's own.
//
// This is the last delivery signal, and it is the one that keeps ordinary
// chat out of the reprompt path:
//
//   - "Hello.", "Thanks!", "Okay." — a greeting or a courtesy;
//   - "Run the tests first.", "Use the bash tool." — an instruction to the
//     client;
//   - "Let me know if you need more." — an offer, after a delivery.
//
// The test is the SHAPE of the reply:
//
//   - a GREETING opens the reply with one of the closed set of greetings;
//   - an INSTRUCTION opens the reply with an imperative head — a verb
//     followed by its object or by its preposition;
//   - otherwise the reply has to be a FRAGMENT: it has no finite verb of
//     its own, so it is a greeting, an instruction or a courtesy rather than
//     a statement about the world.
//
// A BARE NOUN PHRASE is not addressed to the client. "Repository bug
// analysis" names the task and instructs nobody, and it is what the
// production turn of 2026-12-14 answered with — the reply carried no
// finding, no pointer and no value, and the client got a label where an
// answer was expected. A noun phrase has no verb at all, so it is a
// LABEL rather than a fragment, and the inverted rule reprompts it.
//
// Two things take a reply out of this class:
//
//   - the reply ANNOUNCES AN ACTION. "I'll start by orienting myself in the
//     repository." is a fragment too, and it is the model's next step rather
//     than a reply to the client;
//   - the reply opens like an ANNOUNCEMENT and the conversation is MID-FLIGHT.
//     "Continuing with the worker engine." is the next step, and the client
//     is waiting for it. Without that state it is ordinary chat.
//
// A DECLARATIVE that carries no delivery evidence is not addressed to the
// client either: "The collector routes are worth a look." says nothing the
// client can use, and it is about the model's own next step. The inverted
// rule reprompts it, and that is the shape the old enumeration never
// reached.
func toolNarrationAddressesClient(prose string, state toolNarrationState) bool {
	trimmed := strings.TrimSpace(prose)
	if trimmed == "" {
		return false
	}
	// A reply that announces an action is about the model's next step, not
	// about the client.
	if toolNarrationAnnouncesAction(trimmed) {
		return false
	}
	// A PLAN is the model's own list of steps, not a reply to the client.
	if toolNarrationPlan(trimmed) {
		return false
	}
	// A mid-flight ANNOUNCEMENT is the next step. The reply opens like one
	// — a gerund that continues ("Continuing with…") or a fragment-initial
	// function word ("Now the…", "Next, the…").
	if state.midFlight {
		stripped := toolNarrationStripLeadIn(toolNarrationStripPrefix(trimmed))
		if toolNarrationAnnouncementStart.MatchString(trimmed) ||
			toolNarrationAnnouncementStart.MatchString(stripped) {
			return false
		}
	}
	// The reply's HEAD, with the markdown decoration gone.
	prefix := toolNarrationStripPrefix(trimmed)
	// A GREETING is a finished turn on its own.
	//
	// The lead-in is part of the greeting, so the match runs against the
	// PREFIX and not against the stripped head: "Okay." on its own strips to
	// nothing, and the greeting is exactly what it says.
	if toolNarrationClientAddressOpeners.MatchString(prefix) {
		return true
	}
	// An INSTRUCTION is a finished turn on its own.
	//
	// The FUNCTION WORDS are read against the PREFIX, because the lead-in
	// strip would eat them: "Now the collector routes." strips to "the
	// collector routes.", and the function word is what says the sentence is
	// an instruction rather than a noun phrase.
	//
	// A GERUND or a PARTICIPLE head is not an instruction: it is a noun
	// phrase, and it is the model's own next step.
	if !toolNarrationNonFiniteHead(prefix) && toolNarrationImperativeHead.MatchString(prefix) {
		return true
	}
	if toolNarrationFunctionWordHead.MatchString(prefix) {
		return true
	}
	// The lead-in goes first for the rest: "Sure! Run the tests first." is
	// an instruction.
	head := toolNarrationStripLeadIn(prefix)
	if !toolNarrationNonFiniteHead(head) && toolNarrationImperativeHead.MatchString(head) {
		return true
	}
	if toolNarrationFunctionWordHead.MatchString(head) {
		return true
	}
	// A FRAGMENT with no verb at all is a LABEL, and a label is not a reply
	// to the client: it names the task and delivers nothing.
	if !toolNarrationHasVerb(trimmed) {
		return false
	}
	return true
}

// toolNarrationVerbShape matches a VERB by its SHAPE.
//
// A word that ends in "-ing" or "-ed" is a verb form. The test is the shape
// of the word rather than a list of spellings: a model can invent new verbs,
// and they all end the same way.
//
// The "-s" ending is deliberately NOT in the set. A NOUN takes it as often
// as a verb does — "analysis", "routes", "settings" — and a label is a noun
// phrase: "Repository bug analysis" names the task and delivers nothing, so
// it must not read as a verb.
//
// The bare infinitive ("run", "use", "start") is not caught here either, and
// it does not have to be: an infinitive is followed by its object, so the
// IMPERATIVE HEAD test finds it.
var toolNarrationVerbShape = regexp.MustCompile(`(?i)\b[a-z]{3,}(?:ing|ed)\b`)

// toolNarrationHasVerb reports whether the reply carries a VERB at all.
//
// The fragment test says a sentence has no FINITE verb, and that leaves two
// shapes apart:
//
//   - "Run the tests first." — an infinitive, so there is a verb and the
//     sentence is an instruction;
//   - "Repository bug analysis" — no verb at all, so the sentence is a noun
//     phrase: a LABEL.
func toolNarrationHasVerb(prose string) bool {
	for _, sentence := range toolNarrationSentences(prose) {
		stripped := toolNarrationStripLeadIn(toolNarrationStripPrefix(sentence))
		if stripped == "" {
			continue
		}
		if toolNarrationVerbShape.MatchString(stripped) {
			return true
		}
	}
	return false
}
