package executor

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"axonrouter/proxy/internal/proxy"
)

// The streamed Lebrel turn must not end the stream when the FIRST account
// is out of credit.
//
// The lane writes an SSE comment before its upstream turn, so the status is
// gone by the time the account refuses — but only comment bytes went out: the
// client has read no answer. Ending the stream there hands the client the
// exhausted error while another account could still have served the turn.
//
// So the failure carries the preamble-only sentinel, and the bytes on the
// wire carry no data frame at all: the next account writes the answer on the
// same stream.
func TestLebrelStreamFailureLeavesOnlyThePreambleOnTheWire(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"insufficient_credit","message":"Insufficient credit balance to reserve this request"}}`))
	}))
	t.Cleanup(srv.Close)
	SetLebrelNativeBaseURLForTest(srv.URL)
	t.Cleanup(func() { SetLebrelNativeBaseURLForTest("") })

	rec := httptest.NewRecorder()
	req := &Request{
		Ctx:          t.Context(),
		Client:       srv.Client(),
		Provider:     "lebrel",
		Body:         []byte(`{"model":"lebrel/deepseek-v4.1-flash-uncensored","messages":[{"role":"user","content":"hi"}]}`),
		ConnectionID: "lebrel-stream-preamble",
		IsStream:     true,
		ConnData: map[string]any{
			"lebrelAccounts": []any{map[string]any{
				"email":   "a@example.com",
				"cookies": map[string]any{"__Secure-lebrel_identity.session_token": "tok"},
			}},
		},
	}
	err := ForwardLebrel(rec, req)
	if err == nil {
		t.Fatal("the refused turn was reported as a success")
	}
	if !errors.Is(err, proxy.ErrStreamPreambleOnly) {
		t.Fatalf("error = %v, want it to match proxy.ErrStreamPreambleOnly", err)
	}
	// The turn failed, so the error is also the upstream's own refusal —
	// the fallback chain needs both facts.
	var upstream *proxy.UpstreamError
	if !errors.As(err, &upstream) {
		t.Fatalf("error = %v, want it to carry the upstream error", err)
	}
	body := rec.Body.String()
	if strings.Contains(body, "data:") {
		t.Errorf("the failed turn wrote a data frame: %q", body)
	}
	if strings.Contains(body, "[DONE]") {
		t.Errorf("the failed turn ended the stream: %q", body)
	}
	if !strings.Contains(body, ": lebrel turn accepted") {
		t.Errorf("the preamble is missing: %q", body)
	}
}
