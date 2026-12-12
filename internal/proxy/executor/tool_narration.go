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
// The detector is deliberately narrow, because a retry pushes the model
// towards a call:
//
//   - the answer must name no declared tool at all (a call is never
//     retried);
//   - the answer must PROMISE an action rather than report one. The tense
//     is what separates the two: "I'll check the logs" is a promise,
//     "I checked the logs and found three errors" is a report, and the
//     second one is a finished answer that must reach the client as it is;
//   - the promise must be an action a tool performs. "Let me explain how
//     the router picks an account" promises to TALK, not to act, and a
//     retry there would push the model into a call the request never
//     needed.
//
// A plain answer of a few words — "42", "yes" — names no action and is never
// retried: those turns are ordinary chat, and a retry there would spend a
// second turn of the account's daily allowance for nothing.

// toolNarrationShortLimit is the "sane threshold" for prose length.
//
// Below it, a promise anywhere in the answer counts: a short answer that
// promises an action is announcing that action, not delivering it. Above it,
// only a promise in the OPENING clause counts — a long answer that mentions
// an action halfway through has already delivered something, and the client
// is better served by that answer than by a second turn of the allowance.
const toolNarrationShortLimit = 320

// toolNarrationPromiseStart matches a promise at the START of a clause.
//
// The frames are the ones that promise rather than report: "I'll", "I will",
// "I'm going to", "I need to", "I should", "Let me", "Let's", "Allow me
// to". The apostrophe is matched in both spellings: a model that writes
// "I’ll" with a typographic quote is still promising.
var toolNarrationPromiseStart = regexp.MustCompile(
	`(?i)^(?:i(?:['’]ll| will|['’]m going to| am going to| need to| should| have to| plan to|['’]d like to)|` +
		`let(?:['’]s| me)|allow me to|going to)\b`)

// toolNarrationAction matches an action a tool performs.
//
// The verbs are the ones that reach the environment — read, search, run,
// list — and the ones that would NOT make a promise count are deliberately
// absent: "explain", "summarize" and "answer" are what a finished reply
// does, and a promise to explain is not a promise to call a tool.
//
// The suffix alternatives are spelled out because English drops the silent
// e before -ing ("explor" + "ing"), and a pattern that does not spell that
// out misses exactly the gerund forms the narration uses most: "I'll start
// by mapping the repository".
var toolNarrationAction = regexp.MustCompile(
	`(?i)\b(?:` +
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
		`retriev(?:e|ing|ed)|pars(?:e|ing|ed)|grab(?:bing)?|start(?:ing)?|begin(?:ning)?` +
		`)\b`)

// toolNarrationGerund matches an answer that opens on the action itself.
//
// "Mapping the repository now" promises without naming a promise frame at
// all, and it is the shape the observed production failure takes when the
// model drops the first person.
//
// The trailing "now" is what separates a promise from a report: "Mapping the
// repository now" is an action about to happen, "Reading the logs shows three
// errors" is a gerund SUBJECT carrying a delivered finding.
var toolNarrationGerund = regexp.MustCompile(
	`(?i)^(?:ok(?:ay)?,?\s+|now,?\s+|so,?\s+|alright,?\s+|` +
		`(?:first|then|next|finally),?\s+)*` +
		`(?:checking|looking|reading|fetching|running|searching|exploring|examining|` +
		`inspecting|grepping|listing|opening|navigating|creating|editing|writing|` +
		`applying|pulling|cloning|finding|scanning|browsing|viewing|downloading|` +
		`installing|building|testing|using|calling|invoking|querying|` +
		`digging|walking|reviewing|auditing|mapping|orienting|surveying|probing|` +
		`locating|tracing|gathering|collecting|loading|saving|sending|posting|` +
		`investigating|starting|beginning)\b[^.!?]*\bnow\b`)

// toolNarrationLeadIns are the openings that are not part of the promise.
//
// "Okay, I'll check" and "First I'll read" both promise; the lead-in in
// front of the promise is not what makes them one.
var toolNarrationLeadIns = []string{
	"absolutely", "certainly", "understood", "got it", "all right", "alright",
	"of course", "right", "okay", "sure", "fine", "well", "now", "first",
	"then", "next", "finally", "so", "ok",
}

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
	// The promise opens the answer: that is what a preamble is. "I'll check
	// the logs" is one, and "The build passes. I will run the suite next" is
	// not — the promise there follows a delivered statement, so the answer
	// has already begun.
	head := toolNarrationHead(trimmed)
	if toolNarrationPromiseStart.MatchString(head) && toolNarrationAction.MatchString(head) {
		return true
	}
	// The action stated in the first person, without the promise frame.
	return toolNarrationGerund.MatchString(trimmed)
}

// toolNarrationHead returns the opening clause of an answer.
//
// The first sentence, with the lead-in words stripped. Only a period followed
// by a space ends a clause: an exclamation mark inside one ("Sure! Let me
// check…") is not the end of the thought, and splitting on it would hide the
// promise behind the lead-in.
func toolNarrationHead(text string) string {
	head := text
	if len(head) > toolNarrationShortLimit {
		head = head[:toolNarrationShortLimit]
	}
	if idx := strings.Index(head, ". "); idx >= 0 {
		head = head[:idx]
	}
	if idx := strings.IndexByte(head, '\n'); idx >= 0 {
		head = head[:idx]
	}
	return toolNarrationStripLeadIn(head)
}

// toolNarrationStripLeadIn removes the opening words that are not part of the
// promise.
func toolNarrationStripLeadIn(text string) string {
	trimmed := strings.TrimSpace(text)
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
