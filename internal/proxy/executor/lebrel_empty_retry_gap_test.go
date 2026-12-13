package executor

import (
	"context"
	"strings"
	"testing"

	"axonrouter/proxy/internal/lebrel"
)

// The three gaps the narration retry (PR #105) left.
//
// 1. tool_choice "none" was not honoured: the retry fired even when the
//    client had asked for NO tool call, spending a second turn of the
//    account's twenty daily turns and then handing the client a call it
//    explicitly refused.
// 2. A retry that answered in PLAIN TEXT was thrown away. The first answer
//    was empty, the retry carried real content and no call, and the client
//    still got the empty stop — the very failure the retry exists to fix.
// 3. The empty answer was told to the model as a promise. The upstream
//    sometimes answers with nothing at all, and "your previous reply was
//    only a promise" about a reply that was never made reads as a non
//    sequitur.
//
// The lanes' shared rule is the one the gemini-web lane already follows: a
// client that declared tools with tool_choice "none" wanted the
// declarations ignored, so no call is recovered and none is demanded
// (geminiWebToolChoice).

// lebrelGapTool builds one declared tool.
func lebrelGapTool() []deepSeekToolSpec {
	return []deepSeekToolSpec{lebrelTestTool("read_file")}
}

// (1) tool_choice "none" forbids the retry.
//
// The client asked for no call. The retry spends a turn of the allowance and
// pushes the model into a call the client did not want.
func TestLebrelToolChoiceNoneForbidsTheRetry(t *testing.T) {
	tools := lebrelGapTool()
	messages := []lebrel.Message{{Role: "user", Content: "read the entry point"}}
	turns := 0
	run := func([]lebrel.Message) (*lebrelNativeChat, error) {
		turns++
		return &lebrelNativeChat{text: ""}, nil
	}
	chat, err := lebrelRunWithRepromptAllowed(context.Background(), run, messages, tools, lebrelRepromptConfig{allowsCall: false})
	if err != nil {
		t.Fatalf("lebrelRunWithRepromptAllowed() error = %v", err)
	}
	if turns != 1 {
		t.Fatalf("upstream turns = %d, want 1 — tool_choice none must not spend a second turn", turns)
	}
	if chat.text != "" {
		t.Errorf("the answer changed: %q", chat.text)
	}
}

// (2) A retry that answers in plain text is the answer the client gets.
//
// The client asked with tool_choice "auto", the first turn produced nothing,
// and the retry answered. That answer is worth more than the empty stop the
// first turn produced.
func TestLebrelRetryThatAnswersInProseIsKept(t *testing.T) {
	tools := lebrelGapTool()
	messages := []lebrel.Message{{Role: "user", Content: "read the entry point"}}
	turns := 0
	run := func([]lebrel.Message) (*lebrelNativeChat, error) {
		turns++
		if turns == 1 {
			return &lebrelNativeChat{text: ""}, nil
		}
		return &lebrelNativeChat{text: "The entry point is cmd/axonrouter/main.go."}, nil
	}
	chat, err := lebrelRunWithRepromptAllowed(context.Background(), run, messages, tools, lebrelRepromptConfig{allowsCall: true})
	if err != nil {
		t.Fatalf("lebrelRunWithRepromptAllowed() error = %v", err)
	}
	if turns != 2 {
		t.Fatalf("upstream turns = %d, want 2", turns)
	}
	if !strings.Contains(chat.text, "cmd/axonrouter/main.go") {
		t.Errorf("the client did not get the retry's answer: %q", chat.text)
	}
}

// A retry that PROMISES again is not an answer, but it is not an EMPTY
// answer either.
//
// The first answer was empty, so the client had nothing at all. The retries
// narrated, and the LAST prose is what the client gets: an empty stop is the
// worst thing the lane can hand back, because the agentic client reads it as
// "the model finished" and the session ends with nothing to show.
//
// The budget is three reprompts, so the model narrated on every attempt.
func TestLebrelRetryThatPromisesAgainEmitsTheLastProse(t *testing.T) {
	tools := lebrelGapTool()
	messages := []lebrel.Message{{Role: "user", Content: "read the entry point"}}
	turns := 0
	run := func([]lebrel.Message) (*lebrelNativeChat, error) {
		turns++
		if turns == 1 {
			return &lebrelNativeChat{text: ""}, nil
		}
		return &lebrelNativeChat{text: "I'll start by mapping the repository."}, nil
	}
	chat, err := lebrelRunWithRepromptAllowed(context.Background(), run, messages, tools, lebrelRepromptConfig{allowsCall: true})
	if err != nil {
		t.Fatalf("lebrelRunWithRepromptAllowed() error = %v", err)
	}
	if turns != 1+lebrelMaxReprompts {
		t.Fatalf("upstream turns = %d, want %d", turns, 1+lebrelMaxReprompts)
	}
	if chat.text == "" {
		t.Error("the client got an empty answer — the last prose must be emitted instead")
	}
	if chat.text != "I'll start by mapping the repository." {
		t.Errorf("the answer = %q, want the last prose the model produced", chat.text)
	}
}

