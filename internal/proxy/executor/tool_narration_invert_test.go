package executor

import "testing"

// The INVERSION, and what it changes.
//
// The rule that came before this one asked "does this reply announce a step
// that has not happened yet?", and it answered that question with an
// ENUMERATION: a promise frame, a start-by, a temporal clause, a gerund, an
// announcement, a delivery marker.
//
// The enumeration never converged. Nine production narration deaths in two
// days (#105, #111, #114, #116, #118, #120, #121, #123, #125) each closed
// one sentence shape and each exposed the next one, because the set of ways
// a model can announce a step is OPEN.
//
// The rule is inverted: a tool-declared turn whose reply carries no tool
// call is REPROMPTED unless the reply is POSITIVELY a final answer.
//
// The change is not "more shapes". It is a different QUESTION, and the
// question is answerable from a CLOSED set:
//
//	does this reply PROVE that it delivered something?
//
// Everything that is not proof is a preamble, whatever its wording.

// The production death of 2026-12-14, 02:01 WIB.
//
// The session was an AI Assistant headless analysis task on
// /workspaces/petanian running the lebrel native lane
// (deepseek-v4.1-flash-uncensored). It died after 270 log lines on:
//
//	"I'll start by mapping the real code surface before reading anything."
//
// The reply is in the production ledger as the third turn's response
// (req_7830ce7d3e85, request id 1797188546752-…-39-0743014c), and the
// request it answers carries a TOOL RESULT — the client had already run a
// tool and was waiting for the next step.
//
// The old rule read this sentence as a promise and reprompted it. So the
// DETECTOR did not miss it: the sentence carries a promise frame, and the
// frame was in the list.
//
// The death was therefore NOT a detector miss, and that is the classification
// the brief asked for. The production metric settles it:
//
//	router_tool_narrations_total{provider="lebrel",outcome="narrated"}  2
//	router_tool_narrations_total{provider="lebrel",outcome="recovered"} 1
//	router_tool_narrations_total{provider="lebrel",outcome="failed",
//	                             reason="retry_failed"}                 1
//	router_tool_narrations_total{provider="lebrel",outcome="exhausted"} 0
//
// The narration was DETECTED (narrated=2), the ladder RAN, and one of the
// retries FAILED with reason=retry_failed. The retry could not run, so the
// lane handed the client the prose it already had — and the client read a
// narration as the answer to its last tool turn.
//
// So the reprompts DID fire and the budget did NOT run out: exhausted=0.
// The inversion is the right response to the CLASSIFICATION, but the
// failure that killed this session was a retry that could not run, and the
// inversion does not change the budget (#116), the admission bound
// (#123/#125) or the pool. A retry that cannot run is a CAPACITY problem,
// and the operator reading the graph has to fix it there.
func TestTheProductionDeathOf20261214IsDetectedAndReprompted(t *testing.T) {
	const production = "I'll start by mapping the real code surface before reading anything."
	if !toolNarrationOnly(production) {
		t.Errorf("toolNarrationOnly(%q) = false, want true — the production narration must be reprompted", production)
	}
}

// The same sentence, mid-flight.
//
// The production request carried a tool result, so the conversation was
// mid-flight: the client had run a tool and was waiting for the next step.
func TestTheProductionDeathOf20261214IsDetectedMidFlight(t *testing.T) {
	const production = "I'll start by mapping the real code surface before reading anything."
	state := toolNarrationState{midFlight: true}
	if !toolNarrationOnlyWithState(production, state) {
		t.Errorf("toolNarrationOnlyWithState(%q, mid-flight) = false, want true", production)
	}
}

// The CLASSIFICATION, pinned.
//
// The production ledger shows the ladder ran and one retry failed, so the
// death was a RETRY THAT COULD NOT RUN — not a detector miss, and not a
// budget exhaustion. The counter is what says so: a detector miss moves NO
// counter at all, and an exhaustion moves the exhausted counter.
//
// The detector test above is the half that rules the detector miss out: the
// narration WAS classified as a narration, so it entered the funnel that
// these counters count.
func TestTheProductionDeathOf20261214WasNotADetectorMissAndNotAnExhaustion(t *testing.T) {
	const production = "I'll start by mapping the real code surface before reading anything."
	// It is a narration: it names no deliverable and delivers no finding.
	if !toolNarrationOnlyWithState(production, toolNarrationState{midFlight: true}) {
		t.Error("the production sentence was read as an answer mid-flight")
	}
	// And it is not a delivered answer by any of the structural signals.
	if toolNarrationDeliveredAnywhere(production) {
		t.Error("the production sentence carried a finding — it should not")
	}
	if toolNarrationStructurallyFinal(production) {
		t.Error("the production sentence was read as a finished answer")
	}
}

