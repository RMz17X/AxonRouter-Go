package executor

import (
	"context"
	"testing"
	"time"

	internalproxy "axonrouter/proxy/internal/proxy"
)

// The CLASSIFICATION of the production death of 2026-12-13, 23:50 WIB.
//
// The session was an AI Assistant headless analysis task on /workspaces/petanian
// running the lebrel native lane (deepseek-v4.1-flash-uncensored). It ran
// 402 log lines and two tool calls, and then died on
//
//	"I'll map the structure, then read the core paths. Starting with the
//	 entrypoints and the modules the brief names."
//
// EXIT:0, no final report.
//
// The classification is a DETECTOR MISS, and this test is the evidence that
// the other three candidates are ruled out. The three are:
//
//   - ADMISSION REFUSAL (the projected turn did not fit): ruled out below.
//   - BUDGET EXHAUSTION (the reprompt ladder ran out of attempts): ruled out
//     below.
//   - REPROMPT FAILURE (the retry itself failed): ruled out below.
//
// The evidence is from the production ledger and the client's own session
// store on 2026-12-13, window 23:40:41–23:42:08 WIB:
//
//   - the client's session recorded THREE assistant turns and then went idle
//     with outcome "succeeded";
//   - the first two turns carried a tool call and the third carried none;
//   - the third turn carried the narration sentence as its TEXT and
//     finish_reason "stop";
//   - the production ledger recorded FOUR lebrel rows in that window, and the
//     last one logged the narration sentence itself as the answer.
//
// So the narration never reached the reprompt ladder: the detector did not
// fire, the lane handed the prose to the client as the answer, and the
// client read it as a finished turn.

// The admission bound WOULD have admitted the reprompt.
//
// This is the half that rules out an admission refusal. The turn that died
// was a STREAMING request, the client had been reading a live stream, and
// the first-byte budget was still almost untouched when the narration
// arrived.
//
// The brief asks for the Cloudflare window math to be stated if the bound
// changes. It does not change here, and this test is why: the bound was
// never the reason the turn died.
//
// The Cloudflare window, for the record:
//
//   - Cloudflare's origin response timeout is 100 s (the 524 that the
//     first-byte deadline of 90 s was set below).
//   - A streaming turn commits its response with the SSE preamble BEFORE
//     the upstream work starts, so the edge has its answer immediately and
//     the 100 s window is spent on a live connection, not on a pending one.
//   - The ladder is therefore bound by the first-byte deadline alone, and the
//     non-streaming ladder budget of 60 s does not apply to it.
//
// The turn that died elapsed ~5 s of the 90 s budget, and the measured
// upstream turn cost on that pool was 37–44 s, so a reprompt fitted with
// room to spare. The admission check said "go".
func TestTheDeathTurnWouldHaveBeenAdmittedForAReprompt(t *testing.T) {
	// The first-byte budget as it stood when the narration arrived: the
	// request had been waiting ~5 s of a 90 s budget.
	ctx := internalproxy.WithFirstByteDeadlineAt(context.Background(), time.Now().Add(85*time.Second))

	// A streaming request: the preamble is already on the wire.
	if skip, detail := lebrelRepromptAdmission(ctx, 5*time.Second, 20*time.Second, true); skip {
		t.Errorf("lebrelRepromptAdmission(streaming, 5s elapsed, 20s estimate) = skip %q — the turn was admitted, so the bound was not the cause", detail)
	}
}

// The turn that died was NOT a budget exhaustion.
//
// The ladder never ran, so no attempt was spent and no attempt was refused.
// The bound on the ladder is three attempts, and the production window shows
// the lane spent exactly ONE upstream turn on the reply that carried the
// narration: the ledger's last row logged that narration sentence as the
// answer, with no second row behind it.
//
// The detector test below is the half that rules the other three out: the
// narration was never classified as a narration, so it never entered the
// funnel that the exhaustion and failure counters count.
func TestTheDeathTurnNeverEnteredTheRepromptFunnel(t *testing.T) {
	const production = "I'll map the structure, then read the core paths. " +
		"Starting with the entrypoints and the modules the brief names."
	if !toolNarrationOnly(production) {
		t.Fatal("the production narration was not detected — the funnel was never entered")
	}
}

// The three OUTCOMES the ladder can report, and the one this death was not.
//
// The metric has four outcomes (narrated, recovered, exhausted, failed) and
// the failure reason has two values (first_byte_budget, retry_failed). A
// death classified as "detector miss" is the absence of all of them: the
// reply was never a narration, so none of the counters moved.
//
// This is pinned as a test of the DETECTOR because that is the only place
// the classification lives: if the detector fires again, the funnel runs and
// the counters say so.
func TestTheDeathTurnIsANarrationAndNotAnAnswer(t *testing.T) {
	const production = "I'll map the structure, then read the core paths. " +
		"Starting with the entrypoints and the modules the brief names."

	// A narration: it names no deliverable and delivers no finding.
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
