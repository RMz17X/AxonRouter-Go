package executor

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// The guard applies to EVERY turn of an agent loop, not only to the first.
//
// An agentic client runs a LOOP: it sends a request, the model calls a tool,
// the client runs it and sends the RESULT back, and the model answers again.
// Every one of those is a separate request through this lane, and every one
// of them can end with a narration instead of a call.
//
// The production observation that started this (2026-12-13, production
// 1.10.148): the model ran ONE tool call (a directory listing) and then
// replied
//
//	"I'll start by mapping the repository structure and the core paths
//	 before reading code."
//
// and stopped there. No tool call in that reply, so the session was over.
//
// So the second turn of the loop has to be guarded exactly like the first.
// If the guard only covered the first turn, the narration would escape
// precisely where it costs the most: the model has already proved it can
// call a tool, so a client that gets prose instead of the next call has
// nothing to run and the session dies mid-task.

// lebrelAgentTurnBody builds the request for a turn that arrives AFTER a
// tool result: the client has already run one tool and the model is asked
// for the next step.
func lebrelAgentTurnBody() []byte {
	return []byte(`{"model":"lebrel/deepseek-v4.1-flash-uncensored",` +
		`"messages":[` +
		`{"role":"user","content":"analyze the repository"},` +
		`{"role":"assistant","tool_calls":[{"id":"call_1","type":"function",` +
		`"function":{"name":"read_file","arguments":"{\"path\":\"main.go\"}"}}]},` +
		`{"role":"tool","tool_call_id":"call_1","content":"package main"}` +
		`],` +
		`"tools":[{"type":"function","function":{"name":"read_file",` +
		`"description":"read a file","parameters":{"type":"object",` +
		`"properties":{"path":{"type":"string"}}}}}]}`)
}

// The reported production failure, on the SECOND turn of the loop.
//
// The model has already made a call, so the narration is not the opening
// move of a session — it is the middle of a task that was working. The
// guard has to fire here too, and the client has to receive the call.
func TestLebrelNarrationIsRepromptedOnTheSecondTurnOfAnAgentLoop(t *testing.T) {
	const connID = "lebrel-narration-second-turn"
	defer ForgetLebrelPool(connID)

	up := newLebrelFakeUpstream(t,
		"I'll start by mapping the repository structure and the core paths\nbefore reading code.",
		`{"name":"read_file","arguments":{"path":"main.go"}}`,
	)
	lebrelFakeServer(t, up)

	req := lebrelFakeExecutorRequest(connID, true, nil)
	req.Body = lebrelAgentTurnBody()
	recorder := httptest.NewRecorder()
	if err := ForwardLebrel(recorder, req); err != nil {
		t.Fatalf("ForwardLebrel() error = %v", err)
	}
	if got := up.turnCount(); got != 2 {
		t.Fatalf("upstream turns = %d, want 2 (the narration and one retry)", got)
	}
	body := recorder.Body.String()
	if !strings.Contains(body, "tool_calls") {
		t.Fatalf("the client got no tool_calls: %s", body)
	}
	if !strings.Contains(body, "read_file") {
		t.Errorf("the client got no call name: %s", body)
	}
}

// The retry that answered a narration has to reach the upstream with the
// conversation it was given.
//
// The retry is the same conversation plus the instruction, so the tool result
// the client sent is still there. A retry that dropped it would ask the
// model to act without the data it already fetched.
func TestLebrelNarrationRetryOnTheSecondTurnKeepsTheToolResult(t *testing.T) {
	const connID = "lebrel-narration-second-turn-result"
	defer ForgetLebrelPool(connID)

	up := newLebrelFakeUpstream(t,
		"I'll start by mapping the repository structure and the core paths before reading code.",
		`{"name":"read_file","arguments":{"path":"main.go"}}`,
	)
	lebrelFakeServer(t, up)

	req := lebrelFakeExecutorRequest(connID, true, nil)
	req.Body = lebrelAgentTurnBody()
	recorder := httptest.NewRecorder()
	if err := ForwardLebrel(recorder, req); err != nil {
		t.Fatalf("ForwardLebrel() error = %v", err)
	}
	retry := up.requestAt(t, 1)
	for _, want := range []string{"Tool result (read_file)", "package main"} {
		if !strings.Contains(retry, want) {
			t.Errorf("the retry dropped %q: %s", want, retry)
		}
	}
}

// A genuine answer on the second turn is NOT reprompted.
//
// This is the false-positive side, and on the second turn it is the
// expensive one: the model has the tool result, it answers, and a retry
// would spend a second turn of the account's daily allowance and then
// throw that answer away.
func TestLebrelFinalAnswerOnTheSecondTurnIsNotReprompted(t *testing.T) {
	const connID = "lebrel-narration-second-turn-final"
	defer ForgetLebrelPool(connID)

	up := newLebrelFakeUpstream(t,
		"The entry point is cmd/main.go and the router lives in internal/proxy.")
	lebrelFakeServer(t, up)

	req := lebrelFakeExecutorRequest(connID, true, nil)
	req.Body = lebrelAgentTurnBody()
	recorder := httptest.NewRecorder()
	if err := ForwardLebrel(recorder, req); err != nil {
		t.Fatalf("ForwardLebrel() error = %v", err)
	}
	if got := up.turnCount(); got != 1 {
		t.Fatalf("upstream turns = %d, want 1 — a final answer is not reprompted", got)
	}
	if !strings.Contains(recorder.Body.String(), "cmd/main.go") {
		t.Errorf("the answer changed: %s", recorder.Body.String())
	}
}

// A promise on the second turn whose verb the action list never carried is
// still a promise.
//
// This is the shape that escaped in production: the reply announced the next
// step with a verb ("understanding") that the detector's action list did not
// carry, so the reply read as an answer and the session died.
func TestLebrelPromiseWithAnUnlistedVerbIsRepromptedOnTheSecondTurn(t *testing.T) {
	const connID = "lebrel-narration-second-turn-unlisted"
	defer ForgetLebrelPool(connID)

	up := newLebrelFakeUpstream(t,
		"I'll start by understanding the codebase.",
		`{"name":"read_file","arguments":{"path":"main.go"}}`,
	)
	lebrelFakeServer(t, up)

	req := lebrelFakeExecutorRequest(connID, true, nil)
	req.Body = lebrelAgentTurnBody()
	recorder := httptest.NewRecorder()
	if err := ForwardLebrel(recorder, req); err != nil {
		t.Fatalf("ForwardLebrel() error = %v", err)
	}
	if got := up.turnCount(); got != 2 {
		t.Fatalf("upstream turns = %d, want 2 (the promise and one retry)", got)
	}
	if !strings.Contains(recorder.Body.String(), "tool_calls") {
		t.Errorf("the client got no tool_calls: %s", recorder.Body.String())
	}
}
