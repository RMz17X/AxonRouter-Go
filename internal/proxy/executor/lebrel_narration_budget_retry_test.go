package executor

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"axonrouter/proxy/internal/lebrel"
	"axonrouter/proxy/internal/observ"
)

// The narration reprompt budget.
//
// One reprompt was a coin flip: the model narrated, the retry narrated too,
// and the lane handed the client the original prose — so the agentic session
// ended exactly where it would have ended without the retry. The production
// observation that shaped this (2026-12-13, production 1.10.149) was exactly
// that shape:
//
//	"I'll start by mapping the repo structure, then read the core paths."
//
// on the FIRST turn of a long analysis task.
//
// So the budget is three reprompts, and each one ESCALATES the instruction.
// The last attempt is maximally explicit about the reply's shape, because
// the prompt convention cannot say "the call must come first" on its own:
// the tool prompt teaches the object, and the rule against narration says
// "do not narrate", and a model that narrates is obeying both.
//
// These pin the three properties that make the budget worth having:
//
//   - a model that narrates twice and then calls is SAVED, and the client
//     sees the call;
//   - a model that narrates on every attempt still leaves the client with
//     prose, never an empty answer, and the exhaustion is visible;
//   - a delivered answer is never reprompted, however it is shaped.

// lebrelNarrationBudgetTool is the one declared tool.
func lebrelNarrationBudgetTool() []deepSeekToolSpec {
	return []deepSeekToolSpec{lebrelTestTool("read_file")}
}

// The production shape: the model narrates on the first turn.
const lebrelProductionNarration = "I'll start by mapping the repo structure, then read the core paths."

// A model that narrates twice and then calls is saved.
//
// This is the case the single retry missed: the retry narrated too, so the
// client got prose and the session died. With a ladder of retries, the third
// turn carries the call — and the client sees it.
func TestLebrelNarrationTwiceThenACallReachesTheClient(t *testing.T) {
	tools := lebrelNarrationBudgetTool()
	messages := []lebrel.Message{{Role: "user", Content: "analyze the repository"}}

	turns := 0
	run := func([]lebrel.Message) (*lebrelNativeChat, error) {
		turns++
		switch turns {
		case 1:
			return &lebrelNativeChat{text: lebrelProductionNarration}, nil
		case 2:
			return &lebrelNativeChat{text: "I'll begin by exploring the codebase."}, nil
		default:
			return &lebrelNativeChat{text: `{"name":"read_file","arguments":{"path":"main.go"}}`}, nil
		}
	}

	chat, err := lebrelRunWithReprompt(context.Background(), run, messages, tools)
	if err != nil {
		t.Fatalf("lebrelRunWithReprompt() error = %v", err)
	}
	if turns != 3 {
		t.Fatalf("upstream turns = %d, want 3 — the answer, two narrations and the call", turns)
	}
	_, calls := lebrelToolCalls(chat.text, tools)
	if len(calls) != 1 {
		t.Fatalf("calls = %d, want 1 — the client must see the call the third turn produced", len(calls))
	}
	if calls[0]["function"].(map[string]any)["name"] != "read_file" {
		t.Errorf("call = %v, want the read_file call", calls[0])
	}
}

// The model that narrates on EVERY attempt still leaves the client with
// prose.
//
// An empty answer is the worst thing this lane can hand back: the agentic
// client reads it as "the model finished", and the session ends with nothing
// to show. So the LAST prose is emitted — once — and the exhaustion is
// logged and counted, so an operator can see that the reprompts are not
// working on that model.
//
// Each attempt narrates differently, so the answer pins WHICH prose was
// emitted: the last one, not the first.
func TestLebrelNarrationOnEveryAttemptEmitsTheLastProseOnce(t *testing.T) {
	tools := lebrelNarrationBudgetTool()
	messages := []lebrel.Message{{Role: "user", Content: "analyze the repository"}}

	narrations := []string{
		"I'll begin by exploring the codebase.",
		"Let me check the repository structure first.",
		"Time to read the entry point.",
		"First I'll map out the repo structure.",
	}
	turns := 0
	run := func([]lebrel.Message) (*lebrelNativeChat, error) {
		turns++
		return &lebrelNativeChat{text: narrations[turns-1]}, nil
	}

	chat, err := lebrelRunWithReprompt(context.Background(), run, messages, tools)
	if err != nil {
		t.Fatalf("lebrelRunWithReprompt() error = %v", err)
	}
	if turns != 1+lebrelMaxReprompts {
		t.Fatalf("upstream turns = %d, want %d — the answer and the whole reprompt budget", turns, 1+lebrelMaxReprompts)
	}
	if chat.text == "" {
		t.Fatal("the client got an empty answer — the last prose must be emitted instead")
	}
	last := narrations[len(narrations)-1]
	if chat.text != last {
		t.Errorf("the answer = %q, want the last prose the model produced (%q)", chat.text, last)
	}
	// The prose is emitted ONCE: a client that reads the answer as a final
	// message must not see the same sentence three times.
	if got := strings.Count(chat.text, last); got != 1 {
		t.Errorf("the prose appears %d times in the answer, want 1: %q", got, chat.text)
	}
}

