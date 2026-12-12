package executor

import (
	"context"
	"fmt"
	"strings"

	"axonrouter/proxy/internal/lebrel"
	"axonrouter/proxy/internal/log"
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
	return lebrelRepromptInstructionFor(tools, false)
}

// lebrelEmptyRepromptInstruction is the empty-answer one.
func lebrelEmptyRepromptInstruction(tools []deepSeekToolSpec) string {
	return lebrelRepromptInstructionFor(tools, true)
}

// lebrelRepromptInstructionFor renders the instruction for one failure kind.
func lebrelRepromptInstructionFor(tools []deepSeekToolSpec, empty bool) string {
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
	b.WriteString("If the request can be answered without any tool data at all, answer it in plain text instead.")
	return b.String()
}

// lebrelTurnFunc runs one upstream turn.
type lebrelTurnFunc func(messages []lebrel.Message) (*lebrelNativeChat, error)

// lebrelRunWithReprompt runs the turn and reprompts it once when the answer
// cannot be used.
//
// The retry is a real upstream turn, and it is spent through the same pool
// and the same account bookkeeping as the first one — so the daily allowance
// is charged for it honestly.
//
// The retry never costs the client its answer: a retry that fails leaves the
// original answer as the answer.
//
// The request's first-byte budget is checked before the retry starts. The two
// turns are sequential, so a narration that arrived at the end of the budget
// window would have the retry start against an expired deadline: it would
// fail immediately and turn a turn that had already produced an answer into a
// timeout. With the budget gone, the original answer is what the client gets.
func lebrelRunWithReprompt(ctx context.Context, run lebrelTurnFunc, messages []lebrel.Message, tools []deepSeekToolSpec) (*lebrelNativeChat, error) {
	return lebrelRunWithRepromptAllowed(ctx, run, messages, tools, true)
}

// lebrelRunWithRepromptAllowed is lebrelRunWithReprompt with the client's
// tool_choice honoured.
//
// The call is only made when the client wanted a call AT ALL. A client that
// declared tools with tool_choice "none" wanted the declarations ignored:
// reprompting such a request spends a second turn of the account's daily
// allowance and then hands the client a call it explicitly refused.
func lebrelRunWithRepromptAllowed(ctx context.Context, run lebrelTurnFunc, messages []lebrel.Message, tools []deepSeekToolSpec,
	allowsCall bool) (*lebrelNativeChat, error) {
	first, err := run(messages)
	if err != nil {
		return nil, err
	}
	if first == nil {
		return nil, fmt.Errorf("lebrel: the upstream produced no answer")
	}
	// A request without tools cannot be narration: there is nothing to
	// promise and nothing to call.
	if len(tools) == 0 || !allowsCall {
		return first, nil
	}
	prose, calls := lebrelToolCalls(first.text, tools)
	if len(calls) > 0 || !toolNarrationOnly(prose) {
		return first, nil
	}
	// An empty answer is a different failure from a promise, and the model
	// is told which one it committed.
	empty := strings.TrimSpace(prose) == ""

	// Nothing left to wait for: the retry would start against an expired
	// deadline and fail immediately, so the original answer is what the
	// client gets.
	if proxy.FirstByteBudgetSpent(ctx) {
		return first, nil
	}

	// The retry: the same conversation, plus the instruction the first
	// answer ignored.
	retryMessages := make([]lebrel.Message, 0, len(messages)+1)
	retryMessages = append(retryMessages, messages...)
	retryMessages = append(retryMessages, lebrel.Message{
		Role:    "user",
		Content: lebrelRepromptInstructionFor(tools, empty),
	})
	retry, err := run(retryMessages)
	if err != nil {
		// The retry failed — the pool ran out of turns, the upstream
		// refused the account. The original answer is still an answer, so
		// the client gets it.
		log.WarnCtx(ctx, "lebrel", "the narration retry failed", "error", err)
		return first, nil
	}
	if retry == nil {
		return first, nil
	}
	return lebrelBetterAnswer(first, retry, tools), nil
}

// lebrelBetterAnswer picks the answer the client should see.
//
// The retry's answer wins when it carries anything a client can act on: a
// call, or prose that is not itself a promise. A retry that answers in plain
// text HAS answered — the client asked with tool_choice "auto", the model
// chose to answer, and that answer is worth more than the empty stop the
// first attempt produced.
//
// The first answer wins only when the retry produced nothing better, which
// is the case the retry was meant to fix: the upstream was asked twice and
// answered twice with nothing.
func lebrelBetterAnswer(first *lebrelNativeChat, retry *lebrelNativeChat, tools []deepSeekToolSpec) *lebrelNativeChat {
	if retry == nil {
		return first
	}
	prose, calls := lebrelToolCalls(retry.text, tools)
	if len(calls) > 0 {
		return retry
	}
	// A retry that answers in plain text is an answer, as long as it is not
	// another promise. A promise is what the retry exists to replace.
	if strings.TrimSpace(prose) != "" && !toolNarrationOnly(prose) {
		return retry
	}
	return first
}
