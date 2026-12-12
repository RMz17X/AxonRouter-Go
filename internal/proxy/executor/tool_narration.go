package executor

import (
	"regexp"
	"strings"
)

// Telling a promise from an answer.
//
// An agentic client declares tools and waits for a call. A model that
// answers with prose — "I'll start by orienting myself in the repository" —
// ends the client's turn: the reply reads as the final answer, the agent
// stops, and the session is over after one sentence.
//
// The tool prompt already forbids narration alone (see deepSeekRenderTools),
// and that is not enough: a huge agentic system prompt dilutes the rule, and
// the model answers with one sentence of preamble regardless.
//
// So a lane that can afford a second turn does not trust the prompt alone.
// When the client declared tools and the answer carries no call at all, the
// answer is examined once more: if it reads as a promise to ACT rather than a
// delivery, the turn can be reprompted — ONCE — with the same conversation
// and a firm instruction to emit the call now.
//
// This file is the DETECTOR, and it is provider-agnostic on purpose: the
// question it answers ("is this prose a promise or a delivery?") is the same
// question on every lane whose tools travel as a prompt convention rather
// than as a protocol parameter. The retry itself is the caller's business,
// because only the caller knows what a second turn costs.
//
// A false positive is the expensive mistake here. It spends a second turn of
// the account's daily allowance, and — because a retry that produces a call
// REPLACES the answer — it can also throw away a delivered answer. So the
// detector is built to be precise:
//
//   - the promise must OPEN the answer, after any lead-in ("Okay, I'll
//     check…");
//   - the verb that follows the promise frame must BE the action. "I'll
//     check the logs" acts; "I'll mention that the build passes" talks, and
//     the second one is a finished answer that must reach the client as it
//     is;
//   - nothing after the promise may state a finding. A promise followed by
//     "It returns 200" delivered the answer in the same turn;
//   - a plain answer of a few words ("42", "yes") names no action and is
//     never retried: those turns are ordinary chat.

// toolNarrationShortLimit is the "sane threshold" for prose length.
//
// Past it the answer has DELIVERED something: a page of findings is the
// answer the client is waiting for, whatever it opens with, and a second turn
// of the allowance would buy nothing.
const toolNarrationShortLimit = 320

// toolNarrationPromiseFrame matches a first-person promise frame and captures
// the text that follows it.
//
// The frames are the ones that promise rather than report: "I'll", "I will",
// "I'm going to", "I need to", "I should", "I have to", "Let me", "Let's",
// "Allow me to". The apostrophe is matched in both spellings: a model that
// writes "I’ll" with a typographic quote is still promising.
//
// The frame is what the answer OPENS with. A promise in the middle of an
// answer follows a delivered statement, so the answer has already begun.
var toolNarrationPromiseFrame = regexp.MustCompile(
	`(?i)^(?:i(?:['’]ll| will|['’]m going to| am going to| need to| should| have to| plan to|['’]d like to|['’]m about to)|` +
		`we(?:['’]ll| will| need to| should| have to| are going to)|` +
		`let(?:['’]s| us| me)|allow me to|going to)\b[\s,:]*`)