// A delivered answer is never reprompted, however it is shaped.
//
// This is the false-positive side, and it is the expensive one: the model
// answered, the answer is the answer, and a reprompt would spend turns of
// the account's daily allowance and then throw that answer away.
func TestLebrelDeliveredAnswerIsNeverRetried(t *testing.T) {
	tests := []struct {
		name string
		text string
	}{
		{name: "a plain finding", text: "The entry point is cmd/main.go and the router lives in internal/proxy."},
		{name: "a finding that opens with a promise", text: "I'll check the config. The port is 3177."},
		{name: "a report", text: "I'll explain how the router picks an account."},
		{name: "a short factual answer", text: "42"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tools := lebrelNarrationBudgetTool()
			messages := []lebrel.Message{{Role: "user", Content: "what is the entry point?"}}

			turns := 0
			run := func([]lebrel.Message) (*lebrelNativeChat, error) {
				turns++
				return &lebrelNativeChat{text: tt.text}, nil
			}

			chat, err := lebrelRunWithReprompt(context.Background(), run, messages, tools)
			if err != nil {
				t.Fatalf("lebrelRunWithReprompt() error = %v", err)
			}
			if turns != 1 {
				t.Fatalf("upstream turns = %d, want 1 — a delivered answer is never reprompted", turns)
			}
			if chat.text != tt.text {
				t.Errorf("the answer changed: %q", chat.text)
			}
		})
	}
}

// The instruction ESCALATES with every attempt.
//
// A retry that carries the same words buys another coin flip, so each attempt
// has to say something the previous one did not. The last one names the
// exact shape of the reply it wants.
func TestLebrelRepromptInstructionEscalatesWithEveryAttempt(t *testing.T) {
	tools := lebrelNarrationBudgetTool()

	first := lebrelRepromptInstructionFor(tools, false, 1)
	second := lebrelRepromptInstructionFor(tools, false, 2)
	third := lebrelRepromptInstructionFor(tools, false, 3)

	if len(second) <= len(first) {
		t.Errorf("the second instruction is not longer than the first: %d vs %d", len(second), len(first))
	}
	if len(third) <= len(second) {
		t.Errorf("the third instruction is not longer than the second: %d vs %d", len(third), len(second))
	}
	// The first instruction says what the reply must be.
	if !strings.Contains(first, "single JSON object") {
		t.Errorf("the first instruction does not name the reply's shape: %s", first)
	}
	// The second one says what must NOT come before it.
	if !strings.Contains(second, "Do not write a single word before the tool call") {
		t.Errorf("the second instruction does not forbid the leading sentence: %s", second)
	}
	// The last one is maximally explicit and names the next action shape.
	for _, want := range []string{"EMIT THE TOOL CALL NOW", "NO PROSE BEFORE IT"} {
		if !strings.Contains(third, want) {
			t.Errorf("the final instruction does not say %q: %s", want, third)
		}
	}
	// Every attempt still names the declared tools, and still leaves the
	// model the way out.
	for attempt, instruction := range map[int]string{1: first, 2: second, 3: third} {
		if !strings.Contains(instruction, "read_file") {
			t.Errorf("attempt %d does not name the declared tool: %s", attempt, instruction)
		}
		if !strings.Contains(instruction, "plain text") {
			t.Errorf("attempt %d does not leave the model the way out: %s", attempt, instruction)
		}
	}
}

// The empty answer keeps its own words on every attempt.
//
// The instruction for a promise describes a reply the model made; the
// instruction for an empty answer describes the absence of one. Escalating
// the wording must not mix the two up.
func TestLebrelEmptyInstructionStaysEmptyOnEveryAttempt(t *testing.T) {
	tools := lebrelNarrationBudgetTool()
	for attempt := 1; attempt <= lebrelMaxReprompts; attempt++ {
		instruction := lebrelRepromptInstructionFor(tools, true, attempt)
		if !strings.Contains(instruction, "empty") {
			t.Errorf("attempt %d does not say the reply was empty: %s", attempt, instruction)
		}
		if strings.Contains(instruction, "only a promise") {
			t.Errorf("attempt %d calls an empty reply a promise: %s", attempt, instruction)
		}
	}
}

