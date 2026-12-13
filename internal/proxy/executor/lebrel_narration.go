package executor

import (
	"context"
	"fmt"
	"strings"
	"time"

	"axonrouter/proxy/internal/lebrel"
	"axonrouter/proxy/internal/log"
	"axonrouter/proxy/internal/observ"
	"axonrouter/proxy/internal/proxy"
)

// The instruction the retry carries.
//
// It names the tools the client declared, so the model does not have to
// pick a name that does not exist, and it says plainly that the reply must
// BE the call: what went wrong is that the reply was a promise instead of
// the action.
//
// The last sentence is the way out. A model that believes the request needs
// no tool data says so in plain text, and the retry then carries no call and
// the client keeps its original answer — so the instruction cannot push a
// finished answer into a call that was never needed.
//
// The EMPTY answer gets its own words. The upstream sometimes answers a
// tool-declared request with nothing at all: no content, no call, a
// `finish_reason` of "stop". Telling the model that it "only made a promise"
// about a reply it never made reads as a non sequitur, and a model that
// cannot make sense of the instruction is not going to comply with it. The
// two failures are told apart because they are told apart to the model.
//
// lebrelRepromptInstruction is the narration one — the reply the model made
// was a promise.
func lebrelRepromptInstruction(tools []deepSeekToolSpec) string {
	return lebrelRepromptInstructionFor(tools, false, 1)
}

// lebrelEmptyRepromptInstruction is the empty-answer one.
func lebrelEmptyRepromptInstruction(tools []deepSeekToolSpec) string {
	return lebrelRepromptInstructionFor(tools, true, 1)
}

// lebrelRepromptInstructionFor renders the instruction for one failure kind
// and one attempt.
//
// The attempt number ESCALATES the wording. A model that ignored the first
// instruction did not misread it — the agentic system prompt is enormous and
// dilutes any rule in it — so a second turn carrying the same words buys
// another coin flip. Each retry therefore says something the previous one
// did not, and the LAST one names the exact shape of the reply it wants:
//
//	emit the tool call NOW, no prose before it.
//
// That last shape is the one the prompt convention cannot express on its
// own. The tool prompt teaches the JSON object, and the rule against
// narration says "do not narrate", and neither of them says "the FIRST thing
// in your reply is the object, and nothing may come before it". A model that
// narrates is not disobeying either rule; it is obeying both and putting a
// sentence in front of the object.
//
// This is the lane's stand-in for a protocol's `tool_choice: "required"`. The
// upstream has no tools parameter, so a required-equivalent can only be
// expressed through the prompt convention — and the prompt convention for
// "the call must come FIRST" is exactly what the third attempt says.
func lebrelRepromptInstructionFor(tools []deepSeekToolSpec, empty bool, attempt int) string {
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		if tool.Function.Name != "" {
			names = append(names, tool.Function.Name)
		}
	}
	var b strings.Builder
	if empty {
		b.WriteString("Your previous reply was empty: it carried no answer and no tool call at all, ")
		b.WriteString("so nothing was read, listed, searched or executed and the task cannot continue. Do it now. ")
	} else {
		b.WriteString("Your previous reply was only a promise: it announced what you were about to do and made no tool call, ")
		b.WriteString("so nothing was read, listed, searched or executed and the task cannot continue. Do it now. ")
	}
	b.WriteString("Your reply must be a single JSON object and nothing else, exactly in this shape: ")
	b.WriteString(`{"name": "<tool name>", "arguments": {<arguments matching that tool's parameters>}}`)
	b.WriteString(". ")
	if len(names) > 0 {
		b.WriteString("Call one of the tools you were given: ")
		b.WriteString(strings.Join(names, ", "))
		b.WriteString(". ")
	}
	b.WriteString("No prose, no plan, no explanation, no code fence — the JSON object alone is the reply. ")
	if attempt >= 2 {
		// The escalation. The first instruction said what the reply must be;
		// this one says what must NOT come before it, because a model that
		// narrates is obeying every rule it was given and still putting a
		// sentence in front of the object.
		b.WriteString("Your previous reply began with a sentence of narration. That sentence is what ended the session. ")
		b.WriteString("Do not write a single word before the tool call. ")
	}
	if attempt >= 3 {
		// The final attempt. It is maximally explicit about the shape, and
		// it names the tools one more time, because the model may have lost
		// the list in the length of the conversation.
		b.WriteString("EMIT THE TOOL CALL NOW, NO PROSE BEFORE IT: the first characters of your reply must be ")
		b.WriteString(`{"name":`)
		b.WriteString(", followed by the arguments, and nothing else. ")
		b.WriteString("Any sentence of explanation, plan or status before the object will be discarded and the session will end. ")
	}
	b.WriteString("If the request can be answered without any tool data at all, answer it in plain text instead.")
	return b.String()
}

