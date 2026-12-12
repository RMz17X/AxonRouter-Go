package executor

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	json "encoding/json/v2"
)

// The gaps, end to end, over the real encrypted protocol.
//
// The unit tests in lebrel_empty_retry_gap_test.go pin the decision with a
// stub. These pin the thing that decides whether the fix works: the lane has
// to reach the upstream on the wire, and what the client ends up with has to
// be the answer the task asks for.
//
// The fake upstream that does the talking is in lebrel_fake_upstream_test.go.

// lebrelGapRequest builds a chat request that declares one tool, with the
// given tool_choice.
func lebrelGapRequest(toolChoice string) []byte {
	body := `{"model":"lebrel/deepseek-v4.1-flash-uncensored",` +
		`"messages":[{"role":"user","content":"read the entry point"}],` +
		`"tools":[{"type":"function","function":{"name":"read_file","description":"read a file","parameters":{"type":"object","properties":{"path":{"type":"string"}}}}}]`
	if toolChoice != "" {
		body += `,"tool_choice":"` + toolChoice + `"`
	}
	return []byte(body + "}")
}

// The empty answer is reprompted once, and the call reaches the client.
//
// This is the incident the whole lane exists for: the upstream answered with
// nothing, the client read it as the final answer, and the agentic session
// died without the tool ever running.
func TestLebrelEmptyAnswerIsRepromptedAndTheCallReachesTheClient(t *testing.T) {
	const connID = "lebrel-empty-e2e"
	defer ForgetLebrelPool(connID)
	up := newLebrelFakeUpstream(t,
		"",
		`{"name":"read_file","arguments":{"path":"main.go"}}`,
	)
	lebrelFakeServer(t, up)
	recorder := httptest.NewRecorder()
	req := lebrelFakeExecutorRequest(connID, true, nil)
	req.Body = lebrelGapRequest("")
	if err := ForwardLebrel(recorder, req); err != nil {
		t.Fatalf("ForwardLebrel() error = %v", err)
	}
	if recorder.Code != http.StatusOK {
		t.Fatalf("the lane answered HTTP %d: %s", recorder.Code, recorder.Body.String())
	}
	if got := up.turnCount(); got != 2 {
		t.Fatalf("upstream turns = %d, want 2 (the empty answer and one retry)", got)
	}
	var payload struct {
		Choices []struct {
			Message struct {
				ToolCalls []struct {
					Function struct {
						Name string `json:"name"`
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
	// The retry carried the EMPTY instruction, not the promise one: the
	// model has to be told which failure it committed.
	retry := up.requestAt(t, 1)
	if !strings.Contains(retry, "empty") {
		t.Errorf("the retry request does not mention the empty reply: %s", retry)
	}
}

// A retry that answers in plain text reaches the client.
//
// The client asked with tool_choice "auto" and the model answered. That
// answer is worth more than the empty stop the first turn produced.
func TestLebrelRetryThatAnswersInProseReachesTheClient(t *testing.T) {
	const connID = "lebrel-empty-prose-e2e"
	defer ForgetLebrelPool(connID)
	up := newLebrelFakeUpstream(t,
		"",
		"The entry point is cmd/axonrouter/main.go.",
	)
	lebrelFakeServer(t, up)
	recorder := httptest.NewRecorder()
	req := lebrelFakeExecutorRequest(connID, true, nil)
	req.Body = lebrelGapRequest("")
	if err := ForwardLebrel(recorder, req); err != nil {
		t.Fatalf("ForwardLebrel() error = %v", err)
	}
	if got := up.turnCount(); got != 2 {
		t.Fatalf("upstream turns = %d, want 2", got)
	}
	if !strings.Contains(recorder.Body.String(), "cmd/axonrouter/main.go") {
		t.Errorf("the client did not get the retry's answer: %s", recorder.Body.String())
	}
}

// A request with tool_choice "none" spends exactly ONE turn.
//
// The client asked for no tool call. The retry would spend a second turn of
// the account's twenty daily turns and then hand the client a call it
// explicitly refused.
func TestLebrelToolChoiceNoneSpendsOneTurn(t *testing.T) {
	const connID = "lebrel-none-e2e"
	defer ForgetLebrelPool(connID)
	up := newLebrelFakeUpstream(t,
		"",
		`{"name":"read_file","arguments":{"path":"main.go"}}`,
	)
	lebrelFakeServer(t, up)
	recorder := httptest.NewRecorder()
	req := lebrelFakeExecutorRequest(connID, true, nil)
	req.Body = lebrelGapRequest("none")
	if err := ForwardLebrel(recorder, req); err != nil {
		t.Fatalf("ForwardLebrel() error = %v", err)
	}
	if got := up.turnCount(); got != 1 {
		t.Fatalf("upstream turns = %d, want 1 — tool_choice none must not spend a second turn", got)
	}
	if strings.Contains(recorder.Body.String(), "tool_calls") {
		t.Fatalf("a call was forced despite tool_choice none: %s", recorder.Body.String())
	}
}

// The streamed path gets the same treatment.
//
// An agent client streams, so the streamed path is the one that matters: the
// retry's call has to arrive as the tool_calls frame with the finish_reason
// that tells the client to run it, and the first attempt's frames must not
// leak in beside it.
func TestLebrelEmptyAnswerIsRepromptedOnTheStreamedPath(t *testing.T) {
	const connID = "lebrel-empty-stream-e2e"
	defer ForgetLebrelPool(connID)
	up := newLebrelFakeUpstream(t,
		"",
		`{"name":"read_file","arguments":{"path":"main.go"}}`,
	)
	lebrelFakeServer(t, up)
	req := lebrelFakeExecutorRequest(connID, true, nil)
	req.Body = lebrelGapRequest("")
	req.IsStream = true
	recorder := httptest.NewRecorder()
	if err := ForwardLebrel(recorder, req); err != nil {
		t.Fatalf("ForwardLebrel() error = %v", err)
	}
	if got := up.turnCount(); got != 2 {
		t.Fatalf("upstream turns = %d, want 2", got)
	}
	body := recorder.Body.String()
	if !strings.Contains(body, "tool_calls") {
		t.Fatalf("the stream carries no tool_calls frame: %s", body)
	}
	if !strings.Contains(body, `"finish_reason":"tool_calls"`) {
		t.Errorf("the stream carries no tool_calls finish_reason: %s", body)
	}
	// The client sees ONE stream: the first attempt's terminator must not
	// arrive alongside the retry's answer.
	if got := strings.Count(body, "data: [DONE]"); got != 1 {
		t.Errorf("the stream carries %d [DONE] markers, want 1: %s", got, body)
	}
	if got := strings.Count(body, `"finish_reason":"stop"`); got != 0 {
		t.Errorf("the first attempt's finish_reason leaked into the stream: %s", body)
	}
}

// The empty answer is retried ONCE, and the retry counts against the
// allowance: it was a real turn upstream.
func TestLebrelEmptyRetryCountsAgainstTheAllowance(t *testing.T) {
	const connID = "lebrel-empty-quota-e2e"
	defer ForgetLebrelPool(connID)
	up := newLebrelFakeUpstream(t,
		"",
		`{"name":"read_file","arguments":{"path":"main.go"}}`,
	)
	lebrelFakeServer(t, up)
	updater := &rowUpdater{data: mustRowJSON(t, []any{lebrelFakeAccount()})}
	recorder := httptest.NewRecorder()
	req := lebrelFakeExecutorRequest(connID, true, updater)
	req.Body = lebrelGapRequest("")
	if err := ForwardLebrel(recorder, req); err != nil {
		t.Fatalf("ForwardLebrel() error = %v", err)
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