// The exhaustion reaches the log, so it is visible in ops.
//
// The metric is the graph; the log line is what an operator sees when they
// look at the console after a session dies.
func TestLebrelNarrationExhaustionIsLogged(t *testing.T) {
	tools := lebrelNarrationBudgetTool()
	messages := []lebrel.Message{{Role: "user", Content: "analyze the repository"}}

	run := func([]lebrel.Message) (*lebrelNativeChat, error) {
		return &lebrelNativeChat{text: "I'll begin by exploring the codebase."}, nil
	}

	entries := lebrelCaptureConsole(t, func() {
		if _, err := lebrelRunWithReprompt(context.Background(), run, messages, tools); err != nil {
			t.Fatalf("lebrelRunWithReprompt() error = %v", err)
		}
	})
	joined := strings.Join(entries, "\n")
	if !strings.Contains(joined, "exhausted") {
		t.Errorf("the exhaustion was not logged: %s", joined)
	}
}

// A reprompt that CANNOT RUN is a different failure from an exhausted
// budget.
//
// The pool ran out of turns, or the request's first-byte budget was gone:
// the lane never got to ask again. An operator needs to tell that apart from
// "the model narrated on every attempt", because the first is a capacity
// problem and the second is a model problem.
func TestLebrelNarrationRepromptThatCannotRunIsCountedAsFailed(t *testing.T) {
	tools := lebrelNarrationBudgetTool()
	messages := []lebrel.Message{{Role: "user", Content: "analyze the repository"}}

	turns := 0
	run := func([]lebrel.Message) (*lebrelNativeChat, error) {
		turns++
		if turns == 1 {
			return &lebrelNativeChat{text: lebrelProductionNarration}, nil
		}
		return nil, lebrel.ErrAccountExhausted
	}

	failedBefore := lebrelNarrationCount(t, observ.ToolNarrationFailed)
	exhaustedBefore := lebrelNarrationCount(t, observ.ToolNarrationExhausted)

	chat, err := lebrelRunWithReprompt(context.Background(), run, messages, tools)
	if err != nil {
		t.Fatalf("lebrelRunWithReprompt() error = %v", err)
	}
	if chat.text == "" {
		t.Error("the client got no answer")
	}
	if got := lebrelNarrationCount(t, observ.ToolNarrationFailed) - failedBefore; got != 1 {
		t.Errorf("failed moved by %v, want 1 — the reprompt could not run", got)
	}
	if got := lebrelNarrationCount(t, observ.ToolNarrationExhausted) - exhaustedBefore; got != 0 {
		t.Errorf("exhausted moved by %v, want 0 — the budget was never exhausted, the reprompt could not run", got)
	}
}

// The exhaustion reaches the metric, so it is visible on a graph.
//
// The metric is what an operator alerts on: a lane whose reprompts stopped
// working shows up as a rising exhausted counter.
func TestLebrelNarrationExhaustionIsCounted(t *testing.T) {
	tools := lebrelNarrationBudgetTool()
	messages := []lebrel.Message{{Role: "user", Content: "analyze the repository"}}

	run := func([]lebrel.Message) (*lebrelNativeChat, error) {
		return &lebrelNativeChat{text: "I'll begin by exploring the codebase."}, nil
	}

	before := lebrelNarrationCount(t, observ.ToolNarrationExhausted)
	if _, err := lebrelRunWithReprompt(context.Background(), run, messages, tools); err != nil {
		t.Fatalf("lebrelRunWithReprompt() error = %v", err)
	}
	after := lebrelNarrationCount(t, observ.ToolNarrationExhausted)
	if after <= before {
		t.Errorf("the exhaustion was not counted: the counter went from %v to %v", before, after)
	}
}

