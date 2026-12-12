package executor

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestResponsesBodyReachesTheLebrelLane(t *testing.T) {
	const connID = "lebrel-responses-body"
	defer ForgetLebrelPool(connID)
	up := newLebrelFakeUpstream(t, "proof.txt has been created.")
	lebrelFakeServer(t, up)
	body := []byte(`{"model":"lebrel/deepseek-v4.1-flash-uncensored",` +
		`"tools":[{"type":"function","name":"write","parameters":{"type":"object"}}],` +
		`"input":[` +
		`{"role":"user","content":[{"type":"input_text","text":"write proof.txt"}]},` +
		`{"type":"function_call","call_id":"call_1","name":"write","arguments":"{\"path\":\"proof.txt\"}"},` +
		`{"type":"function_call_output","call_id":"call_1","output":"Created file successfully: proof.txt"}` +
		`]}`)
	recorder := httptest.NewRecorder()
	req := &Request{
		Ctx: t.Context(), Client: &http.Client{Timeout: 10 * time.Second}, Provider: "lebrel",
		Body: body, ConnectionID: connID,
		ConnData: map[string]any{LebrelAccountsKey: []any{lebrelFakeAccount()}},
	}
	if err := ForwardLebrel(recorder, req); err != nil {
		t.Fatalf("ForwardLebrel() error = %v", err)
	}
	if recorder.Code != http.StatusOK {
		t.Fatalf("the lane answered HTTP %d: %s", recorder.Code, recorder.Body.String())
	}
	prompt := up.requestAt(t, 0)
	for _, want := range []string{"write proof.txt", "[called write", "Tool result (write)"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the upstream prompt does not mention %q: %s", want, prompt)
		}
	}
}
