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
//   - nothing after the promise may state a finding. A promise followed by
//     "It returns 200" delivered the answer in the same turn;
//   - a plain answer of a few words ("42", "yes") names no action and is
//     never retried: those turns are ordinary chat.
//
// The rule the detector applies is GENERAL, and it replaced a list of action
// verbs. The list was the wrong shape: the ways a model can promise to act
// are open — read, search, understand, assess, identify, triage, correlate —
// so a list of them is always one verb short, and the verb it is short of
// is the one that ends the session.
//
// The rule is: "does this reply announce a step that has not happened yet?".
// That question is decided by MARKERS (a promise frame, "start by", a
// temporal clause, "I need to"), which are a closed set, and by the two
// guards that keep it from firing on a finished answer:
//
//   - the reply must not have DELIVERED a finding, whatever else it opens
//     with;
//   - the announced step must not be a REPORT ("I'll explain how the router
//     picks an account"), because talking IS the work the client asked for.
//
// So the one list that remains is the list of REPORTING verbs, which is
// closed: a model can invent new ways to act, but the ways to merely talk
// about what it found are the same handful every time.
//
// The production observation that shaped this (2026-12-13, production
// 1.10.148): an agent session on the lebrel native lane ran one tool call
// and then answered
//
//	"I'll start by mapping the repository structure and the core paths
//	 before reading code."
//
// The sentence itself was already caught; the shapes AROUND it were not —
// "I'll start by understanding the codebase", "Before reading code, I need
// the entry point" — and those are what ended the session.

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
//
// "Time to X" is a frame too: "Time to read the config and see what it says"
// announces the step exactly like "I'll read the config" does.
var toolNarrationPromiseFrame = regexp.MustCompile(
	`(?i)^(?:i(?:['’]ll| will|['’]m going to| am going to| need to| should| have to| plan to|['’]d like to|['’]m about to)|` +
		`we(?:['’]ll| will| need to| should| have to| are going to)|` +
		`let(?:['’]s| us| me)|allow me to|going to|time to)\b[\s,:]*`)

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
	return toolNarrationClauseAssertsWithSubject("", clause)
}

// toolNarrationAnnouncesStep reports whether a clause ANNOUNCES a step
// instead of stating a finding.
//
// The production observation that shaped this (2026-12-13, production
// 1.10.154): an analysis task on the lebrel native lane died on
//
//	"I'll map the structure, then read the core paths. Starting with the
//	 entrypoints and the modules the brief names."
//
// The FIRST sentence is a promise the detector already reads. The SECOND one
// is what shielded it: "Starting with the entrypoints and the modules the
// brief names" is an ANNOUNCEMENT — a gerund clause that names the step the
// model is about to take — but the claim verb "names" sits INSIDE its object
// ("the modules the brief names"), so the clause machinery read that segment
// as a finding. The reply counted as a delivery, the lane never reprompted,
// and the client got prose where a tool call was expected.
//
// So a clause that OPENS on a gerund is decided by the gerund, and the
// gerund decides by whether the clause carries a main verb of its own:
//
//   - "Starting with the entrypoints and the modules the brief names" — the
//     gerund is the WHOLE clause, so there is no main verb, so it promises.
//     The claim verb inside the object is the thing the step is ABOUT, not a
//     finding the model stated.
//   - "Reading the logs shows three errors in the router" — the gerund is
//     the SUBJECT, so the clause has a main verb of its own, so it delivered.
//
// The distinction is the same one the word-shaped rule already draws between
// a gerund subject and a gerund clause, applied at the CLAUSE level instead
// of the sentence level.
//
// The claim verb inside the object is deliberately NOT read as the clause's
// main verb. That is what makes the production sentence a promise rather
// than a delivery.
func toolNarrationAnnouncesStep(clause string) bool {
	stripped := toolNarrationStripLeadIn(toolNarrationStripPrefix(clause))
	if stripped == "" {
		return false
	}
	// The clause has to OPEN on a gerund. A clause that opens on a subject
	// ("the modules the brief names") states its finding, and the rule that
	// reads it is the one that already works.
	if !toolNarrationGerund.MatchString(stripped) {
		return false
	}
	// A main verb of its own means the clause delivered: "Reading the logs
	// shows three errors" reported.
	return !toolNarrationMainVerb.MatchString(stripped)
}