// The outcomes PARTITION the narration events.
//
// A turn that narrated is counted once as narrated, and then exactly once as
// recovered, exhausted or failed. So the three can be read as a funnel: how
// many narrations happened, and how many of them the lane turned back into a
// call.
func TestLebrelNarrationOutcomesPartitionTheEvents(t *testing.T) {
	tools := lebrelNarrationBudgetTool()
	messages := []lebrel.Message{{Role: "user", Content: "analyze the repository"}}

	// One turn that is recovered: the first answer narrates, the retry
	// carries the call.
	turns := 0
	recovered := func([]lebrel.Message) (*lebrelNativeChat, error) {
		turns++
		if turns == 1 {
			return &lebrelNativeChat{text: lebrelProductionNarration}, nil
		}
		return &lebrelNativeChat{text: `{"name":"read_file","arguments":{"path":"main.go"}}`}, nil
	}
	// One turn that exhausts the budget.
	exhausted := func([]lebrel.Message) (*lebrelNativeChat, error) {
		return &lebrelNativeChat{text: "I'll begin by exploring the codebase."}, nil
	}

	narratedBefore := lebrelNarrationCount(t, observ.ToolNarrationNarrated)
	recoveredBefore := lebrelNarrationCount(t, observ.ToolNarrationRecovered)
	exhaustedBefore := lebrelNarrationCount(t, observ.ToolNarrationExhausted)
	failedBefore := lebrelNarrationCount(t, observ.ToolNarrationFailed)

	if _, err := lebrelRunWithReprompt(context.Background(), recovered, messages, tools); err != nil {
		t.Fatalf("lebrelRunWithReprompt() error = %v", err)
	}
	if _, err := lebrelRunWithReprompt(context.Background(), exhausted, messages, tools); err != nil {
		t.Fatalf("lebrelRunWithReprompt() error = %v", err)
	}

	if got := lebrelNarrationCount(t, observ.ToolNarrationNarrated) - narratedBefore; got != 2 {
		t.Errorf("narrated moved by %v, want 2 — one per narration event", got)
	}
	if got := lebrelNarrationCount(t, observ.ToolNarrationRecovered) - recoveredBefore; got != 1 {
		t.Errorf("recovered moved by %v, want 1", got)
	}
	if got := lebrelNarrationCount(t, observ.ToolNarrationExhausted) - exhaustedBefore; got != 1 {
		t.Errorf("exhausted moved by %v, want 1", got)
	}
	if got := lebrelNarrationCount(t, observ.ToolNarrationFailed) - failedBefore; got != 0 {
		t.Errorf("failed moved by %v, want 0 — neither turn failed to run", got)
	}
}

// The exhausted turn, end to end, over the real encrypted protocol.
//
// The unit tests above pin the decision with a stub. This one pins the thing
// that decides whether the fix works: the lane has to reach the upstream
// three more times, over the encrypted protocol, and the prose the client
// ends up with has to be the model's own.
func TestLebrelNarrationExhaustionReachesTheClient(t *testing.T) {
	const connID = "lebrel-narration-exhaustion"
	defer ForgetLebrelPool(connID)

	up := newLebrelFakeUpstream(t, lebrelProductionNarration)
	lebrelFakeServer(t, up)

	recorder := httptest.NewRecorder()
	if err := ForwardLebrel(recorder, lebrelFakeExecutorRequest(connID, true, nil)); err != nil {
		t.Fatalf("ForwardLebrel() error = %v", err)
	}
	if got := up.turnCount(); got != 1+lebrelMaxReprompts {
		t.Fatalf("upstream turns = %d, want %d", got, 1+lebrelMaxReprompts)
	}
	body := recorder.Body.String()
	if strings.Contains(body, "tool_calls") {
		t.Errorf("a call was forced out of a model that will not make one: %s", body)
	}
	if !strings.Contains(body, "I'll start by mapping the repo structure") {
		t.Errorf("the client got no prose: %s", body)
	}
}

// The retry carries the ESCALATED instruction.
//
// The model has to see the difference between the attempts, or the second
// turn is the first turn again.
func TestLebrelRetryCarriesTheEscalatedInstruction(t *testing.T) {
	const connID = "lebrel-narration-escalation"
	defer ForgetLebrelPool(connID)

	up := newLebrelFakeUpstream(t, lebrelProductionNarration)
	lebrelFakeServer(t, up)

	recorder := httptest.NewRecorder()
	if err := ForwardLebrel(recorder, lebrelFakeExecutorRequest(connID, true, nil)); err != nil {
		t.Fatalf("ForwardLebrel() error = %v", err)
	}
	if up.turnCount() != 1+lebrelMaxReprompts {
		t.Fatalf("upstream turns = %d, want %d", up.turnCount(), 1+lebrelMaxReprompts)
	}
	// The last turn carries the maximally explicit instruction. The requests
	// are indexed from the answer, so the final retry is the last of them.
	final := up.requestAt(t, up.turnCount()-1)
	if !strings.Contains(final, "NO PROSE BEFORE IT") {
		t.Errorf("the final retry does not carry the escalated instruction: %s", final)
	}
}