// (3) The empty answer is told to the model as an empty answer.
//
// The instruction for a promise describes a reply the model made. The
// instruction for an empty answer describes the absence of one, and the model
// has to be able to read it.
func TestLebrelEmptyAnswerGetsItsOwnInstruction(t *testing.T) {
	tools := lebrelGapTool()
	empty := lebrelEmptyRepromptInstruction(tools)
	narration := lebrelRepromptInstruction(tools)
	if !strings.Contains(empty, "empty") {
		t.Errorf("the empty-answer instruction does not say the reply was empty: %s", empty)
	}
	if strings.Contains(empty, "only a promise") {
		t.Errorf("the empty-answer instruction calls an empty reply a promise: %s", empty)
	}
	if !strings.Contains(narration, "only a promise") {
		t.Errorf("the narration instruction lost its wording: %s", narration)
	}
}

// The retry that follows an empty answer carries the EMPTY instruction.
//
// The two failures are told apart to the model, so the instruction that
// reaches the upstream has to be the right one.
func TestLebrelEmptyAnswerIsRepromptedWithTheEmptyInstruction(t *testing.T) {
	tools := lebrelGapTool()
	messages := []lebrel.Message{{Role: "user", Content: "read the entry point"}}
	var seen [][]lebrel.Message
	run := func(turn []lebrel.Message) (*lebrelNativeChat, error) {
		seen = append(seen, turn)
		if len(seen) == 1 {
			return &lebrelNativeChat{text: ""}, nil
		}
		return &lebrelNativeChat{text: `{"name":"read_file","arguments":{"path":"main.go"}}`}, nil
	}
	if _, err := lebrelRunWithRepromptAllowed(context.Background(), run, messages, tools, lebrelRepromptConfig{allowsCall: true}); err != nil {
		t.Fatalf("lebrelRunWithRepromptAllowed() error = %v", err)
	}
	if len(seen) != 2 {
		t.Fatalf("upstream turns = %d, want 2", len(seen))
	}
	last := seen[1][len(seen[1])-1].Content
	if !strings.Contains(last, "empty") {
		t.Errorf("the retry after an empty answer does not mention the empty reply: %s", last)
	}
}

// A request with no tools never spends a second turn, whatever the choice.
func TestLebrelNoToolsNeverRetriesEvenWhenTheChoiceForbids(t *testing.T) {
	messages := []lebrel.Message{{Role: "user", Content: "read the entry point"}}
	turns := 0
	run := func([]lebrel.Message) (*lebrelNativeChat, error) {
		turns++
		return &lebrelNativeChat{text: ""}, nil
	}
	if _, err := lebrelRunWithRepromptAllowed(context.Background(), run, messages, nil, lebrelRepromptConfig{allowsCall: false}); err != nil {
		t.Fatalf("lebrelRunWithRepromptAllowed() error = %v", err)
	}
	if turns != 1 {
		t.Fatalf("upstream turns = %d, want 1", turns)
	}
}

// The tool_choice reading itself.
//
// Only "none" forbids a call. Every other spelling — "auto", "required", a
// named function, and anything the gateway does not recognise — permits one:
// an unknown choice is not a reason to refuse the request, and it is not a
// reason to withhold a retry either.
func TestToolChoiceAllowsCall(t *testing.T) {
	tests := []struct {
		name string
		body string
		want bool
	}{
		{name: "no tool_choice at all", body: `{"model":"m"}`, want: true},
		{name: "auto", body: `{"model":"m","tool_choice":"auto"}`, want: true},
		{name: "required", body: `{"model":"m","tool_choice":"required"}`, want: true},
		{name: "none", body: `{"model":"m","tool_choice":"none"}`, want: false},
		{name: "None in capitals", body: `{"model":"m","tool_choice":"None"}`, want: false},
		{name: "none padded", body: `{"model":"m","tool_choice":" none "}`, want: false},
		{name: "a named function", body: `{"model":"m","tool_choice":{"type":"function","function":{"name":"read_file"}}}`, want: true},
		{name: "a named function, none type", body: `{"model":"m","tool_choice":{"type":"none"}}`, want: false},
		{name: "an unknown choice", body: `{"model":"m","tool_choice":"whatever"}`, want: true},
		{name: "an unreadable body", body: `{not json`, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := toolChoiceAllowsCall([]byte(tt.body)); got != tt.want {
				t.Errorf("toolChoiceAllowsCall(%s) = %v, want %v", tt.body, got, tt.want)
			}
		})
	}
}

// The lane reads the choice off the CLIENT's body, not off the upstream's.
func TestLebrelToolChoiceIsReadOffTheRequestBody(t *testing.T) {
	tools := lebrelGapTool()
	messages := []lebrel.Message{{Role: "user", Content: "read the entry point"}}
	turns := 0
	run := func([]lebrel.Message) (*lebrelNativeChat, error) {
		turns++
		return &lebrelNativeChat{text: ""}, nil
	}
	body := []byte(`{"model":"lebrel/deepseek-v4.1-flash-uncensored","tool_choice":"none"}`)
	if _, err := lebrelRunWithRepromptAllowed(context.Background(), run, messages, tools, lebrelRepromptConfig{allowsCall: toolChoiceAllowsCall(body)}); err != nil {
		t.Fatalf("lebrelRunWithRepromptAllowed() error = %v", err)
	}
	if turns != 1 {
		t.Fatalf("upstream turns = %d, want 1", turns)
	}
}
