package executor

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	json "encoding/json/v2"
)

// The two-turn tool conversation, end to end.
//
// The unit tests pin the folding; this one pins the thing that decides
// whether an agent session survives its second turn: the upstream must
// RECEIVE the call and the result as text it can read, and the answer must
// reach the client with the finish_reason that tells the client to run the
// call.
//
// The fake upstream that does the talking is in lebrel_fake_upstream_test.go.
// It opens the sealed request, so this test sees exactly what the upstream
// would have seen.

// lebrelTwoTurnBody builds the request an agent client sends after it has run
// the tool the model asked for.
func lebrelTwoTurnBody() []byte {
	return []byte(`{"model":"lebrel/deepseek-v4.1-flash-uncensored",` +
		`"messages":[` +
		`{"role":"user","content":"read the entry point"},` +
		`{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function",` +
		`"function":{"name":"read_file","arguments":"{\"path\":\"main.go\"}"}}]},` +
		`{"role":"tool","tool_call_id":"call_1","name":"read_file","content":"package main"}],` +
		`"tools":[{"type":"function","function":{"name":"read_file","description":"read a file",` +
		`"parameters":{"type":"object","properties":{"path":{"type":"string"}}}}}]}`)
}

// The upstream receives the call and the result as text it can read.
//
// Before the fix the assistant turn arrived as an EMPTY user message — the
// upstream never saw the call — and the upstream answered HTTP 400
// `agent_request_failed` for the empty message, which is the whole of the
// multi-turn failure: the first turn works, the turn that carries the tool
// result does not, and the client's session ends there.
func TestLebrelToolResultTurnReachesTheUpstream(t *testing.T) {
	const connID = "lebrel-tool-result"
	defer ForgetLebrelPool(connID)

	up := newLebrelFakeUpstream(t, "The entry point is package main.")
	lebrelFakeServer(t, up)

	req := &Request{
		Ctx:          context.Background(),
		Client:       &http.Client{Timeout: 10 * time.Second},
		Provider:     "lebrel",
		Body:         lebrelTwoTurnBody(),
		ConnectionID: connID,
		ConnData:     map[string]any{LebrelAccountsKey: []any{lebrelFakeAccount()}},
	}
	recorder := httptest.NewRecorder()
	if err := ForwardLebrel(recorder, req); err != nil {
		t.Fatalf("ForwardLebrel() error = %v", err)
	}
	if recorder.Code != http.StatusOK {
		t.Fatalf("the lane answered HTTP %d: %s", recorder.Code, recorder.Body.String())
	}

	request := up.requestAt(t, 0)
	// The call reads back as a call. The arguments arrive as the JSON the
	// client sent, so the line carries the same quoting the tool prompt
	// names.
	if !strings.Contains(request, `[called read_file with {\"path\":\"main.go\"}]`) {
		t.Errorf("the upstream did not receive the call:\n%s", request)
	}
	// The result reads back as a result, labelled with its tool.
	if !strings.Contains(request, "Tool result (read_file) package main") {
		t.Errorf("the upstream did not receive the labelled result:\n%s", request)
	}
	// No message may be empty: the upstream refuses the whole request when
	// one is.
	for _, message := range lebrelUpstreamMessages(t, request) {
		if strings.TrimSpace(message) == "" {
			t.Errorf("the upstream received an empty message:\n%s", request)
		}
	}
}