// toolNarrationClauseAssertsWithSubject reports whether a clause states a
// finding, with the subject of the clause supplied from outside.
//
// The subject is what decides, and it is not always in the clause: "I
// searched the repo for the handler and found it in chat/route.go" splits
// at the conjunction, and the segment that carries the finding — "found it
// in chat/route.go" — has no subject of its own. The subject of the
// sentence reaches across the joint.
//
// A subject carried in from outside is only used when the clause has none
// of its own. A clause that names its own subject is read on its own
// terms, because that subject may be what makes the clause a finding: "the
// integration suite needs PostgreSQL" states a fact, and "I need the entry
// point" announces an intention.
func toolNarrationClauseAssertsWithSubject(subject, clause string) bool {
	clause = strings.TrimSpace(clause)
	// A clause that ANNOUNCES a step states no finding, whatever claim verb
	// its object carries. "Starting with the entrypoints and the modules the
	// brief names" names the step the model is about to take, and the "names"
	// inside it is the thing the step is about.
	if toolNarrationAnnouncesStep(clause) {
		return false
	}
	loc := toolNarrationClaim.FindStringIndex(clause)
	if loc == nil {
		return false
	}
	own := strings.TrimSpace(clause[:loc[0]])
	if own == "" {
		own = strings.TrimSpace(subject)
	}
	if own == "" {
		return false
	}
	if toolNarrationSubordinate.MatchString(own) {
		return false
	}
	// A first-person obligation is an INTENTION, not a finding: "I need the
	// entry point" announces the step it is about to take. The third-person
	// form is a finding: "the integration suite needs PostgreSQL" states a
	// fact about the suite.
	if toolNarrationObligation(own, clause[loc[0]:loc[1]]) {
		return false
	}
	// A clause that announces an INTENTION is not a delivery: "Then I'll
	// report what I find" is another promise, and the plan was announced
	// instead of answered.
	return !toolNarrationPromisesHere(clause)
}

// toolNarrationObligationClaim matches the claim verbs that read as an
// obligation rather than as a finding.
var toolNarrationObligationClaim = regexp.MustCompile(`(?i)^(?:needs?|want(?:s|ed)?|required)\b`)

// toolNarrationFirstPersonSubject matches a subject that ends in a
// first-person pronoun.
//
// The subject is what decides: "I need" is what the model is about to do,
// "the suite needs" is what is true of the suite.
var toolNarrationFirstPersonSubject = regexp.MustCompile(`(?i)(?:^|\W)(?:i|we|my|our)$`)

