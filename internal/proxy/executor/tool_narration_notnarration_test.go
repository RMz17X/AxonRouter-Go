package executor

import "testing"

// The shapes that are NOT narrations.
//
// The structural rule is broad — it fires on a whole KIND of reply — so the
// shapes of that kind are pinned here. Every one of them is a reply that
// DELIVERED, and a delivered answer is the answer the client asked for.
//
// Each of these was a real false positive while the rule was being built:
// the first version of the finding marker read a bare slash as a path
// ("collector routes/storage"), read a bullet as a list of findings, and
// read any code fence as code.

// A reply that carries a LINK is an answer.
//
// The pointer is what the client asked for. "See https://example.com/docs
// for the details" delivered a reference, and a rule that read it as a
// preamble would reprompt it and throw the link away.
func TestToolNarrationLeavesALinkAlone(t *testing.T) {
	links := []string{
		"https://example.com/docs",
		"See https://example.com/docs for the details.",
		"The upstream API is documented at https://example.com/api/v1/chat.",
	}
	state := toolNarrationState{midFlight: true}
	for _, link := range links {
		if toolNarrationOnlyWithState(link, state) {
			t.Errorf("toolNarrationOnlyWithState(%q, mid-flight) = true, want false — a link is an answer", link)
		}
	}
}

// A reply that is CODE is an answer.
//
// The code is what the client asked for. A fenced code block is a delivery.
func TestToolNarrationLeavesCodeAlone(t *testing.T) {
	code := "```go\nfunc main() {\n\tprintln(\"hi\")\n}\n```"
	state := toolNarrationState{midFlight: true}
	if toolNarrationOnlyWithState(code, state) {
		t.Error("a code block was reprompted — the client lost its code")
	}
}

// A fence around PROSE is not code.
//
// "```\nI'll read the entry point.\n```" is a promise with a fence around
// it. The fence is decoration, and a rule that read every fence as a
// delivery would turn the promise into an answer.
func TestToolNarrationCatchesAPromiseInsideAProseFence(t *testing.T) {
	promise := "```\nI'll read the entry point.\n```"
	if !toolNarrationOnly(promise) {
		t.Errorf("toolNarrationOnly(%q) = false, want true — a fence around prose is still a promise", promise)
	}
}

// A QUESTION back to the client is an answer.
//
// "Which file should I open first?" is the model asking for the
// instruction it needs. It is a finished turn, and reprompting it would
// spend a turn of the daily allowance to be asked the same question again.
func TestToolNarrationLeavesAQuestionAlone(t *testing.T) {
	questions := []string{
		"Which file should I open first?",
		"Do you want the report or the patch?",
		"Should I read the config or the manifest?",
	}
	state := toolNarrationState{midFlight: true}
	for _, question := range questions {
		if toolNarrationOnlyWithState(question, state) {
			t.Errorf("toolNarrationOnlyWithState(%q, mid-flight) = true, want false — a question is an answer", question)
		}
	}
}

// A bullet in front of PROSE is not a list of findings.
//
// "- I'll start by mapping the repository" is a promise with decoration in
// front of it, and reading the bullet as a finding would turn the
// production narration into a delivery. A bullet that carries a pointer IS
// a finding.
func TestToolNarrationCatchesAPromiseBehindABullet(t *testing.T) {
	promises := []string{
		"- I'll start by mapping the repository structure and the core paths before reading code.",
		"1. I'll start by mapping the repository structure and the core paths before reading code.",
		"* I'll start by mapping the repository structure and the core paths before reading code.",
	}
	for _, promise := range promises {
		if !toolNarrationOnly(promise) {
			t.Errorf("toolNarrationOnly(%q) = false, want true — a bullet in front of prose is still a promise", promise)
		}
	}
}

// A bullet that carries a pointer IS a finding.
func TestToolNarrationLeavesAListOfFindingsAlone(t *testing.T) {
	list := "- the entry point is cmd/" + "axon" + "router/main.go\n- the router is in internal/proxy"
	state := toolNarrationState{midFlight: true}
	if toolNarrationOnlyWithState(list, state) {
		t.Error("a list of findings was reprompted — the client lost its findings")
	}
}

// A bare slash is not a PATH.
//
// "collector routes/storage" is two nouns the model was naming, not a file.
// Reading it as a pointer turned the production narration into a delivery,
// so the path has to carry a file extension.
func TestToolNarrationCatchesTheProductionNarrationWithASlashInIt(t *testing.T) {
	// The production sentence of 2026-12-13 14:45, verbatim.
	const production = "I'll start by mapping the real structure and then reading the core paths " +
		"(collector routes/storage, worker engine/journal, bridge)."
	if !toolNarrationOnly(production) {
		t.Errorf("toolNarrationOnly(%q) = false, want true — the production narration must be reprompted", production)
	}
}

// A PASSIVE statement is a delivery.
//
// "The entry point is being located" states something about the world, and
// the client can read it. It is not an announcement of a step the model is
// about to take.
func TestToolNarrationLeavesAPassiveStatementAlone(t *testing.T) {
	passives := []string{
		"The entry point is being located.",
		"The collector routes are being read.",
		"The port has been configured.",
	}
	state := toolNarrationState{midFlight: true}
	for _, passive := range passives {
		if toolNarrationOnlyWithState(passive, state) {
			t.Errorf("toolNarrationOnlyWithState(%q, mid-flight) = true, want false — a passive statement is a delivery", passive)
		}
	}
}

// A past participle the rule has NEVER seen.
//
// An earlier version of the segment scan carried a list of participles —
// "searched", "looked", "opened" — and that was the verb list this whole
// change exists to remove. These participles were never on it, and the
// replies are still answers: the model named a path, and the path is the
// finding.
//
// The rule reads the KIND of reply, not the verb, so a model that reaches
// for a fresh participle does not slip past it.
func TestToolNarrationLeavesAnUnlistedParticipleAlone(t *testing.T) {
	replies := []string{
		"I grepped the repo and located the handler in chat/route.go.",
		"I rummaged the tree and surfaced the entry point.",
		"I trawled the executor and unearthed the retry ladder.",
	}
	state := toolNarrationState{midFlight: true}
	for _, reply := range replies {
		if toolNarrationOnlyWithState(reply, state) {
			t.Errorf("toolNarrationOnlyWithState(%q, mid-flight) = true, want false — an unlisted participle is still an answer", reply)
		}
	}
}