// toolNarrationAction matches an action a tool performs, at the START of the
// text.
//
// The verbs are the ones that reach the environment — read, search, run,
// list — and the ones that would NOT make a promise count are deliberately
// absent: "explain", "summarize", "mention" and "report" are what a finished
// reply does, and a promise to explain is not a promise to call a tool.
//
// The suffix alternatives are spelled out because English drops the silent
// e before -ing ("explor" + "ing"), and a pattern that does not spell that
// out misses exactly the gerund forms the narration uses most: "I'll start
// by mapping the repository".
//
// Every entry carries its own suffix, and none of them may match bare: the
// bare "us" is a pronoun, not the verb "use", and a detector that reads "I'll
// tell us about it" as an action would retry a finished answer.
var toolNarrationAction = regexp.MustCompile(
	`(?i)^(?:` +
		`check(?:ing|ed|s)?|look(?:ing|ed|s)?|read(?:ing|s)?|fetch(?:ing|ed)?|` +
		`run(?:ning|s)?|search(?:ing|ed|s)?|explor(?:e|ing|ed)|examin(?:e|ing|ed)|` +
		`inspect(?:ing|ed)?|grep(?:ping)?|list(?:ing|ed)?|open(?:ing|ed)?|` +
		`navigat(?:e|ing|ed)|creat(?:e|ing|ed)|edit(?:ing|ed)?|writ(?:e|ing|ten)|` +
		`appl(?:y|ied|ying)|pull(?:ing|ed)?|clon(?:e|ing|ed)|find(?:ing|s)?|` +
		`scan(?:ning|ned)?|brows(?:e|ing|ed)|view(?:ing|ed)?|download(?:ing|ed)?|` +
		`install(?:ing|ed)?|build(?:ing)?|test(?:ing|ed)?|us(?:e|ing|ed)|` +
		`call(?:ing|ed)?|invok(?:e|ing|ed)|quer(?:y|ied|ying)|dig(?:ging)?|` +
		`walk(?:ing|ed)?|review(?:ing|ed)?|audit(?:ing|ed)?|map(?:ping|ped)?|` +
		`orient(?:ing|ed)?|survey(?:ing|ed)?|prob(?:e|ing|ed)|locat(?:e|ing|ed)|` +
		`trac(?:e|ing|ed)|gather(?:ing|ed)?|collect(?:ing|ed)?|load(?:ing|ed)?|` +
		`sav(?:e|ing|ed)|send(?:ing|s)?|post(?:ing|ed)?|investigat(?:e|ing|ed)|` +
		`retriev(?:e|ing|ed)|pars(?:e|ing|ed)|grab(?:bing)?|` +
		`execut(?:e|ing|ed)|count(?:ing|ed|s)?|compar(?:e|ing|ed)|` +
		`analy[sz](?:e|ing|ed)|print(?:ing|ed)?|deploy(?:ing|ed)?|` +
		`compil(?:e|ing|ed)|verif(?:y|ying|ied)|` +
		`mak(?:e|ing)|tak(?:e|ing)|includ(?:e|ing)|ne(?:ed|eding)|` +
		`provid(?:e|ing)|support(?:ing|ed)?|handl(?:e|ing)|` +
		`return(?:ing|ed|s)?|pass(?:ing|ed)?|giv(?:e|ing)|` +
		`work(?:ing|s)?|get(?:ting)?` +
		`)\b`)

// toolNarrationStartBy matches "start by" and "begin by".
//
// The action of "I'll start by orienting myself" is the verb AFTER the "by",
// not the "start" itself.
var toolNarrationStartBy = regexp.MustCompile(`(?i)^(?:start|begin)\s+by\s+(.*)$`)

// toolNarrationStartVerb matches a bare "start" or "begin".
//
// It is ambiguous on its own: "I'll start reading the file" acts, "I'll start
// by explaining" talks, and "I'll start the server" is a third thing again.
// So the verb after it decides.
var toolNarrationStartVerb = regexp.MustCompile(`(?i)^(?:start|begin)\b`)

// toolNarrationGerund matches an answer that opens on the action itself.
//
// "Mapping the repository now" promises without naming a promise frame at
// all, and it is the shape the observed production failure takes when the
// model drops the first person.
//
// The gerund must be the WHOLE clause: a gerund that is the SUBJECT of a
// sentence carries the finding, and the sentence delivered it. "Reading the
// logs shows three errors" reported; "Reading the logs, to understand the
// failure" promised.
//
// So the clause after the gerund may only be a purpose ("to understand…",
// "so I know…") or nothing at all. A main verb after it — "shows", "yields",
// "reveals" — means the answer was delivered, and the lane must not retry it.
var toolNarrationGerund = regexp.MustCompile(
	`(?i)^(?:ok(?:ay)?,?\s+|now,?\s+|so,?\s+|alright,?\s+|` +
		`(?:first|then|next|finally),?\s+)*` +
		`(?:checking|looking|reading|fetching|running|searching|exploring|examining|` +
		`inspecting|grepping|listing|opening|navigating|creating|editing|writing|` +
		`applying|pulling|cloning|finding|scanning|browsing|viewing|downloading|` +
		`installing|building|testing|using|calling|invoking|querying|` +
		`digging|walking|reviewing|auditing|mapping|orienting|surveying|probing|` +
		`locating|tracing|gathering|collecting|loading|saving|sending|posting|` +
		`investigating|starting|beginning|parsing|retrieving|executing|` +
		`counting|comparing|analyzing|printing|deploying|compiling|verifying)\b`)

