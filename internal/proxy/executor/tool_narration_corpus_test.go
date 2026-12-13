package executor

import "testing"

// The CORPUS.
//
// Five production incidents in one day (2026-12-13) each killed an agent
// session on the lebrel native lane, and each fix closed one sentence
// shape and exposed the next. The sentences are collected here, verbatim,
// so that a change to the rule cannot lose one of them again.
//
// The point of the corpus is not that the current detector catches these —
// it does — but that the RULE is structural. A rule that enumerates
// sentences is one sentence short of the next one, and the model holds the
// hammer. Every sentence below must reprompt because of its SHAPE, and the
// sentences in the companion corpus (the answers) must not reprompt for the
// same reason.
//
// The incidents, in order:
//
//	#105 — "I'll start by orienting myself..." (the first one)
//	#111 — "I'll return the list of files" / "Then I'll report what I find"
//	#114 — "I'll start by mapping the repository structure and the core
//	        paths before reading code" and the shapes around it
//	#116 — "I'll start by mapping the repo structure, then read the core
//	        paths" (the budget)
//	#118 — "Let me survey the highest-risk areas before reading in depth"
//	       behind a delivered opener
//	2026-12-13 14:45 — "I'll start by mapping the real structure and then
//	        reading the core paths (collector routes/storage, worker
//	        engine/journal, bridge)." — the one that produced this work
//	2026-12-13 20:00 — "I'll start by mapping the structure, then dig into
//	        the core paths."
//	2026-12-13 23:50 — "I'll map the structure, then read the core paths.
//	        Starting with the entrypoints and the modules the brief names."
//	        — the one that produced this work
//
// Every sentence below is a PRODUCTION SENTENCE, taken from the commit
// message of the fix that closed it.

// lebrelProductionNarrationCorpus is every production narration sentence.
var lebrelProductionNarrationCorpus = []struct {
	name  string
	prose string
}{
	{
		name:  "#105 the first production narration",
		prose: "I'll start by orienting myself in the repository.",
	},
	{
		name:  "#105 the production narration in full",
		prose: "I'll start by orienting myself in the repository to understand its structure.",
	},
	{
		name:  "#111 the promise whose verb the claim list did not carry",
		prose: "I'll return the list of files.",
	},
	{
		name:  "#111 the promise followed by an intention",
		prose: "I'll check the logs. Then I'll report what I find.",
	},
	{
		name:  "#114 the reported production failure",
		prose: "I'll start by mapping the repository structure and the core paths before reading code.",
	},
	{
		name:  "#114 the reported failure with the line break the client saw",
		prose: "I'll start by mapping the repository structure and the core paths\nbefore reading code.",
	},
	{
		name:  "#114 a start-by whose verb the action list did not carry",
		prose: "I'll start by understanding the codebase.",
	},
	{
		name:  "#114 a promise that opens with a temporal clause",
		prose: "Before reading code, I need the entry point.",
	},
	{
		name:  "#114 a promise that opens with a temporal frame",
		prose: "Time to read the config and see what it says.",
	},
	{
		name:  "#116 the production death on the first turn",
		prose: "I'll start by mapping the repo structure, then read the core paths.",
	},
	{
		name:  "#118 the trailing promise behind a delivered opener",
		prose: "The repo is large (~26k lines Go + ~10k lines Python in core paths).\nLet me survey the highest-risk areas before reading in depth.",
	},
	{
		name:  "#118 the trailing promise alone",
		prose: "Let me survey the highest-risk areas before reading in depth.",
	},
	{
		name:  "2026-12-13 14:45 the production death this work is about",
		prose: "I'll start by mapping the real structure and then reading the core paths (collector routes/storage, worker engine/journal, bridge).",
	},
	{
		name:  "2026-12-13 20:00 the production death this work is about",
		prose: "I'll start by mapping the structure, then dig into the core paths.",
	},
	{
		name: "2026-12-13 23:50 the production death this work is about",
		prose: "I'll map the structure, then read the core paths. " +
			"Starting with the entrypoints and the modules the brief names.",
	},
}

// Every production narration must reprompt.
//
// This is the corpus test the rule is judged on. A reply that names no
// deliverable and delivers no finding is a preamble, and the turn has to be
// reprompted or the agent session dies where it stands.
func TestToolNarrationCorpusCatchesEveryProductionNarration(t *testing.T) {
	for _, tt := range lebrelProductionNarrationCorpus {
		t.Run(tt.name, func(t *testing.T) {
			if !toolNarrationOnly(tt.prose) {
				t.Errorf("toolNarrationOnly(%q) = false, want true — a production narration must be reprompted", tt.prose)
			}
		})
	}
}

// The same corpus, WITH the conversation state.
//
// The production sentences are caught by the word-shaped rule, which is the
// point: they all name an upcoming step. The structural half catches the
// ones that do not — a reply that announces nothing at all — and it needs
// the state to do it.
//
// This test pins that the state does not CHANGE the verdict on a production
// narration: a mid-flight conversation makes a production narration more
// certain, never less.
func TestToolNarrationCorpusCatchesProductionNarrationMidFlight(t *testing.T) {
	state := toolNarrationState{midFlight: true}
	for _, tt := range lebrelProductionNarrationCorpus {
		t.Run(tt.name, func(t *testing.T) {
			if !toolNarrationOnlyWithState(tt.prose, state) {
				t.Errorf("toolNarrationOnlyWithState(%q, mid-flight) = false, want true", tt.prose)
			}
		})
	}
}

