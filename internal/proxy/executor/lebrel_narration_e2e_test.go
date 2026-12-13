package executor

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	json "encoding/json/v2"

	"axonrouter/proxy/internal/lebrel"
)

// The native lane against a fake upstream.
//
// The unit tests in lebrel_narration_test.go pin the decision: a
// narration-only answer is reprompted, a final answer is not. This file pins
// the thing that decides whether the fix works at all — the lane has to
// reach the upstream a SECOND time, over the encrypted protocol, and the
// second answer has to reach the client as tool calls.
//
// The fake upstream that does the talking is in lebrel_fake_upstream_test.go.

// lebrelFakeRequest builds a chat request body that declares one tool.
func lebrelFakeRequest(withTools bool) []byte {
	tools := ""
	if withTools {
		tools = `,"tools":[{"type":"function","function":{"name":"read_file","description":"read a file","parameters":{"type":"object","properties":{"path":{"type":"string"}}}}}]`
	}
	return []byte(`{"model":"lebrel/deepseek-v4.1-flash-uncensored",` +
		`"messages":[{"role":"user","content":"read the entry point"}]` + tools + `}`)
}

// lebrelFakeAccount is the one session account the fake lane serves.
func lebrelFakeAccount() map[string]any {
	return map[string]any{
		"email": "acct@example.com",
		"cookies": map[string]any{
			lebrel.SessionCookieName: "tok-fake",
		},
	}
}

// lebrelFakeConnData builds a connection carrying one session account.
func lebrelFakeConnData() map[string]any {
	return map[string]any{LebrelAccountsKey: []any{lebrelFakeAccount()}}
}

// lebrelFakeExecutorRequest builds the request the executor is handed.
func lebrelFakeExecutorRequest(connID string, withTools bool, updater ConnectionUpdater) *Request {
	return &Request{
		Ctx:          context.Background(),
		Client:       &http.Client{Timeout: 10 * time.Second},
		Provider:     "lebrel",
		Body:         lebrelFakeRequest(withTools),
		ConnectionID: connID,
		ConnData:     lebrelFakeConnData(),
		ConnUpdater:  updater,
	}
}

// The whole point of the fix: a narration-only answer is reprompted ONCE, and
// the client gets the CALL the second turn produced.
//
// This is the end-to-end proof. The unit test above pins the decision with a
// stub; this one proves the lane actually reaches the upstream a second time,
// on the wire, through the encrypted protocol, and that the answer the client
// receives carries tool calls.
func TestLebrelNarrationIsRepromptedAndTheCallReachesTheClient(t *testing.T) {
	const connID = "lebrel-narration-e2e"
	defer ForgetLebrelPool(connID)

	up := newLebrelFakeUpstream(t,
		"I'll start by orienting myself in the repository.",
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

	// The upstream saw the first answer and ONE retry.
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

	// The retry carried the same conversation PLUS the instruction. The
	// model has to be able to see what it promised to do.
	retry := up.requestAt(t, 1)
	for _, want := range []string{"read the entry point", "read_file", "arguments"} {
		if !strings.Contains(retry, want) {
			t.Errorf("the retry request does not mention %q: %s", want, retry)
		}
	}
}

// The retry is a REAL upstream turn, and the daily allowance has to say so.
//
// The pool meters 20 turns per account per day. A retry that did not count
// would hand the same twenty turns out twice after a restart, and the
// account would answer 402 on the second turn.
func TestLebrelNarrationRetryCountsAgainstTheAllowance(t *testing.T) {
	const connID = "lebrel-narration-quota"
	defer ForgetLebrelPool(connID)

	up := newLebrelFakeUpstream(t,
		"I'll start by orienting myself in the repository.",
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

	// The row says two turns were spent, not one.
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

// A request without tools never reaches the upstream twice.
//
// The allowance is 20 turns a day, and an ordinary chat turn must not spend
// two of them.
func TestLebrelRequestWithoutToolsSpendsOneTurn(t *testing.T) {
	const connID = "lebrel-narration-notools"
	defer ForgetLebrelPool(connID)

	up := newLebrelFakeUpstream(t, "I'll start by orienting myself in the repository.")
	lebrelFakeServer(t, up)

	recorder := httptest.NewRecorder()
	if err := ForwardLebrel(recorder, lebrelFakeExecutorRequest(connID, false, nil)); err != nil {
		t.Fatalf("ForwardLebrel() error = %v", err)
	}
	if got := up.turnCount(); got != 1 {
		t.Fatalf("upstream turns = %d, want 1 — a request without tools never retries", got)
	}
}

// A final answer is not reprompted, so it spends one turn.
//
// This is the case the retry must NOT touch: the model answered, the answer
// is the answer, and a second turn of the allowance would buy nothing.
func TestLebrelFinalAnswerSpendsOneTurn(t *testing.T) {
	const connID = "lebrel-narration-final"
	defer ForgetLebrelPool(connID)

	up := newLebrelFakeUpstream(t,
		"The build passes and the router keeps 130 session accounts, rotated round-robin.")
	lebrelFakeServer(t, up)

	recorder := httptest.NewRecorder()
	if err := ForwardLebrel(recorder, lebrelFakeExecutorRequest(connID, true, nil)); err != nil {
		t.Fatalf("ForwardLebrel() error = %v", err)
	}
	if got := up.turnCount(); got != 1 {
		t.Fatalf("upstream turns = %d, want 1 — a final answer is not reprompted", got)
	}
	// The answer reaches the client unchanged.
	if !strings.Contains(recorder.Body.String(), "round-robin") {
		t.Errorf("the answer changed: %s", recorder.Body.String())
	}
}

// A retry that narrates again leaves the client with an answer.
//
// The model narrated on every attempt, so the reprompt budget ran out. The
// client still gets prose — never an empty answer — and the exhaustion is
// logged so it is visible in ops.
func TestLebrelNarrationRetryThatNarratesAgainKeepsTheOriginal(t *testing.T) {
	const connID = "lebrel-narration-again"
	defer ForgetLebrelPool(connID)

	up := newLebrelFakeUpstream(t, "Let me check the configuration first.")
	lebrelFakeServer(t, up)

	recorder := httptest.NewRecorder()
	if err := ForwardLebrel(recorder, lebrelFakeExecutorRequest(connID, true, nil)); err != nil {
		t.Fatalf("ForwardLebrel() error = %v", err)
	}
	if got := up.turnCount(); got != 1+lebrelMaxReprompts {
		t.Fatalf("upstream turns = %d, want %d (the answer and the whole reprompt budget)", got, 1+lebrelMaxReprompts)
	}
	if !strings.Contains(recorder.Body.String(), "Let me check the configuration first.") {
		t.Errorf("the client did not get an answer: %s", recorder.Body.String())
	}
}

// The streaming path gets the same retry.
//
// An agent client streams, so the streamed path is the one that matters: the
// retry's call has to arrive as the tool_calls frame with the
// finish_reason that tells the client to run it.
func TestLebrelNarrationIsRepromptedOnTheStreamedPath(t *testing.T) {
	const connID = "lebrel-narration-stream"
	defer ForgetLebrelPool(connID)

	up := newLebrelFakeUpstream(t,
		"I'll start by orienting myself in the repository.",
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
	if !strings.Contains(body, "read_file") {
		t.Errorf("the stream carries no call name: %s", body)
	}
	if !strings.Contains(body, `"finish_reason":"tool_calls"`) {
		t.Errorf("the stream carries no tool_calls finish_reason: %s", body)
	}
}