// lebrelNarrationTurns reads the conversation the reply answers into the
// shape the structural rule wants.
//
// The structural rule is provider-agnostic, so it does not take the lebrel
// message type; this is the adapter that hands it what it needs.
func lebrelNarrationTurns(messages []lebrel.Message) []toolNarrationTurn {
	turns := make([]toolNarrationTurn, 0, len(messages))
	for _, message := range messages {
		turns = append(turns, toolNarrationTurn{role: message.Role, content: message.Content})
	}
	return turns
}

// lebrelTurnFunc runs one upstream turn.
type lebrelTurnFunc func(messages []lebrel.Message) (*lebrelNativeChat, error)

// lebrelMaxReprompts is how many reprompts ONE turn may spend.
//
// The bound is deliberate and it is a COST bound, not a correctness one: each
// reprompt is a real upstream turn, charged against the account's daily
// allowance (twenty turns a day on the free lane). So the budget is spent
// only on turns that actually narrated, and a turn that carried a call is
// never reprompted at all.
//
// One was not enough. The production observation that shaped this
// (2026-12-13, production 1.10.149): the same analysis task died on the
// FIRST turn with
//
//	"I'll start by mapping the repo structure, then read the core paths."
//
// The detector caught it — it is a promise, not a delivery — and the single
// reprompt fired. The RETRY narrated too, and the code then emitted the
// original, so the client saw one narration and no tool call: the same dead
// session the reprompt existed to save. A model that narrates tends to
// narrate again; one retry is a coin flip, and the session dies on the
// toss.
//
// Three is the bound because it is the point where the retries stop being
// coin flips and start being a ladder: each attempt escalates the wording,
// and the last one is maximally explicit about the reply's shape. A turn
// that burns three of the account's twenty daily turns and still narrates is
// a model that will not make the call, and the client is better served by
// the prose it can read than by an empty answer.
const lebrelMaxReprompts = 3

// lebrelRepromptTurnFloor is the shortest time a reprompt's turn is assumed to
// take when the ladder decides whether another one fits.
//
// A turn that narrated quickly is a weak predictor: the reply was short, so
// it says little about what a turn carrying tool arguments costs on the same
// conversation. The floor is the per-account upstream timeout
// (lebrelDefaultAccountTimeout) minus a little, so the admission check stays
// on the conservative side of one account's attempt.
const lebrelRepromptTurnFloor = 20 * time.Second

// lebrelNarrationLadderBudget bounds the narration ladder of a NON-streaming
// request.
//
// A non-streaming reply cannot send anything before the whole turn is done,
// so the total has to fit inside the edge's origin timeout (~100 s on
// Cloudflare) with room for the write. The ladder's own budget is set below
// that, and it is measured from the moment the ladder started — the first
// upstream turn included, because that turn is part of the same silent wait.
//
// A streaming reply has no such window: the preamble is already on the wire,
// and the heartbeat keeps the connection warm while the ladder runs. Its only
// bound is the request's first-byte deadline, which cancels the attempt.
const lebrelNarrationLadderBudget = 60 * time.Second

// lebrelRepromptAdmission reports whether another upstream turn still fits in
// the wait the client can be asked to sit through.
//
// The old check asked only whether the first-byte budget was ALREADY gone.
// That is too late to help: a reprompt admitted with one second left starts a
// turn that needs tens of seconds, the deadline fires in the middle of it, and
// the client waits the whole window for an answer the lane already had in
// hand. The check therefore projects forward: the time the last turn actually
// took is the estimate, and elapsed + estimate must still fit.
//
// detail names the window that refused, for the log line; the metric label is
// always first_byte_budget, because both cases are the same operator problem —
// the wait ran out before the ladder did.
func lebrelRepromptAdmission(ctx context.Context, elapsed, turnEstimate time.Duration, streaming bool) (bool, string) {
	if remaining, bounded := proxy.FirstByteRemaining(ctx); bounded && turnEstimate > remaining {
		return true, "the first-byte budget cannot cover another turn"
	}
	if streaming {
		return false, ""
	}
	if elapsed+turnEstimate > lebrelNarrationLadderBudget {
		return true, "the non-streaming delivery window cannot cover another turn"
	}
	return false, ""
}

// lebrelTurnEstimate clamps a measured turn duration to the ladder's floor.
func lebrelTurnEstimate(measured time.Duration) time.Duration {
	if measured < lebrelRepromptTurnFloor {
		return lebrelRepromptTurnFloor
	}
	return measured
}