// toolNarrationObligation reports whether a clause is the model naming what
// it needs rather than stating a finding.
//
// "I need the entry point" promises and "the integration suite needs
// PostgreSQL" delivers, and the two differ only in WHO needs it. The claim
// list carries "need" because the third-person form is a finding; the
// first-person form has to be read the other way, or every promise to
// gather something is mistaken for the answer.
func toolNarrationObligation(subject, claim string) bool {
	return toolNarrationObligationClaim.MatchString(claim) &&
		toolNarrationFirstPersonSubject.MatchString(strings.TrimSpace(subject))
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
//
// This is the WORD-shaped detector: it reads the sentences. It is kept
// because it is precise about the shapes it knows, and it is kept because
// the STRUCTURAL rule (tool_narration_structural.go) consults it as one
// signal among three.
//
// The state-aware entry point is toolNarrationOnlyWithState. A caller that
// knows what the client was waiting for uses that one; a caller that does
// not has this one, which is the word-shaped rule alone.
func toolNarrationOnly(prose string) bool {
	return toolNarrationOnlyWithState(prose, toolNarrationState{})
}

// toolNarrationOnlyWithState reports whether a reply with no tool call in it
// is a promise rather than an answer, taking the conversation state into
// account.
//
// The rule has two halves, and they are tried in this order:
//
//  1. The WORD-shaped detector (toolNarrationOnly's body) decides when it
//     can: the reply announces a step that has not happened yet, and the
//     sentence rules are precise about that. A reply it calls a promise is
//     a promise.
//
//  2. The STRUCTURAL detector decides the rest, and it decides by SHAPE
//     rather than by vocabulary: a short reply that delivers no finding is
//     a preamble when the client was mid-flight, and a final answer
//     otherwise.
//
// The order matters because the word detector is the stricter of the two and
// its verdict is never overridden: a reply that SAYS it is about to act is a
// narration even when it is long and carries a finding, because the client
// asked for the action and the model announced instead of doing it.
//
// The structural half is what closes the whack-a-mole. The word detector is
// right about every sentence it has been shown and it is still one sentence
// short of the next one, because the ways a model can announce a step are
// open. The structural half does not read the sentence: it reads the KIND
// of the reply.
func toolNarrationOnlyWithState(prose string, state toolNarrationState) bool {
	trimmed := strings.TrimSpace(prose)
	if trimmed == "" {
		// Nothing at all where a call was expected: the turn produced no
		// answer, so it is worth one more try.
		return true
	}
	// A LEAD-IN on its own is not a reply.
	//
	// "Okay. 42." is a lead-in followed by an answer, and the answer is
	// what the client gets. So the lead-in is stripped before anything
	// else, and the REST of the reply is what gets read.
	//
	// This has to happen BEFORE the structural check: the structural
	// markers are anchored at the start of the reply, and a lead-in in
	// front of them hides them — "Okay. I cannot access the network." is
	// a refusal, and without the strip the refusal marker never matches.
	//
	// The strip only applies when what follows is a whole reply of its
	// own. A reply that IS a lead-in — "Okay." on its own — is a dead
	// reply, and it stays one.
	if rest := toolNarrationStripLeadInReply(trimmed); rest != "" {
		return toolNarrationOnlyWithState(rest, state)
	}
	// A reply that is STRUCTURALLY a finished answer is never reprompted.
	//
	// This check comes first because it is the one that protects the
	// client: a delivered answer is the answer the client asked for, and
	// reprompting it spends a turn of the account's daily allowance AND
	// throws the answer away. Every other rule may only take a reply away
	// from this one, never the other way round.
	//
	// The structural check is not the whole rule. It asks "is this reply a
	// finished answer?", and a reply that is neither a finished answer nor
	// a preamble is ordinary chat — which is where the word-shaped rule
	// below still has the final word.
	if toolNarrationStructurallyFinal(trimmed) {
		return false
	}
	// The word-shaped rule: the reply announces a step that has not
	// happened yet.
	//
	// It is the precise rule about the sentences it knows, and it stays
	// whole with its own guards — those guards are where the false-positive
	// risk lives and they are well pinned.
	if toolNarrationWordsOnly(trimmed) {
		return true
	}
	// The structural preamble rule: the reply announces nothing at all, and
	// the conversation says the task is mid-flight.
	//
	// This is the half the word-shaped rule cannot reach, and it is the
	// half that does not go stale: it reads the KIND of the reply rather
	// than the words in it.
	return toolNarrationStructurallyPreamble(trimmed, state)
}

// toolNarrationStripLeadInReply removes a LEAD-IN sentence from a reply and
// returns what follows.
//
// The lead-in is its own sentence — "Okay.", "Sure!", "Alright," — and the
// rest of the reply is what the client actually gets.
//
// It returns an empty string when the reply IS a lead-in and nothing else,
// because a reply that is nothing but "Okay." delivered nothing and made no
// call, and that is a dead reply the lane has to ask about.
func toolNarrationStripLeadInReply(reply string) string {
	head, rest := toolNarrationSplitFirstSentence(toolNarrationStripPrefix(reply))
	if rest == "" {
		return ""
	}
	if toolNarrationStripLeadIn(head) != "" {
		// The first sentence carries more than a lead-in, so the whole
		// reply is what it is.
		return ""
	}
	return rest
}

// toolNarrationWordsOnly is the word-shaped detector: the reply announces a
// step that has not happened yet.
//
// This is the rule that came before the structural one, and it is unchanged
// by it. It is kept whole, and it keeps its own guards, because the guards
// are where the false-positive risk lives and they are well pinned.
func toolNarrationWordsOnly(trimmed string) bool {
	// A long answer has DELIVERED something. It may open with a promise and
	// then report a page of findings, and that page is the answer the client
	// is waiting for; a second turn of the allowance would buy nothing.
	if len(trimmed) > toolNarrationShortLimit {
		return false
	}

	// The reply's OPERATIVE ENDING.
	//
	// The rules below read the HEAD of the reply, and a reply that OPENS with
	// a delivered fact shields whatever comes after it. The production
	// observation that shaped this (2026-12-13, production 1.10.150) was
	// exactly that shape:
	//
	//	"The repo is large (~26k lines Go + ~10k lines Python in core
	//	 paths). Let me survey the highest-risk areas before reading in
	//	 depth."
	//
	// The first sentence delivered, the second one announced a step, and the
	// detector of #114 read the first one and classified the whole reply as
	// a delivery. The lane never reprompted, and the client got prose where
	// a tool call was expected — the dead session the reprompt exists to
	// prevent.
	//
	// So the ending is read too. A reply that ends with a promise to act is
	// a promise, whatever it opened with: the operative ending is the step
	// the model is about to take, and a delivered opener does not shield it.
	//
	// The reply that delivers and STOPS is not affected: it has no ending
	// clause to promise, and it is the answer the client asked for.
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
	// thing the step is ABOUT, not a finding the model stated. Reading it as
	// a delivery let the announcement shield the promise in front of it, and
	// that is the shape the production death of 2026-12-13 took.
	if rest != "" && !toolNarrationPromisesHere(rest) && !toolNarrationAnnouncesStep(rest) &&
		toolNarrationClaim.MatchString(rest) {
		return false
	}

	stripped := toolNarrationStripLeadIn(head)
	// A lead-in that is its own sentence ("Okay. I'll check the logs.")
	// promises in the NEXT sentence; the head alone carries nothing.
	if stripped == "" && rest != "" {
		return toolNarrationOnly(rest)
	}
	// A promise that opens with a TEMPORAL clause names its step before the
	// frame: "Before reading code, I need the entry point." The frame-anchored
	// scan below never sees it, and the claim list reads "I need the entry
	// point" as a delivered finding — because "need" is in the claim list.
	//
	// The clause promises when the gerund names the thing TO BE DONE and the
	// sentence carries no main verb of its own. A gerund that is the SUBJECT
	// delivered: "Before reading the config, the port is 3177".
	if toolNarrationTemporalPromise(stripped) {
		return true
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
	//   - "I need to understand the routing before answering" — a promise
	//     whose verb is not an action the list carries.
	//
	// The guard is the delivery scan: a reply that states a finding has
	// already answered, whatever else it opens with. A reply that only
	// announces has not.
	return toolNarrationFutureStatement(stripped) &&
		!toolNarrationDelivered(stripped) &&
		!toolNarrationReportsInstead(stripped)
}

// toolNarrationReportsInstead reports whether the reply announces that it
// is going to TALK rather than to act.
//
// "I'll explain how the router picks an account" is words the client asked
// for: the model is going to say something, and saying it IS the work. A
// reply of that shape is not a promise to reach into the environment, so
// retrying it would spend a turn of the account's daily allowance and throw
// the answer away.
//
// The report verbs are a closed set, so this can be decided by a list. The
// ACTIONS cannot be — that is the whole reason the general rule exists.
func toolNarrationReportsInstead(text string) bool {
	// The report has to be the STEP the reply announces, so it is looked for
	// right after the frame or the start-by that introduces it.
	rest := text
	if match := toolNarrationPromiseFrame.FindStringIndex(rest); match != nil {
		rest = rest[match[1]:]
	}
	for {
		loc := toolNarrationAdverb.FindStringIndex(rest)
		if loc == nil {
			break
		}
		rest = strings.TrimSpace(rest[loc[1]:])
	}
	if match := toolNarrationStartBy.FindStringSubmatch(rest); match != nil {
		rest = strings.TrimSpace(match[1])
	}
	return toolNarrationReporting.MatchString(strings.TrimSpace(rest))
}

// toolNarrationTemporalPromise reports whether a reply that opens with a
// temporal clause is a promise.
//
// "Before reading code, I need the entry point." announces a step that has
// not happened. "Before reading the config, the port is 3177" delivered a
// finding in the same shape, and the difference is whether the sentence has
// a main verb of its own: a gerund that is the SUBJECT delivered, a gerund
// that names the thing TO BE DONE promised.
func toolNarrationTemporalPromise(text string) bool {
	if !toolNarrationTemporalClause.MatchString(text) {
		return false
	}
	// A main verb in the temporal clause means the sentence delivered.
	if toolNarrationTemporalDelivered(text) {
		return false
	}
	// The promise has to announce a step, so a frame or an obligation
	// follows somewhere in the sentence. "Before reading the code, the
	// layout is not obvious" states a fact about the layout.
	if toolNarrationPromiseFrame.MatchString(text) {
		return true
	}
	return toolNarrationFutureMarker.MatchString(text)
}

// toolNarrationTemporalDelivered reports whether a temporal clause carried a
// DELIVERY rather than a promise.
//
// The modal is the subtlety: "has" is a delivery verb ("the port has
// changed") and a modal too ("the port has to be known"). A modal says what
// has NOT happened yet, so it is read as a promise and not as a delivery.
func toolNarrationTemporalDelivered(text string) bool {
	loc := toolNarrationTemporalDelivery.FindStringIndex(text)
	if loc == nil {
		return false
	}
	// A modal after the verb: "the port has to be known", "the layout needs
	// to be mapped". The step it names is still ahead.
	tail := strings.TrimSpace(text[loc[1]:])
	if strings.HasPrefix(tail, "to ") {
		return false
	}
	return true
}

// toolNarrationDelivered reports whether the reply states a finding.
//
// The general rule's guard. A reply that delivered has already answered, so
// it is never retried — whatever else it opens with, and whatever future
// markers it carries along the way.
func toolNarrationDelivered(text string) bool {
	head, rest := toolNarrationSplitFirstSentence(text)
	if rest != "" && !toolNarrationPromisesHere(rest) && toolNarrationClaim.MatchString(rest) {
		return true
	}
	return toolNarrationDelivers(head)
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

// toolNarrationReporting matches the verbs that TALK rather than ACT.
//
// This is the closed side of the rule the detector applies, and it is closed
// on purpose. The open side — "the step the model is about to take" — has no
// finite spelling: a model can promise to understand, to assess, to
// identify, to triage, to walk, to correlate. A list of those verbs is
// always one verb short, and the verb it is short of is the one that ends
// the session.
//
// The other side — "the step the model is about to REPORT" — is a small and
// stable set. A model can invent new ways to act; the ways to merely talk
// about what it found are the same handful every time: explain, describe,
// summarize, mention, note, report, show, tell, outline, walk through.
//
// So the detector names the REPORTING verbs and treats everything else that
// follows a promise frame as an action. The reading of a promise is then
// "it announced a step it has not taken yet", and the step is an action
// unless it is a report.
//
// A reporting verb is not a promise to call a tool: "I'll explain how to run
// the tests" is words the client asked for, and retrying it would spend a
// turn of the account's daily allowance and throw the answer away.
var toolNarrationReporting = regexp.MustCompile(
	`(?i)^(?:explain(?:ing|ed)?|describ(?:e|ing|ed)|summari[sz](?:e|ing|ed)|` +
		`menti(?:on|oning|oned)|not(?:e|ing|ed)|report(?:ing|ed)?|` +
		`show(?:ing|s)?|tell(?:ing|s)?|outline(?:ing|ed)?|walk(?:ing)? (?:you|us|them)? through|` +
		`recap(?:ping|ped)?|clarif(?:y|ying|ied)|elaborat(?:e|ing|ed)|` +
		`point(?:ing)? out|call(?:ing)? out|remark(?:ing|ed)?|stress(?:ing|ed)?|` +
		`highlight(?:ing|ed)?|underline(?:ing|ed)?|emphasiz(?:e|ing|ed)|` +
		`stat(?:e|ing)|say(?:ing)?|` +
		`list the findings|share what|state the findings|answer your question)` +
		`\b`)

// toolNarrationTemporalClause matches a promise that opens with a temporal
// clause.
//
// "Before reading code, I need the entry point." announces a step, and it
// announces it BEFORE the promise frame — so the frame-anchored scan never
// sees it. The clause names the action in a gerund ("reading code"), and the
// gerund is what makes it a promise: a gerund that is the SUBJECT of the
// sentence carries the finding ("Before reading the config, the port is
// 3177" delivered), while a gerund that names the thing TO BE DONE is the
// promise.
//
// The subordinate opener is what separates the two: the promise's clause
// opens with "before" and the gerund follows it.
var toolNarrationTemporalClause = regexp.MustCompile(
	`(?i)^(?:before|after|once|until|while|when)\s+(?:i\s+|we\s+|you\s+)?` +
		`(?:first\s+|already\s+|actually\s+|still\s+|now\s+|again\s+)?` +
		`([a-z]+(?:ing|ed))\b`)

// toolNarrationTemporalDelivery matches the main verb that turns a temporal
// gerund into a DELIVERY.
//
// "Before reading the config, the port is 3177" — the gerund is the subject
// and "is" is the sentence's main verb, so the sentence delivered. A
// promise's temporal clause has no main verb of its own: "Before reading
// the config, I need the entry point" promises.
//
// The delivery's main verb comes AFTER the gerund's own object, so the
// scan allows a few words between them: "Before reading the config, the
// port is already 3177" delivered, and so did "After listing the directory,
// there are 12 handler files".
//
// A MODAL main verb is not a delivery: "Before reading the configuration,
// the port HAS TO BE known" states a requirement, and the step it names is
// still ahead. A modal says what has not happened yet.
var toolNarrationTemporalDelivery = regexp.MustCompile(
	`(?i)^(?:before|after|once|until|while|when)\s+` +
		`(?:[a-z]+(?:ing|ed))\s+` +
		`(?:\w+[\s,]+){0,4}?` +
		`(?:is|are|was|were|has|have|had|shows?|showed|reveals?|revealed|` +
		`yields?|yielded|means?|meant|contains?|contained|returns?|returned|` +
		`lists?|listed|exists?|existed|there\s+(?:are|is|were|was)|` +
		`finds?|found|turns? up|came up|passed|fails?|failed|succeeded?)\b`)

// toolNarrationFutureMarker matches the words that mark a step as NOT DONE.
//
// This is the general rule the detector applies, and it replaces the question
// "is this verb an action?" — an open set that is always one verb short.
//
// The question this asks is closed: does the reply contain a word that says
// the step is still ahead? "I'll start by understanding the codebase" marks
// a future step even though "understanding" is not in the action list, and
// "Before reading the code, I need the entry point" marks one even though
// the frame is not at the front.
//
// The markers are the ones that are unmistakably about the future:
//
//   - the promise frames themselves ("I'll", "I'm going to", "Let me");
//   - "start by" / "begin by" — the model is naming its first step;
//   - "before" / "after" / "once" — a step is sequenced;
//   - "then" / "next" / "finally" — a plan is being walked through;
//   - "I need to" / "I have to" / "I should" — an obligation, not a fact.
//
// The word "need" is deliberately NOT a marker on its own: "the integration
// suite needs PostgreSQL" is a delivered finding, and a rule that read it as
// a promise would retry a finished answer.
var toolNarrationFutureMarker = regexp.MustCompile(
	`(?i)(?:\b(?:i(?:['’]ll| will|['’]m going to| am going to| need to| should| have to| plan to|['’]d like to|['’]m about to)|` +
		`we(?:['’]ll| will| need to| should| have to| are going to)|` +
		`let(?:['’]s| us| me)|allow me to|going to)\b|` +
		`\b(?:start|begin|next|finally|then|first)\s+by\b|` +
		`\b(?:before|after|once|until|while)\s+[a-z]+(?:ing|ed)\b|` +
		`\b(?:i|we)\s+(?:need|have)\s+to\b)`)

// toolNarrationFutureStatement reports whether the reply announces a step
// that has not happened yet.
//
// This is the general rule, and it is what the verb lists exist to serve.
// The verb list is not the rule: it is the EXCEPTION list, the small set of
// verbs that make a promise a finished answer instead of an action.
//
// The rule needs one more guard, and the guard is the reason the rule is
// safe: the reply must not have DELIVERED anything. A reply that states a
// finding has already answered, whatever else it opens with.
func toolNarrationFutureStatement(text string) bool {
	return toolNarrationFutureMarker.MatchString(text)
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
//
// The verb is not read from a list of actions: the list of actions is open
// and always one verb short. What is read is the list of REPORTS, which is
// closed — so the decision is "did the promise name a report?", and
// everything else is an action.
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
		return !toolNarrationReporting.MatchString(strings.TrimSpace(match[1]))
	}
	// A bare "start" or "begin" needs the verb after it to decide: "I'll
	// start reading the file" acts, "I'll start by explaining" does not.
	if toolNarrationStartVerb.MatchString(rest) {
		idx := strings.IndexByte(rest, ' ')
		if idx < 0 {
			return false
		}
		return !toolNarrationReporting.MatchString(strings.TrimSpace(rest[idx+1:]))
	}
	return !toolNarrationReporting.MatchString(rest)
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