// toolNarrationMainVerb matches the verb of a sentence whose subject is the
// gerund.
//
// "Reading the logs SHOWS three errors" delivered its finding: the gerund is
// the subject and the sentence has a main verb. A gerund that is the WHOLE
// clause has no main verb, and it is the promise.
var toolNarrationMainVerb = regexp.MustCompile(
	`(?i)\b(?:shows?|showed|yields?|yielded|reveals?|revealed|finds?|found|` +
		`turn(?:s|ed)?\s+up|com(?:e|es|ed)\s+up|means?|meant|proves?|proved|confirms?|` +
		`confirmed|contains?|contained|gives?|gave|tells?|told|returns?|` +
		`returned|reports?|reported|indicates?|indicated|says?|said|` +
		`suggests?|suggested|seems?|appeared|appears?|looks?|looked|` +
		`pass(?:es|ed)?|worked?|works?|land(?:s|ed)?|ended?|finished?|` +
		`came|came\s+up|survives?|survived|failed?|succeeded?|` +
		`is|are|was|were|has|have|includes?|included|requires?|required|` +
		`exposes?|exposed|needs?|needed)\b`)

// toolNarrationPurpose matches a purpose clause.
//
// "to understand the routing", "so I know where the handlers live": the
// gerund is the whole clause and the purpose says what it is FOR.
var toolNarrationPurpose = regexp.MustCompile(
	`(?i)\b(?:to\s+(?:understand|see|find|check|read|locate|determine|learn|` +
		`inspect|explore|map|orient|gather|collect|trace|survey|audit|review|` +
		`identify|locate|inspect|open|run|execute|fetch|query|list|search|` +
		`build|test|verify|confirm|understand|figure|see|know|understand)|` +
		`so\s+(?:I|we)\s+(?:can|could|will|would|know|see|find|understand)|` +
		`in\s+order\s+to|because\s+of\s+(?:the|my|our))\b`)

// toolNarrationClaim matches a statement that something IS the case.
//
// It is what a delivery looks like: a sentence that says what was found,
// what is true, or what a thing contains. Its presence after the promise
// means the model answered in the same turn, and the promise was only the
// preamble of that answer.
//
// The list is verbs that ASSERT a state. A verb of REPORTING is not one:
// "Then I'll report what I find" is another intention, not a delivery, and
// reading it as a delivery would leave a plan unretried — which is the
// failure this whole mechanism exists to fix.
var toolNarrationClaim = regexp.MustCompile(
	`(?i)\b(?:is|are|was|were|has|have|had|` +
		`contains?|contained|returns?|returned|show(?:s|ed)?|means?|meant|` +
		`works?|worked|needs?|needed|requires?|required|lists?|listed|` +
		`provides?|provided|supports?|supported|handles?|handled|` +
		`makes?|made|takes?|took|gives?|gave|yields?|yielded|` +
		`reveals?|revealed|passes?|passed|fails?|failed|costs?|depends?|` +
		`includes?|included|consists?|consisted|exists?|existed|` +
		`happens?|happened|exposes?|exposed|turn(?:s|ed)?\s+up|` +
		`found|confirm(?:s|ed)?|report(?:s|ed)?|succeed(?:s|ed)?|` +
		`discover(?:s|ed)?|detect(?:s|ed)?|count(?:ed|s)?|` +
		`verif(?:y|ied|ies)|match(?:es|ed)?|nam(?:e|es|ed)|` +
		`not(?:e|es|ed)|observ(?:e|es|ed)|spott(?:ed|s)?|` +
		`identif(?:y|ied|ies)|got|turned\s+up)\b`)

// toolNarrationLeadIns are the openings that are not part of the promise.
//
// "Okay, I'll check" and "First I'll read" both promise; the lead-in in
// front of the promise is not what makes them one.
var toolNarrationLeadIns = []string{
	"absolutely", "certainly", "understood", "got it", "all right", "alright",
	"of course", "right", "okay", "sure", "fine", "well", "now", "first",
	"then", "next", "finally", "so", "ok",
}