// The LABEL the first turn answered with.
//
// The client asked for a bug analysis and the model answered "Repository bug
// analysis" — a noun phrase that names the task and delivers nothing. It is
// not a promise (there is no frame), so the old enumeration never reached
// it, and the old rule read it as an answer.
//
// Under the inverted rule it is a preamble: it carries no finding, no
// pointer, no value, and it instructs nobody.
func TestTheLabelTheFirstProductionTurnAnsweredWithIsReprompted(t *testing.T) {
	const production = "Repository bug analysis"
	if !toolNarrationOnly(production) {
		t.Errorf("toolNarrationOnly(%q) = false, want true — a label delivers nothing", production)
	}
}

// The shapes the ENUMERATION never reached.
//
// These are the replies the old rule read as answers, because none of them
// carries a promise frame, a start-by, a temporal clause or a gerund that
// the word-shaped rule knew.
//
// They are the shapes the inversion is FOR: a reply that names no
// deliverable and delivers no finding is a preamble, and its wording is
// irrelevant.
//
// The LABEL is the one the production session actually produced, and it is
// the clearest case of the whole change: "Repository bug analysis" carries
// no finding, no pointer, no value and no instruction. The old rule read it
// as an answer because none of its markers matched it, and the session
// moved on with a label where an answer was expected.
func TestTheInversionReachesTheShapesTheEnumerationNeverReached(t *testing.T) {
	preambles := []string{
		// A label: the production turn's own reply.
		"Repository bug analysis",
		// A task restated as a noun phrase.
		"Read-only bug analysis of the collector routes",
		// A plan without a frame.
		"First the entry point, then the router, then the bridge.",
		// A gerund clause whose verb the old list did not carry.
		"Triangulating the collector routes against the worker engine.",
		"Adjudicating between the two implementations.",
		"Reconciling the two schemas.",
		// A gerund clause with a trailing phrase.
		"Checking the logs in a moment.",
		"Understanding the routing first.",
	}
	for _, preamble := range preambles {
		if !toolNarrationOnly(preamble) {
			t.Errorf("toolNarrationOnly(%q) = false, want true — a reply that delivers nothing is a preamble", preamble)
		}
	}
}

// A DECLARATIVE that ASSERTS is a delivery.
//
// "The collector routes are worth a look." and "The next step is the entry
// point." state something about the world, and the claim machinery reads
// them as findings. They are answers, and the inverted rule leaves them
// alone.
//
// That is the boundary of the change, and it is deliberate: the rule does
// not reprompt a reply that STATES something, it reprompts a reply that
// says nothing.
func TestTheInversionLeavesADeclarativeThatAssertsAlone(t *testing.T) {
	declaratives := []string{
		"The collector routes are worth a look.",
		"The next step is the entry point.",
	}
	for _, declarative := range declaratives {
		if toolNarrationOnly(declarative) {
			t.Errorf("toolNarrationOnly(%q) = true, want false — a reply that states a finding must not be reprompted", declarative)
		}
	}
}

// The shapes the ENUMERATION did reach, still reached.
//
// The inversion must not lose what the old rule caught: the promise frames,
// the start-bys, the temporal clauses and the gerunds are all still
// preambles.
func TestTheInversionKeepsEveryShapeTheOldRuleCaught(t *testing.T) {
	preambles := []string{
		"I'll start by orienting myself in the repository.",
		"Let me check the configuration file first.",
		"Before reading code, I need the entry point.",
		"Time to read the config and see what it says.",
		"Mapping the repository now so I know where the handlers live.",
		"Starting with the entrypoints and the modules the brief names.",
		"The repo is large. Let me survey the highest-risk areas before reading in depth.",
	}
	for _, preamble := range preambles {
		if !toolNarrationOnly(preamble) {
			t.Errorf("toolNarrationOnly(%q) = false, want true — a promise must be reprompted", preamble)
		}
	}
}

