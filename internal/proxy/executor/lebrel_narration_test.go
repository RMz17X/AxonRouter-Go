package executor

import (
	"context"
	"errors"
	"strings"
	"testing"

	"axonrouter/proxy/internal/lebrel"
)

// The narration-only answer.
//
// An agentic client declares tools and waits for a call. A model that
// answers with prose — "I'll start by orienting myself in the repository" —
// ends the client's turn: the reply reads as the final answer, the agent
// stops, and the session is over after one sentence.
//
// The production observation that started this (2026-12-12): an agent session
// on the lebrel native lane (deepseek-v4.1-flash-uncensored) ended after one
// narration sentence, with zero tool calls, even though the prompt already
// forbade narration alone. The huge agentic system prompt dilutes the rule,
// so the lane has to check the answer itself.

// lebrelTestTool builds one declared tool.
func lebrelTestTool(name string) deepSeekToolSpec {
	var spec deepSeekToolSpec
	spec.Type = "function"
	spec.Function.Name = name
	spec.Function.Description = "read a file"
	spec.Function.Parameters = []byte(`{"type":"object","properties":{"path":{"type":"string"}}}`)
	return spec
}

// The instruction the retry carries must name the tools the client declared.
//
// A model asked to call "a tool" picks a name, and a name the client never
// declared is discarded by the extractor — so the retry would spend a turn
// and produce nothing. The instruction also has to say the reply IS the call,
// because what went wrong is that the reply was a promise instead of the
// action.
func TestLebrelRepromptInstructionNamesTheDeclaredTools(t *testing.T) {
	instruction := lebrelRepromptInstruction([]deepSeekToolSpec{
		lebrelTestTool("read_file"),
		lebrelTestTool("run_command"),
	})
	for _, want := range []string{"read_file", "run_command", "arguments", "JSON object"} {
		if !strings.Contains(instruction, want) {
			t.Errorf("the instruction does not mention %q: %s", want, instruction)
		}
	}
}

// A narration-only answer is reprompted once, and the retry's calls are what
// the client gets.
func TestLebrelNarrationOnlyTriggersOneRetryAndReturnsTheCalls(t *testing.T) {
	tools := []deepSeekToolSpec{lebrelTestTool("read_file")}
	messages := []lebrel.Message{{Role: "user", Content: "read the entry point"}}

	var seen [][]lebrel.Message
	run := func(turn []lebrel.Message) (*lebrelNativeChat, error) {
		seen = append(seen, turn)
		if len(seen) == 1 {
			return &lebrelNativeChat{text: "I'll start by orienting myself in the repository."}, nil
		}
		return &lebrelNativeChat{text: `{"name":"read_file","arguments":{"path":"main.go"}}`}, nil
	}

	chat, err := lebrelRunWithReprompt(context.Background(), run, messages, tools)
	if err != nil {
		t.Fatalf("lebrelRunWithReprompt() error = %v", err)
	}
	if len(seen) != 2 {
		t.Fatalf("upstream turns = %d, want 2 (the answer and one retry)", len(seen))
	}
	_, calls := lebrelToolCalls(chat.text, tools)
	if len(calls) != 1 {
		t.Fatalf("calls = %d, want 1 — the retry's call is what the client gets", len(calls))
	}
	if calls[0]["function"].(map[string]any)["name"] != "read_file" {
		t.Errorf("call = %v, want the read_file call", calls[0])
	}
	// The retry carries the same conversation plus the instruction: the
	// model has to be able to see what it promised to do.
	retry := seen[1]
	if len(retry) != len(messages)+1 {
		t.Fatalf("the retry carries %d messages, want %d", len(retry), len(messages)+1)
	}
	if retry[0].Content != messages[0].Content {
		t.Errorf("the retry dropped the conversation: %v", retry[0])
	}
	if !strings.Contains(retry[len(retry)-1].Content, "read_file") {
		t.Errorf("the retry instruction names no tool: %s", retry[len(retry)-1].Content)
	}
}

// A genuinely final answer is not reprompted.
//
// The request declared tools, and the model answered in plain text — that is
// the model's right: the answer needs no tool data. A retry here would spend
// a second turn of the account's daily allowance to push the model into a
// call the request never needed.
func TestLebrelFinalAnswerWithToolsIsNotRetried(t *testing.T) {
	tools := []deepSeekToolSpec{lebrelTestTool("read_file")}
	messages := []lebrel.Message{{Role: "user", Content: "what is 2 + 2?"}}

	calls := 0
	run := func([]lebrel.Message) (*lebrelNativeChat, error) {
		calls++
		return &lebrelNativeChat{text: "The answer is 4. The router adds the two integers and returns the sum."}, nil
	}

	chat, err := lebrelRunWithReprompt(context.Background(), run, messages, tools)
	if err != nil {
		t.Fatalf("lebrelRunWithReprompt() error = %v", err)
	}
	if calls != 1 {
		t.Fatalf("upstream turns = %d, want 1 — a final answer is not reprompted", calls)
	}
	if !strings.Contains(chat.text, "The answer is 4") {
		t.Errorf("the answer changed: %q", chat.text)
	}
}