// The client gets an answer, not a refusal.
//
// The model may answer the tool result in prose, or it may call another
// tool. Both are answers, and both have to reach the client with the
// finish_reason that says what to do with them.
func TestLebrelToolResultTurnAnswersTheClient(t *testing.T) {
	const connID = "lebrel-tool-result-answer"
	defer ForgetLebrelPool(connID)

	up := newLebrelFakeUpstream(t, "The entry point declares package main.")
	lebrelFakeServer(t, up)

	req := &Request{
		Ctx:          context.Background(),
		Client:       &http.Client{Timeout: 10 * time.Second},
		Provider:     "lebrel",
		Body:         lebrelTwoTurnBody(),
		ConnectionID: connID,
		ConnData:     map[string]any{LebrelAccountsKey: []any{lebrelFakeAccount()}},
	}
	recorder := httptest.NewRecorder()
	if err := ForwardLebrel(recorder, req); err != nil {
		t.Fatalf("ForwardLebrel() error = %v", err)
	}

	var payload struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("the answer is not a chat completion: %v", err)
	}
	if len(payload.Choices) != 1 {
		t.Fatalf("choices = %d, want 1: %s", len(payload.Choices), recorder.Body.String())
	}
	choice := payload.Choices[0]
	if !strings.Contains(choice.Message.Content, "package main") {
		t.Errorf("the answer did not reach the client: %s", recorder.Body.String())
	}
	if choice.FinishReason != "stop" {
		t.Errorf("finish_reason = %q, want stop", choice.FinishReason)
	}
}

// The model may answer a tool result with ANOTHER call, and that call has to
// reach the client with the finish_reason that runs it.
//
// This is the turn an agent loop spends its second round on, so it is the
// one that used to end the session.
func TestLebrelToolResultTurnCanCallAnotherTool(t *testing.T) {
	const connID = "lebrel-tool-result-second-call"
	defer ForgetLebrelPool(connID)

	up := newLebrelFakeUpstream(t, `{"name":"read_file","arguments":{"path":"go.mod"}}`)
	lebrelFakeServer(t, up)

	req := &Request{
		Ctx:          context.Background(),
		Client:       &http.Client{Timeout: 10 * time.Second},
		Provider:     "lebrel",
		Body:         lebrelTwoTurnBody(),
		ConnectionID: connID,
		ConnData:     map[string]any{LebrelAccountsKey: []any{lebrelFakeAccount()}},
	}
	recorder := httptest.NewRecorder()
	if err := ForwardLebrel(recorder, req); err != nil {
		t.Fatalf("ForwardLebrel() error = %v", err)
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

// The streamed path answers the same way.
//
// An agent client streams, so the streamed path is the one that matters: the
// answer after a tool result has to arrive as a frame with the finish_reason
// that tells the client to run the call.
func TestLebrelToolResultTurnAnswersTheStreamedClient(t *testing.T) {
	const connID = "lebrel-tool-result-stream"
	defer ForgetLebrelPool(connID)

	up := newLebrelFakeUpstream(t, `{"name":"read_file","arguments":{"path":"go.mod"}}`)
	lebrelFakeServer(t, up)

	req := &Request{
		Ctx:          context.Background(),
		Client:       &http.Client{Timeout: 10 * time.Second},
		Provider:     "lebrel",
		Body:         lebrelTwoTurnBody(),
		ConnectionID: connID,
		ConnData:     map[string]any{LebrelAccountsKey: []any{lebrelFakeAccount()}},
		IsStream:     true,
	}
	recorder := httptest.NewRecorder()
	if err := ForwardLebrel(recorder, req); err != nil {
		t.Fatalf("ForwardLebrel() error = %v", err)
	}

	body := recorder.Body.String()
	if !strings.Contains(body, `"finish_reason":"tool_calls"`) {
		t.Errorf("the stream carries no tool_calls finish_reason: %s", body)
	}
	if !strings.Contains(body, "read_file") {
		t.Errorf("the stream carries no call name: %s", body)
	}
}

// lebrelUpstreamMessages reads the messages out of a decrypted upstream
// request, so a test can assert on each one.
func lebrelUpstreamMessages(t *testing.T, request string) []string {
	t.Helper()
	var payload struct {
		Messages []struct {
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(request), &payload); err != nil {
		t.Fatalf("the upstream request is not JSON: %v", err)
	}
	out := make([]string, 0, len(payload.Messages))
	for _, message := range payload.Messages {
		out = append(out, message.Content)
	}
	return out
}