// A tool_choice of "none" is untouched by the wider budget.
//
// The client asked for no call, so the lane spends exactly one turn and
// hands back what it got. The empty-answer retry shares the budget logic,
// and this is the one case where the budget must not be touched at all.
func TestLebrelToolChoiceNoneStillSpendsOneTurn(t *testing.T) {
	const connID = "lebrel-narration-none-budget"
	defer ForgetLebrelPool(connID)

	up := newLebrelFakeUpstream(t, lebrelProductionNarration)
	lebrelFakeServer(t, up)

	req := lebrelFakeExecutorRequest(connID, true, nil)
	req.Body = lebrelGapRequest("none")
	recorder := httptest.NewRecorder()
	if err := ForwardLebrel(recorder, req); err != nil {
		t.Fatalf("ForwardLebrel() error = %v", err)
	}
	if got := up.turnCount(); got != 1 {
		t.Fatalf("upstream turns = %d, want 1 — tool_choice none must not spend a second turn", got)
	}
	if strings.Contains(recorder.Body.String(), "tool_calls") {
		t.Errorf("a call was forced despite tool_choice none: %s", recorder.Body.String())
	}
}

// The empty-answer retry shares the budget.
//
// The two failures are told apart to the model, and they share the ladder:
// an empty answer that stays empty for three attempts ends the same way a
// narration does.
func TestLebrelEmptyAnswerSharesTheRepromptBudget(t *testing.T) {
	tools := lebrelNarrationBudgetTool()
	messages := []lebrel.Message{{Role: "user", Content: "analyze the repository"}}

	turns := 0
	run := func([]lebrel.Message) (*lebrelNativeChat, error) {
		turns++
		if turns == 1 {
			return &lebrelNativeChat{text: ""}, nil
		}
		return &lebrelNativeChat{text: `{"name":"read_file","arguments":{"path":"main.go"}}`}, nil
	}

	chat, err := lebrelRunWithReprompt(context.Background(), run, messages, tools)
	if err != nil {
		t.Fatalf("lebrelRunWithReprompt() error = %v", err)
	}
	if turns != 2 {
		t.Fatalf("upstream turns = %d, want 2 — the empty answer and one retry", turns)
	}
	_, calls := lebrelToolCalls(chat.text, tools)
	if len(calls) != 1 {
		t.Fatalf("calls = %d, want 1 — the empty answer's retry carries the call", len(calls))
	}
}

// The budget is documented as a bound, and it is the number the code uses.
//
// The bound is a COST bound: every reprompt is a real upstream turn charged
// against the account's daily allowance. So the number is pinned here, so a
// future change to it is a deliberate act and not an accident.
func TestLebrelMaxRepromptsIsThree(t *testing.T) {
	if lebrelMaxReprompts != 3 {
		t.Errorf("lebrelMaxReprompts = %d, want 3 — the documented bound", lebrelMaxReprompts)
	}
}

// The reprompt message keeps the conversation.
//
// The model has to be able to see what it promised to do, and the tool result
// the client sent has to still be there.
func TestLebrelRepromptKeepsTheConversation(t *testing.T) {
	tools := lebrelNarrationBudgetTool()
	messages := []lebrel.Message{
		{Role: "user", Content: "analyze the repository"},
		{Role: "user", Content: "Tool result (read_file) package main"},
	}

	var seen [][]lebrel.Message
	run := func(turn []lebrel.Message) (*lebrelNativeChat, error) {
		seen = append(seen, turn)
		if len(seen) == 1 {
			return &lebrelNativeChat{text: lebrelProductionNarration}, nil
		}
		return &lebrelNativeChat{text: `{"name":"read_file","arguments":{"path":"main.go"}}`}, nil
	}

	if _, err := lebrelRunWithReprompt(context.Background(), run, messages, tools); err != nil {
		t.Fatalf("lebrelRunWithReprompt() error = %v", err)
	}
	retry := seen[1]
	for i, message := range messages {
		if retry[i].Content != message.Content {
			t.Errorf("the retry dropped message %d: %q", i, retry[i].Content)
		}
	}
	if len(retry) != len(messages)+1 {
		t.Errorf("the retry carries %d messages, want %d", len(retry), len(messages)+1)
	}
}
