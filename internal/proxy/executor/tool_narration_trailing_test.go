package executor

import "testing"

// The trailing promise.
//
// The production observation that shaped this (2026-12-13, production
// 1.10.150): a long analysis task on the lebrel native lane
// (deepseek-v4.1-flash-uncensored) ran 701 log lines and many tool calls,
// and then died on
//
//	"The repo is large (~26k lines Go + ~10k lines Python in core paths).
//	 Let me survey the highest-risk areas before reading in depth."
//
// EXIT:0, no final report. The first sentence states a fact about the repo
// and the second one announces a step. The detector of #114 read the FIRST
// sentence, found no promise in it, and classified the whole reply as a
// delivery — so the lane never reprompted, and the client got prose where
// a tool call was expected.
//
// The bug is a POSITIONAL one, and both halves of it are pinned here:
//
//   - the promise in the SECOND sentence is invisible to the rule, because
//     the rule reads the first sentence;
//   - the delivered opener SHIELDS the trailing promise, because the
//     delivery guard and the general rule are both read over the head.
//
// The operative ending decides: a reply that ends with a promise to act is
// a promise, whatever it opened with.

// The exact production sentence.
//
// This is the sentence the client saw, and it is the first thing the fix
// has to catch. It failed on 1.10.150 with the detector of #114 in place.
func TestToolNarrationOnlyCatchesTheTrailingPromise(t *testing.T) {
	prose := "The repo is large (~26k lines Go + ~10k lines Python in core paths). " +
		"Let me survey the highest-risk areas before reading in depth."
	if !toolNarrationOnly(prose) {
		t.Errorf("toolNarrationOnly(%q) = false, want true — the trailing promise must be retried", prose)
	}
}

// "Let me <verb>" and "Let us <verb>" are promise markers.
//
// The frame is a closed set — a model can invent new ways to act, but the
// ways to SAY that one is about to act are these two — so they are named
// rather than inferred from a verb list.
//
// The promise is the operative ending of the reply in each of these, which
// is what the production sentence was: the fact came first, the promise
// last.
func TestToolNarrationOnlyCatchesLetMeAndLetUsAsTheEnding(t *testing.T) {
	promises := []struct {
		name  string
		prose string
	}{
		{
			name:  "let me, after a delivered fact",
			prose: "The repo is large. Let me survey the highest-risk areas before reading in depth.",
		},
		{
			name:  "let us, after a delivered fact",
			prose: "The repo is large. Let us survey the highest-risk areas before reading in depth.",
		},
		{
			name:  "let me, after a delivered fact and a second one",
			prose: "The repo is large. The build passes. Let me survey the highest-risk areas before reading in depth.",
		},
		{
			name:  "let me, after two delivered facts",
			prose: "The repo is large. The build passes. The suite is skipped. Let me survey the highest-risk areas before reading in depth.",
		},
		{
			name:  "let me, with a delivered fact that has a comma",
			prose: "The repo is large, with ~26k lines of Go. Let me survey the highest-risk areas before reading in depth.",
		},
		{
			name:  "let me, with the promise in the third sentence",
			prose: "The repo is large. The build passes. Let me survey the highest-risk areas before reading in depth.",
		},
	}
	for _, tt := range promises {
		t.Run(tt.name, func(t *testing.T) {
			if !toolNarrationOnly(tt.prose) {
				t.Errorf("toolNarrationOnly(%q) = false, want true — a trailing promise must be retried", tt.prose)
			}
		})
	}
}

// Both directions of the same rule, on the SAME shape.
//
// This is the pair the fix has to keep apart, and the two halves are what
// a change to the rule can easily break:
//
//   - a reply that DELIVERS and stops is the answer the client asked for,
//     and reprompting it spends a turn of the account's daily allowance to
//     throw the answer away;
//   - a reply that delivers AND ends with a promise to act has not
//     answered: the promise is the operative ending, and the delivered
//     opener must not shield it.
func TestToolNarrationOnlySeparatesADeliveredEndingFromATrailingPromise(t *testing.T) {
	tests := []struct {
		name  string
		prose string
		want  bool
	}{
		{
			// The pure delivery: the same first sentence, and then it
			// STOPS. This is the answer the client asked for.
			name:  "a pure delivered answer never reprompts",
			prose: "The repo is large (~26k lines Go + ~10k lines Python in core paths).",
			want:  false,
		},
		{
			name:  "a delivered answer followed by a delivered answer",
			prose: "The repo is large. The build passes.",
			want:  false,
		},
		{
			name:  "a delivered answer followed by a report",
			prose: "The repo is large. I'll report what I find.",
			want:  false,
		},
		{
			name:  "a delivered answer followed by a promise to act",
			prose: "The repo is large. Let me survey the highest-risk areas before reading in depth.",
			want:  true,
		},
		{
			name:  "a delivered answer followed by a promise to act, another frame",
			prose: "The repo is large. I'll start by reading the entry point.",
			want:  true,
		},
		{
			name:  "a delivered answer followed by a promise to act, a temporal frame",
			prose: "The repo is large. Before reading code, I need the entry point.",
			want:  true,
		},
		{
			// The closing after a delivery is a COURTESY, not a step: the
			// model delivered and closed the turn, and the client has an
			// answer. Reprompting it would throw that answer away.
			name:  "a delivered answer followed by a courtesy closing",
			prose: "The port is 3177. Let me know if you need more.",
			want:  false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := toolNarrationOnly(tt.prose); got != tt.want {
				t.Errorf("toolNarrationOnly(%q) = %v, want %v", tt.prose, got, tt.want)
			}
		})
	}
}

// The courtesy closing ON ITS OWN is not a courtesy.
//
// "Let me know if you need anything else" as the WHOLE reply means the
// model said nothing at all and made no call: that is the dead session the
// reprompt exists to prevent, and the lane is right to ask again.
//
// The closing only stops being a step when something BEFORE it delivered.
func TestToolNarrationOnlyStillCatchesALoneCourtesyClosing(t *testing.T) {
	closings := []string{
		"Let me know if you need anything else.",
		"Let us know if you need anything else.",
		"Sure! Let me know if you need more.",
	}
	for _, closing := range closings {
		if !toolNarrationOnly(closing) {
			t.Errorf("toolNarrationOnly(%q) = false, want true — the model said nothing and made no call", closing)
		}
	}
}