// A retry that narrates again costs the client nothing.
//
// The second turn of the allowance buys nothing, so the ORIGINAL answer is
// what the client gets.
//
// The budget is three reprompts, so a model that narrates on every attempt
// spends four turns in all: the answer and three retries.
func TestLebrelNarrationRetryThatNarratesAgainReturnsTheOriginal(t *testing.T) {
	tools := []deepSeekToolSpec{lebrelTestTool("read_file")}
	messages := []lebrel.Message{{Role: "user", Content: "read the entry point"}}

	turns := 0
	run := func([]lebrel.Message) (*lebrelNativeChat, error) {
		turns++
		return &lebrelNativeChat{text: "Let me check the repository structure first."}, nil
	}

	chat, err := lebrelRunWithReprompt(context.Background(), run, messages, tools)
	if err != nil {
		t.Fatalf("lebrelRunWithReprompt() error = %v", err)
	}
	if turns != 1+lebrelMaxReprompts {
		t.Fatalf("upstream turns = %d, want %d — the answer and the whole reprompt budget", turns, 1+lebrelMaxReprompts)
	}
	if chat.text != "Let me check the repository structure first." {
		t.Errorf("the answer = %q, want the original one", chat.text)
	}
}

// A request without tools never retries.
//
// There is nothing to promise and nothing to call: an ordinary chat turn
// must not spend a second turn of the account's daily allowance.
func TestLebrelRequestWithoutToolsNeverRetries(t *testing.T) {
	messages := []lebrel.Message{{Role: "user", Content: "hello"}}

	turns := 0
	run := func([]lebrel.Message) (*lebrelNativeChat, error) {
		turns++
		return &lebrelNativeChat{text: "I'll start by orienting myself in the repository."}, nil
	}

	chat, err := lebrelRunWithReprompt(context.Background(), run, messages, nil)
	if err != nil {
		t.Fatalf("lebrelRunWithReprompt() error = %v", err)
	}
	if turns != 1 {
		t.Fatalf("upstream turns = %d, want 1 — a request without tools never retries", turns)
	}
	if chat.text == "" {
		t.Error("the answer was lost")
	}
}

// An answer that already carries a call is never reprompted.
func TestLebrelAnswerWithACallIsNotRetried(t *testing.T) {
	tools := []deepSeekToolSpec{lebrelTestTool("read_file")}
	messages := []lebrel.Message{{Role: "user", Content: "read the entry point"}}

	turns := 0
	run := func([]lebrel.Message) (*lebrelNativeChat, error) {
		turns++
		return &lebrelNativeChat{text: `{"name":"read_file","arguments":{"path":"main.go"}}`}, nil
	}

	if _, err := lebrelRunWithReprompt(context.Background(), run, messages, tools); err != nil {
		t.Fatalf("lebrelRunWithReprompt() error = %v", err)
	}
	if turns != 1 {
		t.Fatalf("upstream turns = %d, want 1 — an answer with a call is not reprompted", turns)
	}
}

// A retry that FAILS costs the client nothing either.
//
// The pool may be out of turns by the time the retry runs. The original
// answer is still an answer, and returning it is better than turning a
// finished turn into a 502.
func TestLebrelNarrationRetryFailureReturnsTheOriginal(t *testing.T) {
	tools := []deepSeekToolSpec{lebrelTestTool("read_file")}
	messages := []lebrel.Message{{Role: "user", Content: "read the entry point"}}

	turns := 0
	run := func([]lebrel.Message) (*lebrelNativeChat, error) {
		turns++
		if turns == 1 {
			return &lebrelNativeChat{text: "I'll start by orienting myself in the repository."}, nil
		}
		return nil, lebrel.ErrAccountExhausted
	}

	chat, err := lebrelRunWithReprompt(context.Background(), run, messages, tools)
	if err != nil {
		t.Fatalf("lebrelRunWithReprompt() error = %v, want the original answer", err)
	}
	if chat.text != "I'll start by orienting myself in the repository." {
		t.Errorf("the answer = %q, want the original one", chat.text)
	}
}

// A failure on the FIRST turn is still a failure.
//
// The retry exists for a narration, not for an upstream error, so an error
// is reported as it was.
func TestLebrelFirstTurnFailureIsReported(t *testing.T) {
	tools := []deepSeekToolSpec{lebrelTestTool("read_file")}
	messages := []lebrel.Message{{Role: "user", Content: "read the entry point"}}

	turns := 0
	run := func([]lebrel.Message) (*lebrelNativeChat, error) {
		turns++
		return nil, lebrel.ErrAccountExhausted
	}

	if _, err := lebrelRunWithReprompt(context.Background(), run, messages, tools); !errors.Is(err, lebrel.ErrAccountExhausted) {
		t.Fatalf("lebrelRunWithReprompt() error = %v, want ErrAccountExhausted", err)
	}
	if turns != 1 {
		t.Fatalf("upstream turns = %d, want 1 — a failed first turn is not retried", turns)
	}
}

// A retry that cannot run costs the client nothing.
//
// The pool meters 20 turns per account per day, so the retry can find the
// pool empty: the first turn spent the last turn of the last account. The
// original answer is still an answer, and returning it is better than
// turning a finished turn into a 502.
func TestLebrelNarrationRetryOnAnEmptyPoolReturnsTheOriginal(t *testing.T) {
	tools := []deepSeekToolSpec{lebrelTestTool("read_file")}
	messages := []lebrel.Message{{Role: "user", Content: "read the entry point"}}

	turns := 0
	run := func([]lebrel.Message) (*lebrelNativeChat, error) {
		turns++
		if turns == 1 {
			return &lebrelNativeChat{text: "I'll start by orienting myself in the repository."}, nil
		}
		return nil, lebrel.ErrAccountExhausted
	}

	chat, err := lebrelRunWithReprompt(context.Background(), run, messages, tools)
	if err != nil {
		t.Fatalf("lebrelRunWithReprompt() error = %v, want the original answer", err)
	}
	if chat == nil || chat.text == "" {
		t.Fatal("the client got no answer")
	}
	if turns != 2 {
		t.Fatalf("upstream turns = %d, want 2", turns)
	}
}