// lebrelRepromptConfig is what the reprompt loop needs to know beyond the
// conversation itself.
type lebrelRepromptConfig struct {
	// allowsCall is false when the client's tool_choice forbids a call.
	allowsCall bool
	// provider and model label the metrics the loop records. Both are
	// gateway-known values, never free-form upstream text, so the series
	// stay bounded.
	provider string
	model    string
	// streaming marks a reply whose first byte is already on the wire. The
	// ladder of such a request is not bound by the non-streaming delivery
	// window: the client is reading a live stream with a heartbeat on it, so
	// only the first-byte deadline limits it.
	streaming bool
}

// lebrelRunWithReprompt runs the turn and reprompts it when the answer
// cannot be used.
//
// Every retry is a real upstream turn, and it is spent through the same pool
// and the same account bookkeeping as the first one — so the daily allowance
// is charged for it honestly.
//
// The retries never cost the client its answer: a retry that fails leaves
// the best answer so far as the answer.
//
// The request's first-byte budget is checked before every retry. The turns
// are sequential, so a narration that arrived at the end of the budget
// window would have the retry start against an expired deadline: it would
// fail immediately and turn a turn that had already produced an answer into a
// timeout. With the budget gone, the answer so far is what the client gets.
func lebrelRunWithReprompt(ctx context.Context, run lebrelTurnFunc, messages []lebrel.Message, tools []deepSeekToolSpec) (*lebrelNativeChat, error) {
	return lebrelRunWithRepromptAllowed(ctx, run, messages, tools, lebrelRepromptConfig{allowsCall: true})
}

