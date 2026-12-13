package executor

import (
	"context"
	"strings"
	"testing"
	"time"

	"axonrouter/proxy/internal/lebrel"
	"axonrouter/proxy/internal/observ"
	"axonrouter/proxy/internal/proxy"
)

// The cause, pinned.
//
// The production incident of 2026-12-13 (production 1.10.151) died with
// EXIT:0, no final report, and one client-visible narration sentence:
//
//	"I'll start by mapping the real structure and then reading the core
//	 paths (collector routes/storage, worker engine/journal, bridge)."
//
// The detector FIRES on that sentence — that is not in doubt any more, and
// the corpus test below pins it. So the sentence was not handed back
// untouched: the lane tried to reprompt it.
//
// The reprompt did not HAPPEN. The first-byte budget is an ABSOLUTE instant
// fixed at request entry (internal/handlers/chat/first_byte_deadline.go:150),
// and the lebrel native lane is non-streaming upstream: it waits for the
// whole decrypted blob (internal/lebrel/chat.go:97). So a turn that takes
// its time leaves the budget spent, and the check at
// internal/proxy/executor/lebrel_narration.go:230 skips the reprompt:
//
//	the narration reprompt was skipped: the first-byte budget is gone
//
// The client then got the original narration, the metric said "failed" (not
// "exhausted"), and the session died exactly as it would have without the
// reprompt.
//
// This test pins that mechanism: the reprompt is skipped when the budget is
// gone, the outcome is "failed", and the client keeps the narration.
func TestLebrelNarrationRepromptIsSkippedWhenTheFirstByteBudgetIsGone(t *testing.T) {
	tools := lebrelNarrationBudgetTool()
	messages := []lebrel.Message{{Role: "user", Content: "analyze the repository"}}

	// The budget is already gone: the instant is in the past.
	ctx := proxy.WithFirstByteDeadlineAt(context.Background(), time.Now().Add(-time.Second))

	turns := 0
	run := func([]lebrel.Message) (*lebrelNativeChat, error) {
		turns++
		return &lebrelNativeChat{text: "I'll start by mapping the real structure and then reading the core paths."}, nil
	}

	failedBefore := lebrelNarrationCount(t, observ.ToolNarrationFailed)
	exhaustedBefore := lebrelNarrationCount(t, observ.ToolNarrationExhausted)

	chat, err := lebrelRunWithReprompt(ctx, run, messages, tools)
	if err != nil {
		t.Fatalf("lebrelRunWithReprompt() error = %v", err)
	}
	if turns != 1 {
		t.Fatalf("upstream turns = %d, want 1 — the reprompt was skipped", turns)
	}
	if !strings.Contains(chat.text, "I'll start by mapping the real structure") {
		t.Errorf("the client got no prose: %q", chat.text)
	}
	if got := lebrelNarrationCount(t, observ.ToolNarrationFailed) - failedBefore; got != 1 {
		t.Errorf("failed moved by %v, want 1 — the reprompt could not run", got)
	}
	if got := lebrelNarrationCount(t, observ.ToolNarrationExhausted) - exhaustedBefore; got != 0 {
		t.Errorf("exhausted moved by %v, want 0 — the budget was not exhausted, the reprompt could not run", got)
	}
	// The reason says WHICH cause it was. "failed" alone covered three of
	// them, and the operator reading the graph could not tell them apart.
	if got := lebrelNarrationReasonCount(t, observ.ToolNarrationReasonFirstByteBudget); got != 1 {
		t.Errorf("the first_byte_budget reason moved by %v, want 1 — the reason names the cause", got)
	}
}

// The skip is visible in the log.
//
// This is the line an operator reads after a session dies with no final
// report. Before the fix it was one of two nearly identical WARN lines, and
// neither said which of the two reasons applied.
func TestLebrelNarrationBudgetSkipIsLoggedDistinctly(t *testing.T) {
	tools := lebrelNarrationBudgetTool()
	messages := []lebrel.Message{{Role: "user", Content: "analyze the repository"}}

	ctx := proxy.WithFirstByteDeadlineAt(context.Background(), time.Now().Add(-time.Second))
	run := func([]lebrel.Message) (*lebrelNativeChat, error) {
		return &lebrelNativeChat{text: "I'll start by mapping the real structure and then reading the core paths."}, nil
	}

	entries := lebrelCaptureConsole(t, func() {
		if _, err := lebrelRunWithReprompt(ctx, run, messages, tools); err != nil {
			t.Fatalf("lebrelRunWithReprompt() error = %v", err)
		}
	})
	joined := strings.Join(entries, "\n")
	if !strings.Contains(joined, "cannot cover another turn") {
		t.Errorf("the budget skip was not logged: %s", joined)
	}
}