// The false-positive side, from the OTHER end.
//
// A reply that is POSITIVELY final is the answer the client asked for, and
// reprompting it spends a turn of the account's daily allowance AND throws
// the answer away.
//
// The rule accepts a reply that proves a delivery: a finding, a pointer, a
// report, a concrete value, a refusal, a question, a completion marker, a
// promise to TALK, or a reply addressed to the client.
func TestTheInversionAcceptsEveryShapeThatProvesADelivery(t *testing.T) {
	answers := []struct {
		name  string
		prose string
	}{
		{name: "a delivered finding", prose: "The config file names two providers: lebrel and deepseek-web."},
		{name: "a pointer", prose: "Here is the entry point: cmd/AI Assistant/main.go."},
		{name: "a link", prose: "See https://example.com/docs for the details."},
		{name: "a count with a unit", prose: "There are 12 handler files in the chat package."},
		{name: "a concrete value", prose: "The port is 3177."},
		{name: "a quoted token", prose: "The error is `agent_request_failed`."},
		{name: "a refusal", prose: "I cannot access the network."},
		{name: "a question", prose: "Which file should I open first?"},
		{name: "a completion marker", prose: "Done."},
		{name: "a promise to talk", prose: "I'll explain how to run the integration tests."},
		{name: "a greeting", prose: "Hello."},
		{name: "an instruction to the client", prose: "Run the tests first."},
		{name: "an answer in another language", prose: "Le port est 3177."},
	}
	state := toolNarrationState{midFlight: true}
	for _, tt := range answers {
		t.Run(tt.name, func(t *testing.T) {
			if toolNarrationOnlyWithState(tt.prose, state) {
				t.Errorf("toolNarrationOnlyWithState(%q, mid-flight) = true, want false — a delivered answer must not be reprompted", tt.prose)
			}
		})
	}
}

// A promise is not final, whatever else it carries.
//
// "I'll read the config to confirm whether the port is 3177." carries a
// number, and it is still a promise: the number is the thing the promise is
// ABOUT. A promise that DELIVERS in the same turn is a different reply —
// "I'll check the API. It returns 200." — and it stays an answer.
func TestAPromiseIsNotFinalEvenWhenItCarriesAValue(t *testing.T) {
	promises := []string{
		"I'll read the config to confirm whether the port is 3177.",
		"I'll check the port: 3177.",
		"I'll count the lines: 42.",
	}
	for _, promise := range promises {
		if !toolNarrationOnly(promise) {
			t.Errorf("toolNarrationOnly(%q) = false, want true — a promise that has not acted is not final", promise)
		}
	}
	deliveries := []string{
		"I'll check the API. It returns 200.",
		"I'll check the logs. The build passes.",
		"I'll read the config; it names two providers.",
	}
	for _, delivery := range deliveries {
		if toolNarrationOnly(delivery) {
			t.Errorf("toolNarrationOnly(%q) = true, want false — a promise that delivered in the same turn is an answer", delivery)
		}
	}
}

// The state still decides the ANNOUNCEMENT.
//
// A reply that opens on a gerund or on a fragment-initial function word is
// the model's next step, and the client is waiting for it only when the
// conversation says the task is mid-flight. Without that state it is
// ordinary chat.
//
// The state is the ONE thing the reply itself cannot say, and it is the
// client's fact rather than the model's.
func TestTheStateStillDecidesTheAnnouncement(t *testing.T) {
	announcements := []string{
		"Continuing with the worker engine.",
		"Now the collector routes.",
		"Next, the bridge.",
		"Moving on to the journal.",
		"On to the storage layer.",
	}
	state := toolNarrationState{midFlight: true}
	for _, announcement := range announcements {
		if !toolNarrationOnlyWithState(announcement, state) {
			t.Errorf("toolNarrationOnlyWithState(%q, mid-flight) = false, want true — an announcement must be reprompted", announcement)
		}
		if toolNarrationOnlyWithState(announcement, toolNarrationState{}) {
			t.Errorf("toolNarrationOnlyWithState(%q, not mid-flight) = true, want false — ordinary chat is not a narration", announcement)
		}
	}
}

// The rule is CLOSED: it does not depend on a promise-marker list.
//
// The claim of the inversion is that the verdict comes from the DELIVERY
// side, which is a closed set, and not from the promise side, which is
// open. So a reply with NO promise marker at all is still decided — and it
// is decided by whether it proves a delivery.
//
// The verbs here are ones the repository has never seen: interrogate,
// juxtapose, triangulate, adjudicate, reconcile. A rule that read a verb
// list would miss them; the inverted rule does not read verbs at all.
func TestTheInvertedRuleDecidesWithoutAPromiseMarker(t *testing.T) {
	// No promise marker, no delivery: a preamble.
	preambles := []string{
		"Triangulating the collector routes against the worker engine.",
		"Adjudicating between the two implementations.",
		"Reconciling the two schemas.",
	}
	for _, preamble := range preambles {
		if !toolNarrationOnly(preamble) {
			t.Errorf("toolNarrationOnly(%q) = false, want true — a reply that delivers nothing is a preamble", preamble)
		}
	}
	// The same verbs, but the reply DELIVERS: an answer.
	deliveries := []string{
		"Triangulating the collector routes against the worker engine shows two candidate paths.",
		"Adjudicating between the two implementations shows the storage layer is the newer one.",
	}
	for _, delivery := range deliveries {
		if toolNarrationOnly(delivery) {
			t.Errorf("toolNarrationOnly(%q) = true, want false — a delivered answer must not be reprompted", delivery)
		}
	}
}