// toolNarrationStripPrefix removes the markdown and list decoration in front
// of an answer.
//
// A model that answers in markdown puts a bullet, a quote marker or bold
// markers in front of its first word often enough that a detector anchored
// at position 0 misses the promise underneath. Only the decoration goes: the
// words after it are left exactly as they were.
func toolNarrationStripPrefix(text string) string {
	trimmed := strings.TrimSpace(text)
	for {
		switch {
		case strings.HasPrefix(trimmed, "- "), strings.HasPrefix(trimmed, "* "),
			strings.HasPrefix(trimmed, "+ "):
			trimmed = strings.TrimSpace(trimmed[2:])
		case strings.HasPrefix(trimmed, "> "):
			trimmed = strings.TrimSpace(trimmed[2:])
		case strings.HasPrefix(trimmed, "```"):
			trimmed = strings.TrimSpace(strings.TrimPrefix(trimmed, "```"))
		case strings.HasPrefix(trimmed, "**"):
			trimmed = strings.TrimSpace(strings.TrimPrefix(trimmed, "**"))
		default:
			// A numbered list marker: "1. I'll read…".
			if idx := strings.Index(trimmed, ". "); idx > 0 && idx <= 3 && toolNarrationDigits(trimmed[:idx]) {
				trimmed = strings.TrimSpace(trimmed[idx+2:])
				continue
			}
			return trimmed
		}
	}
}