// The ANSWER corpus.
//
// The false-positive side is the expensive one: a reprompt of a delivered
// answer spends a turn of the account's daily allowance AND throws the
// answer away. These are the shapes a real model produces when it is
// ANSWERING, and every one of them must survive the rule.
//
// The four groups are the four constraints the task named: a long report
// with findings, a short direct answer to a direct question, the delivered
// shapes from #114, and courtesy closings.
var lebrelProductionAnswerCorpus = []struct {
	name  string
	prose string
}{
	{
		name: "a long report with findings",
		prose: "Findings:\n\n" +
			"1. internal/proxy/executor/tool_narration.go:398 reads the reply and decides whether it is a promise.\n" +
			"2. internal/proxy/executor/lebrel_narration.go:196 checks whether the reply carried a call.\n" +
			"3. The reprompt ladder is three deep, and every attempt escalates the wording.\n\n" +
			"```go\nif len(calls) > 0 {\n\treturn first, nil\n}\n```\n\n" +
			"The detector is in tool_narration.go and the retry is in lebrel_narration.go. " +
			"The rule itself is in tool_narration_structural.go, and it decides by shape rather than by vocabulary.",
	},
	{
		name: "a long report with findings and no code fence",
		prose: "Summary of the analysis:\n\n" +
			"- The collector routes live in internal/collector/routes.go and the storage layer in internal/collector/storage.go.\n" +
			"- The worker engine is internal/worker/engine.go and its journal is internal/worker/journal.go.\n" +
			"- The bridge that joins them is internal/bridge/bridge.go.\n\n" +
			"There are 12 handler files in the chat package and 3 in the executor package. " +
			"The retry ladder was raised from one attempt to three by the change that landed in 1.10.150.",
	},
	{
		name:  "a short direct answer to a direct question",
		prose: "42",
	},
	{
		name:  "a short direct answer that is a path",
		prose: "cmd/axonrouter/main.go",
	},
	{
		name:  "a short direct answer that is a fact",
		prose: "The port is 3177.",
	},
	{
		name:  "a short direct answer that is yes",
		prose: "Yes.",
	},
	{
		name:  "a short direct answer that is no",
		prose: "No, the tool is not declared in that request.",
	},
	{
		// The delivered shapes from #114.
		name:  "#114 a temporal clause that delivered",
		prose: "Before reading the config, the port is already 3177.",
	},
	{
		name:  "#114 a temporal clause that delivered a count",
		prose: "After listing the directory, there are 12 handler files.",
	},
	{
		name:  "#114 a stated requirement",
		prose: "The integration suite needs PostgreSQL, so it is skipped here.",
	},
	{
		name:  "#114 an answer that points at a file",
		prose: "Here is the entry point: cmd/axonrouter/main.go.",
	},
	{
		name:  "#114 an answer that names two files",
		prose: "The detector is in tool_narration.go and the retry in lebrel_narration.go.",
	},
	{
		name:  "#114 an answer that quotes an error",
		prose: "The error is `agent_request_failed`: the upstream refused the request shape.",
	},
	{
		name:  "#114 a promise to report what it found",
		prose: "I'll report what the log says.",
	},
	{
		name:  "#114 a promise to explain",
		prose: "I'll explain how to run the integration tests.",
	},
	{
		name:  "#114 a promise to summarize",
		prose: "I'll summarize what I found in the router.",
	},
	{
		name:  "#114 a promise to note",
		prose: "I'll note that the integration test needs PostgreSQL.",
	},
	{
		// The courtesy closings.
		name:  "a courtesy closing after a delivery",
		prose: "The port is 3177. Let me know if you need more.",
	},
	{
		name:  "a courtesy closing after a report",
		prose: "Here are the findings.\n\nLet me know if you need anything else.",
	},
	{
		name:  "a courtesy closing with a wish",
		prose: "The build passes and the suite is green. Hope this helps!",
	},
	{
		name:  "a delivered answer with a short delivery at the end",
		prose: "I searched the repo for the handler and found it in chat/route.go.",
	},
	{
		name:  "a delivered answer that mentions what it would do next",
		prose: "The test passes now. I would run the integration suite next, but it needs PostgreSQL.",
	},
}

// Every production answer must NOT be reprompted.
//
// This is the constraint that the false positive would break, and it is the
// one that costs the client its work.
func TestToolNarrationCorpusLeavesEveryProductionAnswerAlone(t *testing.T) {
	for _, tt := range lebrelProductionAnswerCorpus {
		t.Run(tt.name, func(t *testing.T) {
			if toolNarrationOnly(tt.prose) {
				t.Errorf("toolNarrationOnly(%q) = true, want false — a delivered answer must not be reprompted", tt.prose)
			}
		})
	}
}

// The same answers, mid-flight.
//
// The conversation state must not turn a delivered answer into a narration.
// The client sent tool results, and the model answered — that is the client
// getting its answer, and a reprompt would throw it away.
func TestToolNarrationCorpusLeavesEveryProductionAnswerAloneMidFlight(t *testing.T) {
	state := toolNarrationState{midFlight: true}
	for _, tt := range lebrelProductionAnswerCorpus {
		t.Run(tt.name, func(t *testing.T) {
			if toolNarrationOnlyWithState(tt.prose, state) {
				t.Errorf("toolNarrationOnlyWithState(%q, mid-flight) = true, want false — a delivered answer must not be reprompted", tt.prose)
			}
		})
	}
}
