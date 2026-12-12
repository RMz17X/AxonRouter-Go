package executor

import (
	"context"
	"testing"
	"time"

	"axonrouter/proxy/internal/lebrel"
	"axonrouter/proxy/internal/proxy"
)

// The retry must not start against an expired first-byte budget.
//
// The two turns are sequential. A narration that arrived at the end of the
// budget window leaves nothing to wait for, and a retry started then would
// fail immediately — turning a turn that had already produced an answer into
// a timeout. The original answer is what the client gets.
func TestLebrelNarrationRetrySkippedWhenTheBudgetIsGone(t *testing.T) {
	tools := []deepSeekToolSpec{lebrelTestTool("read_file")}
	messages := []lebrel.Message{{Role: "user", Content: "read the entry point"}}

	turns := 0
	run := func([]lebrel.Message) (*lebrelNativeChat, error) {
		turns++
		if turns == 1 {
			return &lebrelNativeChat{text: "I'll start by orienting myself in the repository."}, nil
		}
		return &lebrelNativeChat{text: `{"name":"read_file","arguments":{"path":"main.go"}}`}, nil
	}

	// A budget that ran out a minute ago.
	ctx := proxy.WithFirstByteDeadlineAt(context.Background(), time.Now().Add(-time.Minute))

	chat, err := lebrelRunWithReprompt(ctx, run, messages, tools)
	if err != nil {
		t.Fatalf("lebrelRunWithReprompt() error = %v", err)
	}
	if turns != 1 {
		t.Fatalf("upstream turns = %d, want 1 — the retry must not start against an expired budget", turns)
	}
	if chat.text == "" {
		t.Error("the client got no answer")
	}
}

// A budget that is still alive lets the retry run.
func TestLebrelNarrationRetryRunsWhileTheBudgetIsAlive(t *testing.T) {
	tools := []deepSeekToolSpec{lebrelTestTool("read_file")}
	messages := []lebrel.Message{{Role: "user", Content: "read the entry point"}}

	turns := 0
	run := func([]lebrel.Message) (*lebrelNativeChat, error) {
		turns++
		if turns == 1 {
			return &lebrelNativeChat{text: "I'll start by orienting myself in the repository."}, nil
		}
		return &lebrelNativeChat{text: `{"name":"read_file","arguments":{"path":"main.go"}}`}, nil
	}

	ctx := proxy.WithFirstByteDeadlineAt(context.Background(), time.Now().Add(time.Minute))
	if _, err := lebrelRunWithReprompt(ctx, run, messages, tools); err != nil {
		t.Fatalf("lebrelRunWithReprompt() error = %v", err)
	}
	if turns != 2 {
		t.Fatalf("upstream turns = %d, want 2 — a live budget must not stop the retry", turns)
	}
}

// A request with no budget at all is not stopped by the check.
//
// The deadline is opt-in, and a lane that ran without one must still work.
func TestLebrelNarrationRetryRunsWithoutABudget(t *testing.T) {
	tools := []deepSeekToolSpec{lebrelTestTool("read_file")}
	messages := []lebrel.Message{{Role: "user", Content: "read the entry point"}}

	turns := 0
	run := func([]lebrel.Message) (*lebrelNativeChat, error) {
		turns++
		if turns == 1 {
			return &lebrelNativeChat{text: "I'll start by orienting myself in the repository."}, nil
		}
		return &lebrelNativeChat{text: `{"name":"read_file","arguments":{"path":"main.go"}}`}, nil
	}

	if _, err := lebrelRunWithReprompt(context.Background(), run, messages, tools); err != nil {
		t.Fatalf("lebrelRunWithReprompt() error = %v", err)
	}
	if turns != 2 {
		t.Fatalf("upstream turns = %d, want 2 — no budget means no reason to stop", turns)
	}
}
