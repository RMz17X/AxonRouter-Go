package executor

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	json "encoding/json/v2"

	"axonrouter/proxy/internal/lebrel"
)

// The production sentence, end to end.
//
// The detector test (tool_narration_trailing_test.go) pins the DECISION. This
// one pins the thing the decision is for: the lane has to reach the upstream
// again, and the CALL the retry produces has to reach the client.
//
// The production observation (2026-12-13, production 1.10.150) was a long
// analysis task on the lebrel native lane
// (deepseek-v4.1-flash-uncensored) that ran 701 log lines and many tool
// calls and then died on
//
//	"The repo is large (~26k lines Go + ~10k lines Python in core paths).
//	 Let me survey the highest-risk areas before reading in depth."
//
// EXIT:0, no final report. The first sentence delivered a fact and the
// second one announced a step, and the detector read only the first — so the
// lane never reprompted, and the client got prose where a tool call was
// expected. The agent read the prose as the answer and ended the session.
const lebrelProductionTrailingPromise = "The repo is large (~26k lines Go + ~10k lines Python in core paths). " +
	"Let me survey the highest-risk areas before reading in depth."

// The trailing promise is reprompted, and the client gets the CALL.
//
// The delivered opener must not shield the promise that follows it. This is
// the shape the production session died on.
func TestLebrelTrailingPromiseIsRepromptedAndTheCallReachesTheClient(t *testing.T) {
	const connID = "lebrel-narration-trailing"
	defer ForgetLebrelPool(connID)

	up := newLebrelFakeUpstream(t,
		lebrelProductionTrailingPromise,
		`{"name":"read_file","arguments":{"path":"main.go"}}`,
	)
	lebrelFakeServer(t, up)

	recorder := httptest.NewRecorder()
	if err := ForwardLebrel(recorder, lebrelFakeExecutorRequest(connID, true, nil)); err != nil {
		t.Fatalf("ForwardLebrel() error = %v", err)
	}
	if recorder.Code != http.StatusOK {
		t.Fatalf("the lane answered HTTP %d: %s", recorder.Code, recorder.Body.String())
	}

	// The upstream saw the narration and the retry.
	if got := up.turnCount(); got != 2 {
		t.Fatalf("upstream turns = %d, want 2 (the narration and one retry)", got)
	}

	// The client got calls, not prose.
	var payload struct {
		Choices []struct {
			Message struct {
				Content   string `json:"content"`
				ToolCalls []struct {
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("the answer is not a chat completion: %v", err)
	}
	if len(payload.Choices) != 1 {
		t.Fatalf("choices = %d, want 1", len(payload.Choices))
	}
	choice := payload.Choices[0]
	if len(choice.Message.ToolCalls) != 1 {
		t.Fatalf("tool calls = %d, want 1: %s", len(choice.Message.ToolCalls), recorder.Body.String())
	}
	if choice.Message.ToolCalls[0].Function.Name != "read_file" {
		t.Errorf("the call names %q, want read_file", choice.Message.ToolCalls[0].Function.Name)
	}
	if choice.FinishReason != "tool_calls" {
		t.Errorf("finish_reason = %q, want tool_calls", choice.FinishReason)
	}
}

// A delivered answer that STOPS is not reprompted.
//
// This is the other half of the rule, and it is the expensive one: the model
// answered, the answer is the answer, and a reprompt would spend a turn of
// the account's daily allowance and then throw that answer away.
//
// The reply here is the SAME first sentence as the production failure — only
// the trailing promise is missing. So the pair pins the difference exactly:
// the promise is what makes the reply a promise, and without it the reply is
// the answer.
func TestLebrelDeliveredAnswerWithoutATrailingPromiseIsNotReprompted(t *testing.T) {
	const connID = "lebrel-narration-delivered-tail"
	defer ForgetLebrelPool(connID)

	const delivered = "The repo is large (~26k lines Go + ~10k lines Python in core paths)."
	up := newLebrelFakeUpstream(t, delivered)
	lebrelFakeServer(t, up)

	recorder := httptest.NewRecorder()
	if err := ForwardLebrel(recorder, lebrelFakeExecutorRequest(connID, true, nil)); err != nil {
		t.Fatalf("ForwardLebrel() error = %v", err)
	}
	if got := up.turnCount(); got != 1 {
		t.Fatalf("upstream turns = %d, want 1 — a delivered answer is never reprompted", got)
	}
	if !strings.Contains(recorder.Body.String(), "26k lines Go") {
		t.Errorf("the answer changed: %s", recorder.Body.String())
	}
}

// The reprompt spends a real upstream turn.
//
// The pool meters 20 turns per account per day, so a retry that did not
// count would hand the same twenty turns out twice after a restart.
func TestLebrelTrailingPromiseRetryCountsAgainstTheAllowance(t *testing.T) {
	const connID = "lebrel-narration-trailing-quota"
	defer ForgetLebrelPool(connID)

	up := newLebrelFakeUpstream(t,
		lebrelProductionTrailingPromise,
		`{"name":"read_file","arguments":{"path":"main.go"}}`,
	)
	lebrelFakeServer(t, up)

	updater := &rowUpdater{data: mustRowJSON(t, []any{lebrelFakeAccount()})}
	recorder := httptest.NewRecorder()
	if err := ForwardLebrel(recorder, lebrelFakeExecutorRequest(connID, true, updater)); err != nil {
		t.Fatalf("ForwardLebrel() error = %v", err)
	}
	if up.turnCount() != 2 {
		t.Fatalf("upstream turns = %d, want 2", up.turnCount())
	}

	var row map[string]any
	if err := json.Unmarshal([]byte(updater.data), &row); err != nil {
		t.Fatalf("the persisted row is not JSON: %v", err)
	}
	psd, _ := row["providerSpecificData"].(map[string]any)
	entries, _ := psd[LebrelAccountsKey].([]any)
	if len(entries) != 1 {
		t.Fatalf("the row holds %d accounts, want 1", len(entries))
	}
	entry, _ := entries[0].(map[string]any)
	if used, _ := entry["turnsUsed"].(float64); int(used) != 2 {
		t.Errorf("turnsUsed = %v, want 2 — the retry is a real upstream turn", entry["turnsUsed"])
	}
}

// The streamed path gets the same reprompt.
//
// An agent client streams, so the streamed path is the one that matters: the
// retry's call has to arrive as the tool_calls frame with the finish_reason
// that tells the client to run it.
func TestLebrelTrailingPromiseIsRepromptedOnTheStreamedPath(t *testing.T) {
	const connID = "lebrel-narration-trailing-stream"
	defer ForgetLebrelPool(connID)

	up := newLebrelFakeUpstream(t,
		lebrelProductionTrailingPromise,
		`{"name":"read_file","arguments":{"path":"main.go"}}`,
	)
	lebrelFakeServer(t, up)

	req := lebrelFakeExecutorRequest(connID, true, nil)
	req.IsStream = true
	recorder := httptest.NewRecorder()
	if err := ForwardLebrel(recorder, req); err != nil {
		t.Fatalf("ForwardLebrel() error = %v", err)
	}
	if got := up.turnCount(); got != 2 {
		t.Fatalf("upstream turns = %d, want 2 (the narration and one retry)", got)
	}

	body := recorder.Body.String()
	if !strings.Contains(body, "tool_calls") {
		t.Fatalf("the stream carries no tool_calls frame: %s", body)
	}
	if !strings.Contains(body, `"finish_reason":"tool_calls"`) {
		t.Errorf("the stream carries no tool_calls finish_reason: %s", body)
	}
}

// A request that declares no tools never reprompts.
//
// There is nothing to promise and nothing to call, so the reply is the
// answer — and the allowance is twenty turns a day, so an ordinary chat turn
// must not spend two of them.
func TestLebrelTrailingPromiseWithoutToolsSpendsOneTurn(t *testing.T) {
	const connID = "lebrel-narration-trailing-notools"
	defer ForgetLebrelPool(connID)

	up := newLebrelFakeUpstream(t, lebrelProductionTrailingPromise)
	lebrelFakeServer(t, up)

	recorder := httptest.NewRecorder()
	if err := ForwardLebrel(recorder, lebrelFakeExecutorRequest(connID, false, nil)); err != nil {
		t.Fatalf("ForwardLebrel() error = %v", err)
	}
	if got := up.turnCount(); got != 1 {
		t.Fatalf("upstream turns = %d, want 1 — a request without tools never retries", got)
	}
}

// The narration is counted, so an operator can see it.
//
// The metric is what an operator alerts on, and this case is the one the
// production session died on: the reply opened with a delivered fact and
// ended with a promise, and the lane has to treat it as the narration it is.
func TestLebrelTrailingPromiseIsCountedAsANarration(t *testing.T) {
	tools := lebrelNarrationBudgetTool()
	messages := []lebrel.Message{{Role: "user", Content: "analyze the repository"}}

	turns := 0
	run := func([]lebrel.Message) (*lebrelNativeChat, error) {
		turns++
		if turns == 1 {
			return &lebrelNativeChat{text: lebrelProductionTrailingPromise}, nil
		}
		return &lebrelNativeChat{text: `{"name":"read_file","arguments":{"path":"main.go"}}`}, nil
	}

	before := lebrelNarrationCount(t, "narrated")
	if _, err := lebrelRunWithReprompt(context.Background(), run, messages, tools); err != nil {
		t.Fatalf("lebrelRunWithReprompt() error = %v", err)
	}
	if turns != 2 {
		t.Fatalf("upstream turns = %d, want 2", turns)
	}
	if after := lebrelNarrationCount(t, "narrated"); after != before+1 {
		t.Errorf("the narration count moved from %v to %v, want +1", before, after)
	}
}