// toolNarrationDigits reports whether a string is only digits.
func toolNarrationDigits(text string) bool {
	if text == "" {
		return false
	}
	for _, r := range text {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// toolNarrationDelivers reports whether the text after a promise states a
// finding in the same sentence.
//
// The claim has to sit in a clause that ASSERTS. A claim inside a
// subordinate clause is the thing the promise is about, not a delivery:
// "I'll check if the port is open", "I'll read the file that contains the
// config" and "I'll search for where the handler is defined" all promise,
// however many claim verbs they carry. Scanning the whole sentence for a
// claim verb reads every one of those as delivered and leaves the promise
// unretried.
//
// So a delivery is one of two shapes:
//
//   - a clause after a conjunction or a separator that asserts on its own:
//     "I'll check the API and it returns 200", "I'll check the config, the
//     port is 3177";
//   - the tail of a purpose phrase, when the tail asserts rather than asks:
//     "I'll read the config to confirm the port is 3177" delivered, "I'll
//     search for the model list to confirm it" promised ("it" carries no
//     finding) and "I'll read the config to confirm whether the port is
//     3177" promised (the tail is a question, not a finding).
func toolNarrationDelivers(text string) bool {
	// A clause after a conjunction or separator. The first segment is the
	// promise itself and is never the delivery.
	segments := toolNarrationClauseSplit.Split(text, -1)
	for _, segment := range segments[1:] {
		if toolNarrationClauseAsserts(segment) {
			return true
		}
	}
	// The tail of a purpose phrase.
	if idx := toolNarrationPurpose.FindStringIndex(text); idx != nil {
		// The purpose phrase and its own verb are not a finding. The text
		// after them is: "the port is 3177" is, "it" is not. The verb is
		// still there after "in order to", so it is cut here too.
		rest := strings.TrimSpace(text[idx[1]:])
		if loc := toolNarrationPurposeVerb.FindStringIndex(rest); loc != nil {
			rest = rest[loc[1]:]
		}
		return toolNarrationClauseAsserts(rest)
	}
	return false
}

// toolNarrationClauseSplit splits a sentence at the joints where a second
// clause can begin: a conjunction, a comma, a semicolon, a colon, a dash.
var toolNarrationClauseSplit = regexp.MustCompile(
	`(?i)\b(?:and|but)\b|[,;:]|\s[-—–]\s`)

// toolNarrationSubordinate matches the words that open a subordinate clause.
//
// A claim after one of these is inside the clause the promise names — the
// question it will answer, the thing it will read — and asserts nothing yet.
var toolNarrationSubordinate = regexp.MustCompile(
	`(?i)\b(?:if|whether|what|where|when|why|how|which|who|whom|whose|that)\b`)

// toolNarrationClauseAsserts reports whether a clause states a finding: a
// claim verb with a subject in front of it, and no subordinate opener
// between the start of the clause and the claim.
func toolNarrationClauseAsserts(clause string) bool {
	clause = strings.TrimSpace(clause)
	loc := toolNarrationClaim.FindStringIndex(clause)
	if loc == nil {
		return false
	}
	subject := strings.TrimSpace(clause[:loc[0]])
	if subject == "" {
		return false
	}
	if toolNarrationSubordinate.MatchString(subject) {
		return false
	}
	// A clause that announces an INTENTION is not a delivery: "Then I'll
	// report what I find" is another promise, and the plan was announced
	// instead of answered.
	return !toolNarrationPromisesHere(clause)
}

// toolNarrationPromisesHere reports whether the clause announces an
// intention.
//
// A transition word can sit in front of the frame ("Then I'll report"), so
// it is looked past.
func toolNarrationPromisesHere(clause string) bool {
	rest := strings.TrimSpace(clause)
	for _, lead := range toolNarrationTransitionWords {
		if !strings.HasPrefix(strings.ToLower(rest), lead) {
			continue
		}
		// The lead-in must end at a word boundary: "then" is one, "thence"
		// is not.
		tail := rest[len(lead):]
		if tail != "" && tail[0] != ' ' && tail[0] != ',' {
			continue
		}
		rest = strings.TrimSpace(tail)
	}
	return toolNarrationPromiseFrame.MatchString(rest)
}

// toolNarrationTransitionWords are the words that can open a second clause.
var toolNarrationTransitionWords = []string{
	"then", "after that", "afterwards", "next", "finally", "secondly",
	"lastly", "also",
}

// toolNarrationPurposeVerb matches the verb of a purpose phrase.
//
// "to confirm it" — the "confirm" is the purpose's verb, not a finding.
var toolNarrationPurposeVerb = regexp.MustCompile(
	`(?i)^\b(?:understand|see|find|check|read|locate|determine|learn|inspect|` +
		`explore|map|orient|gather|collect|trace|survey|audit|review|identify|` +
		`open|run|execute|fetch|query|list|search|build|test|verify|confirm|` +
		`figure|know)\b`)

// toolNarrationOnly reports whether an answer with no tool call in it is a
// promise rather than an answer.
//
// The prose is the text the client would see: the call scaffolding already
// stripped.
func toolNarrationOnly(prose string) bool {
	trimmed := strings.TrimSpace(prose)
	if trimmed == "" {
		// Nothing at all where a call was expected: the turn produced no
		// answer, so it is worth one more try.
		return true
	}
	// A long answer has DELIVERED something. It may open with a promise and
	// then report a page of findings, and that page is the answer the client
	// is waiting for; a second turn of the allowance would buy nothing.
	if len(trimmed) > toolNarrationShortLimit {
		return false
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
	if rest != "" && !toolNarrationPromisesHere(rest) && toolNarrationClaim.MatchString(rest) {
		return false
	}

	stripped := toolNarrationStripLeadIn(head)
	// A lead-in that is its own sentence ("Okay. I'll check the logs.")
	// promises in the NEXT sentence; the head alone carries nothing.
	if stripped == "" && rest != "" {
		return toolNarrationOnly(rest)
	}
	if match := toolNarrationPromiseFrame.FindStringIndex(stripped); match != nil {
		after := stripped[match[1]:]
		// A delivery can follow the promise IN THE SAME SENTENCE: "I'll
		// check the API and it returns 200." answered in this turn, and so
		// did "I'll read the config to confirm the port is 3177."
		if toolNarrationDelivers(after) {
			return false
		}
		if toolNarrationActionFollows(after) {
			return true
		}
	}
	// The action stated in the first person, without the promise frame.
	return toolNarrationGerundPromise(stripped)
}

// toolNarrationGerundPromise reports whether an answer that opens on a
// gerund is a promise rather than a delivery.
//
// A gerund that is the SUBJECT of a sentence carries the finding: the
// sentence has a main verb, and it delivered. A gerund that is the WHOLE
// clause is the promise, and it usually carries a purpose ("to understand
// the routing") or the model's own intent ("myself", "by orienting").
func toolNarrationGerundPromise(text string) bool {
	if !toolNarrationGerund.MatchString(text) {
		return false
	}
	// A colon or dash after the gerund carries the finding itself:
	// "Listing the files: 12 handler files" delivered, it did not promise.
	if strings.Contains(text, ":") || strings.Contains(text, " - ") {
		return false
	}
	// A purpose clause makes it a promise — unless a main verb follows the
	// purpose, which means the sentence delivered after all: "Reading the
	// file to understand the routing SHOWS the answer is 42" reported.
	// Only the text after the purpose is scanned, because the purpose
	// carries its own verb ("to FIND the router") and a bare scan would
	// read that as the sentence's main verb.
	if loc := toolNarrationPurpose.FindStringIndex(text); loc != nil {
		return !toolNarrationMainVerb.MatchString(text[loc[1]:])
	}
	if strings.Contains(strings.ToLower(text), "myself") ||
		toolNarrationStartBy.MatchString(text) {
		return true
	}
	// A main verb after the gerund means the sentence delivered its
	// finding: "Reading the logs shows three errors" reported.
	return !toolNarrationMainVerb.MatchString(text)
}

// toolNarrationAdverb matches the filler that can sit between a promise
// frame and its verb.
var toolNarrationAdverb = regexp.MustCompile(
	`(?i)^(?:now|quickly|first|just|then|next|finally|briefly|go ahead and)\s+`)

// toolNarrationActionFollows reports whether the text right after a promise
// frame names the action.
//
// The verb has to be THERE, not somewhere later in the sentence. "I'll check
// the logs" acts; "I'll mention that the build passes" does not, and the
// second one is a finished answer.
func toolNarrationActionFollows(text string) bool {
	rest := strings.TrimSpace(text)
	// An adverb between the frame and the verb does not change the promise:
	// "I'll now check the logs" acts exactly like "I'll check the logs".
	for {
		loc := toolNarrationAdverb.FindStringIndex(rest)
		if loc == nil {
			break
		}
		rest = strings.TrimSpace(rest[loc[1]:])
	}
	if rest == "" {
		return false
	}
	// "start by X": the action is X.
	if match := toolNarrationStartBy.FindStringSubmatch(rest); match != nil {
		return toolNarrationAction.MatchString(strings.TrimSpace(match[1]))
	}
	// A bare "start" or "begin" needs the verb after it to decide: "I'll
	// start reading the file" acts, "I'll start by explaining" does not.
	if toolNarrationStartVerb.MatchString(rest) {
		idx := strings.IndexByte(rest, ' ')
		if idx < 0 {
			return false
		}
		return toolNarrationAction.MatchString(strings.TrimSpace(rest[idx+1:]))
	}
	return toolNarrationAction.MatchString(rest)
}

// toolNarrationSplitFirstSentence splits an answer into its first sentence
// and the rest.
//
// Only a period followed by a space ends a sentence: an exclamation mark
// inside one ("Sure! Let me check…") is not the end of the thought, and
// splitting on it would hide the promise behind the lead-in.
func toolNarrationSplitFirstSentence(text string) (head, rest string) {
	head = text
	if idx := strings.Index(head, ". "); idx >= 0 {
		return head[:idx], strings.TrimSpace(head[idx+2:])
	}
	if idx := strings.IndexByte(head, '\n'); idx >= 0 {
		return head[:idx], strings.TrimSpace(head[idx+1:])
	}
	return head, ""
}

// toolNarrationStripLeadIn removes the opening words that are not part of
// the promise.
//
// A markdown or list prefix is stripped too: "- I'll read the entry point"
// and "**I'll read the entry point.**" are the same promise with decoration
// in front of it, and the decoration is not what the detector should read.
func toolNarrationStripLeadIn(text string) string {
	trimmed := strings.TrimSpace(toolNarrationStripPrefix(text))
	for {
		lowered := strings.ToLower(trimmed)
		cut := 0
		for _, lead := range toolNarrationLeadIns {
			if !strings.HasPrefix(lowered, lead) {
				continue
			}
			// The lead-in must end at a word boundary: "so" is a lead-in,
			// "software" is not.
			rest := trimmed[len(lead):]
			if rest != "" && rest[0] != ' ' && rest[0] != ',' && rest[0] != '!' && rest[0] != '.' {
				continue
			}
			cut = len(lead)
			break
		}
		if cut == 0 {
			return trimmed
		}
		trimmed = strings.TrimSpace(strings.TrimLeft(trimmed[cut:], ",!."))
	}
}