// lebrelRunWithRepromptAllowed is lebrelRunWithReprompt with the client's
// tool_choice honoured.
//
// The call is only made when the client wanted a call AT ALL. A client that
// declared tools with tool_choice "none" wanted the declarations ignored:
// reprompting such a request spends further turns of the account's daily
// allowance and then hands the client a call it explicitly refused.
func lebrelRunWithRepromptAllowed(ctx context.Context, run lebrelTurnFunc, messages []lebrel.Message, tools []deepSeekToolSpec,
	cfg lebrelRepromptConfig) (*lebrelNativeChat, error) {
	ladderStart := time.Now()
	first, err := run(messages)
	if err != nil {
		return nil, err
	}
	if first == nil {
		return nil, fmt.Errorf("lebrel: the upstream produced no answer")
	}
	// A request without tools cannot be narration: there is nothing to
	// promise and nothing to call.
	if len(tools) == 0 || !cfg.allowsCall {
		return first, nil
	}
	// The conversation state the reply answers.
	//
	// It is read ONCE, before the first attempt, because it is a fact about
	// the REQUEST and not about the reply: whether the client just sent
	// tool results, and so whether it is waiting for the next step.
	//
	// The state is what makes the structural rule safe. Without it, a short
	// reply that delivers no finding is ambiguous — a preamble or a terse
	// answer — and guessing wrong costs a turn of the daily allowance and a
	// delivered answer. With it, the question is answered by a fact the
	// client already knows.
	state := toolNarrationStateFromTurns(lebrelNarrationTurns(messages))

	prose, calls := lebrelToolCalls(first.text, tools)
	if len(calls) > 0 || !toolNarrationOnlyWithState(prose, state) {
		return first, nil
	}
	// The turn narrated. This is the funnel's top: the answer carried no
	// call, so the lane considered reprompting it.
	observ.RecordToolNarration(cfg.provider, cfg.model, observ.ToolNarrationNarrated)

	// How long one more turn is expected to take. The turn that narrated is
	// the measurement, clamped to the ladder's floor because a fast, short
	// reply says little about what a turn carrying tool arguments costs on the
	// same conversation.
	turnEstimate := lebrelTurnEstimate(time.Since(ladderStart))

	// An empty answer is a different failure from a promise, and the model
	// is told which one it committed.
	//
	// The shape is re-derived on every attempt, because it can CHANGE: the
	// first answer may be empty and the retry a promise, and telling the
	// model about an empty reply it has already replaced is the non sequitur
	// the two instructions exist to avoid.
	empty := strings.TrimSpace(prose) == ""

	// The answer the client gets if every attempt fails to improve on it.
	//
	// It is the LAST attempt's answer, because that is the one the model
	// produced after being told exactly what was wrong with the one before
	// it: it is the most informed answer of the turn. When the last attempt
	// produced nothing at all, the first answer stands — an empty answer is
	// the one thing the lane must never hand back.
	last := first
	// exhausted distinguishes "every attempt narrated" from "a reprompt
	// could not run". They are different failures and an operator needs to
	// tell them apart: the first means the model will not make the call, the
	// second means the lane ran out of budget or pool.
	exhausted := true
	// reason names WHY a reprompt could not run.
	//
	// It is carried because "failed" alone does not say enough. The
	// production death of 2026-12-13 was a reprompt that could not run, and
	// the operator reading the graph saw one number that covered three
	// different causes. The reason is the answer to "what would I have to
	// fix", so it travels with the outcome.
	reason := ""

	for attempt := 1; attempt <= lebrelMaxReprompts; attempt++ {
		// Nothing left to wait for: the retry would start against an expired
		// deadline and fail immediately, or would need more time than the
		// client's wait still allows. The answer so far is what the client
		// gets.
		if skip, detail := lebrelRepromptAdmission(ctx, time.Since(ladderStart), turnEstimate, cfg.streaming); skip {
			log.WarnCtx(ctx, "lebrel", "the narration reprompt was skipped: the wait cannot cover another turn",
				"attempt", attempt, "elapsedMs", time.Since(ladderStart).Milliseconds(),
				"turnEstimateMs", turnEstimate.Milliseconds(), "detail", detail)
			exhausted = false
			reason = observ.ToolNarrationReasonFirstByteBudget
			break
		}

		// The retry: the same conversation, plus the instruction the answer
		// ignored, escalated for this attempt.
		retryMessages := make([]lebrel.Message, 0, len(messages)+attempt)
		retryMessages = append(retryMessages, messages...)
		retryMessages = append(retryMessages, lebrel.Message{
			Role:    "user",
			Content: lebrelRepromptInstructionFor(tools, empty, attempt),
		})
		attemptStart := time.Now()
		retry, err := run(retryMessages)
		if err != nil {
			// The retry failed — the pool ran out of turns, the upstream
			// refused the account. The answer so far is still an answer, so
			// the client gets it.
			log.WarnCtx(ctx, "lebrel", "the narration retry failed", "attempt", attempt, "error", err)
			exhausted = false
			reason = observ.ToolNarrationReasonRetryFailed
			break
		}
		if retry == nil {
			exhausted = false
			reason = observ.ToolNarrationReasonRetryFailed
			break
		}
		turnEstimate = lebrelTurnEstimate(time.Since(attemptStart))

		retryProse, retryCalls := lebrelToolCalls(retry.text, tools)
		if len(retryCalls) > 0 {
			// The call is what the client asked for. It replaces everything
			// that came before it.
			observ.RecordToolNarration(cfg.provider, cfg.model, observ.ToolNarrationRecovered)
			return retry, nil
		}
		// A retry that answers in PLAIN TEXT has answered. The client asked
		// with tool_choice "auto", the model chose to answer, and that answer
		// is worth more than the narration the retry exists to replace.
		if strings.TrimSpace(retryProse) != "" && !toolNarrationOnlyWithState(retryProse, state) {
			observ.RecordToolNarration(cfg.provider, cfg.model, observ.ToolNarrationRecovered)
			return retry, nil
		}
		// It narrated again. The freshest answer is kept for the exhaustion
		// case, and the next attempt escalates the instruction.
		//
		// The failure shape moves with it: a turn that started empty and
		// answered with a promise is a promise now, and the next instruction
		// says so.
		if strings.TrimSpace(retryProse) != "" {
			last = retry
		}
		empty = strings.TrimSpace(retryProse) == ""
	}

	// Every attempt narrated, or a reprompt could not run. The client gets the
	// last answer — never an empty one — and the outcome is visible.
	//
	// The answer is the model's own text: the lane does not repair it, it
	// hands back what the model said and lets the client read it.
	//
	// The two outcomes are different failures and an operator has to tell
	// them apart:
	//
	//   - EXHAUSTED: the model narrated on every attempt. The ladder ran
	//     and the model would not make the call. This is a MODEL problem.
	//   - FAILED: a reprompt could not run. The ladder never got its turn.
	//     This is a CAPACITY problem — the pool was out of turns, the
	//     upstream refused the retry, or the request's first-byte budget
	//     was gone.
	//
	// The production death of 2026-12-13 was the second kind, and the
	// metric could not say so: "failed" covered three different reasons,
	// so an operator reading router_tool_narrations_total saw one number
	// and three possible causes. The reason is carried in the log line and
	// in the metric label, so the graph answers the question on its own.
	if exhausted {
		observ.RecordToolNarration(cfg.provider, cfg.model, observ.ToolNarrationExhausted)
		log.WarnCtx(ctx, "lebrel", "the narration reprompt budget was exhausted: the model narrated on every attempt",
			"attempts", lebrelMaxReprompts)
	} else {
		observ.RecordToolNarrationWithReason(cfg.provider, cfg.model, observ.ToolNarrationFailed, reason)
		log.WarnCtx(ctx, "lebrel", "the narration reprompt could not run: the answer so far is what the client gets",
			"reason", reason)
	}
	return last, nil
}
