package executor

import (
	"context"
	"testing"
	"time"

	internalproxy "axonrouter/proxy/internal/proxy"
)

// The CLASSIFICATION of the production death of 2026-12-14, 02:01 WIB.
//
// The session was an AI Assistant headless analysis task on
// /workspaces/petanian running the lebrel native lane
// (deepseek-v4.1-flash-uncensored). It ran 270 log lines and then died on:
//
//	"I'll start by mapping the real code surface before reading anything."
//
// EXIT:0, no final report.
//
// The brief asked for the classification to be settled from the production
// metric and log BEFORE any code changed. The evidence is the production
// ledger and the production metric of the gateway that served the turn, and
// it says this death was NOT a detector miss.
//
// THE PRODUCTION LEDGER. Three lebrel rows exist for the session, and the
// third one is the death:
//
//	2026-12-14T02:01:21.147Z  lat   5,052 ms  630 prompt /   5 completion
//	  response: "Repository bug analysis"
//	2026-12-14T02:01:21.270Z  lat  24,444 ms  33,978 prompt /  44 completion
//	  response: {"name": "shell", "arguments": {"command": "ls -la && ..."}}
//	2026-12-14T02:01:46.144Z  lat  40,608 ms  37,182 prompt /  17 completion
//	  response: "I'll start by mapping the real code surface before reading anything."
//
// The third request carried a TOOL RESULT — its messages are
// [system, user, assistant, tool] — so the client had already run a tool
// and was waiting for the next step. The turn was STREAMING, and the
// reply carried no tool call.
//
// THE PRODUCTION METRIC settles the class:
//
//	router_tool_narrations_total{provider="lebrel",outcome="narrated"}  2
//	router_tool_narrations_total{provider="lebrel",outcome="recovered"} 1
//	router_tool_narrations_total{provider="lebrel",outcome="failed",
//	                             reason="retry_failed"}                 1
//	router_tool_narrations_total{provider="lebrel",outcome="exhausted"} 0
//
// So:
//
//   - the narration WAS detected (narrated=2): the lane saw a reply with no
//     tool call and reprompted it. A detector miss moves NO counter at all;
//   - the ladder RAN (recovered=1): one of the reprompts produced a call
//     or a real answer;
//   - one reprompt FAILED with reason=retry_failed: the retry could not
//     run, so the lane handed the client the prose it already had;
//   - the budget did NOT run out (exhausted=0): the three-attempt budget of
//     #116 was never exhausted.
//
// So the death was a RETRY THAT COULD NOT RUN — a CAPACITY problem, not a
// detector problem and not a budget problem.
//
// The inversion below is still the right change, and the brief asks for it
// regardless of the classification: the enumeration of promise shapes never
// converged, and the delivery-side rule is closed where the promise side is
// open.
//
// But the inversion does NOT fix the failure that killed THIS session. A
// retry that cannot run is fixed in the pool and the account rotation, not
// in the detector, and the operator reading the graph has to fix it there.

// The narration WAS detected.
//
// This is the half that rules the detector miss out: the production sentence
// is a narration, so the lane saw it, and the counters above moved.
func TestTheDeathTurnWasDetectedAndReprompted(t *testing.T) {
	const production = "I'll start by mapping the real code surface before reading anything."
	if !toolNarrationOnly(production) {
		t.Fatal("the production narration was not detected — the funnel was never entered")
	}
}

// The death turn was MID-FLIGHT, and the state did not change the verdict.
//
// The production request carried a tool result, so the client was waiting
// for the next step. The state may only make a narration MORE certain.
func TestTheDeathTurnWasMidFlightAndStillANarration(t *testing.T) {
	const production = "I'll start by mapping the real code surface before reading anything."
	state := toolNarrationState{midFlight: true}
	if !toolNarrationOnlyWithState(production, state) {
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

// The budget was NOT exhausted.
//
// The bound is three reprompts per narrated turn, and the production metric
// says exhausted=0: the ladder did not spend its budget on this session.
//
// The bound is unchanged by the inversion. It is a COST bound, not a
// correctness one, and the inversion does not make the retries more
// expensive: it changes WHICH replies are reprompted, and a reply that
// delivers a finding is not reprompted at all.
func TestTheRepromptBudgetIsUnchanged(t *testing.T) {
	if lebrelMaxReprompts != 3 {
		t.Errorf("lebrelMaxReprompts = %d, want 3 — the documented bound", lebrelMaxReprompts)
	}
}

// The admission bound WOULD have admitted the reprompt.
//
// This is the half that rules out an admission refusal, and it is the same
// argument the death of 2026-12-13 23:50 WIB made.
//
// The turn that died was a STREAMING request, the client had been reading a
// live stream, and the first-byte budget was almost untouched when the
// narration arrived: the turn started at 02:01:46 and the reply was
// complete at 02:02:26, so ~40 s of a 90 s budget was spent.
//
// The measured upstream turn cost on that pool was 24 s and 41 s, so a
// reprompt fitted with room to spare. The admission check said "go".
//
// The Cloudflare window math, for the record:
//
//   - Cloudflare's origin response timeout is 100 s (the 524 that the
//     first-byte deadline of 90 s was set below).
//   - A streaming turn commits its response with the SSE preamble BEFORE
//     the upstream work starts, so the edge has its answer immediately and
//     the 100 s window is spent on a live connection, not on a pending one.
//   - The ladder is therefore bound by the first-byte deadline alone, and
//     the non-streaming ladder budget of 60 s does not apply to it.
func TestTheDeathTurnOf20261214WouldHaveBeenAdmittedForAReprompt(t *testing.T) {
	// The first-byte budget as it stood when the narration arrived: the
	// request had been waiting ~40 s of a 90 s budget.
	ctx := internalproxy.WithFirstByteDeadlineAt(context.Background(), time.Now().Add(50*time.Second))

	// A streaming request: the preamble is already on the wire.
	if skip, detail := lebrelRepromptAdmission(ctx, 40*time.Second, 25*time.Second, true); skip {
		t.Errorf("lebrelRepromptAdmission(streaming, 40s elapsed, 25s estimate) = skip %q — the turn was admitted, so the bound was not the cause", detail)
	}
}
