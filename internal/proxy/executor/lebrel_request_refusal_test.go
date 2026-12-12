package executor

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"axonrouter/proxy/internal/lebrel"
	"axonrouter/proxy/internal/proxy"
)

// The refusals that are NOT the account's fault.
//
// The upstream's agent route answers `agent_request_failed` for a request it
// will not accept. That is a property of the REQUEST, not of the account:
// every account in the pool gets the same refusal, because every account is
// asked the same question.
//
// The rotation loop already stops on the model refusal (`model_not_allowed`)
// for exactly this reason. The request refusal was not in that list, so a
// request the upstream refused walked the WHOLE pool: each account was asked
// again, each answer was the same refusal, and each attempt spent a turn of
// that account's daily allowance. A pool of 216 accounts spent 216 turns —
// its entire daily budget — on one request nobody could serve.
//
// So the request refusal stops the rotation the way the model refusal does.

// lebrelRefusalPoolConnData builds a connection carrying several accounts.
//
// The pool has to hold more than one account for the rotation to be visible:
// with a single account the loop runs once and there is nothing to observe.
func lebrelRefusalPoolConnData(count int) map[string]any {
	accounts := make([]any, 0, count)
	for i := 0; i < count; i++ {
		accounts = append(accounts, map[string]any{
			"email": fmt.Sprintf("acct%d@example.com", i),
			"cookies": map[string]any{
				lebrel.SessionCookieName: "tok-fake",
			},
		})
	}
	return map[string]any{LebrelAccountsKey: accounts}
}

// A refused request must not walk the pool.
//
// Every account gets the same refusal, so asking the next one only spends a
// turn of its daily allowance on a request that cannot be served.
func TestLebrelRequestRefusalDoesNotWalkThePool(t *testing.T) {
	const connID = "lebrel-refusal-pool"
	defer ForgetLebrelPool(connID)

	up := newLebrelFakeUpstream(t, "unused")
	up.refuseWith = "agent_request_failed"
	lebrelFakeServer(t, up)

	recorder := httptest.NewRecorder()
	req := &Request{
		Ctx:          t.Context(),
		Client:       &http.Client{Timeout: 10 * time.Second},
		Provider:     "lebrel",
		Body:         lebrelFakeRequest(true),
		ConnectionID: connID,
		ConnData:     lebrelRefusalPoolConnData(5),
	}
	err := ForwardLebrel(recorder, req)
	if err == nil {
		t.Fatal("expected the refusal to be reported")
	}

	if got := up.turnCount(); got != 1 {
		t.Fatalf("upstream turns = %d, want 1 — a request refusal is not the account's fault", got)
	}
}

// The refusal must say what it was.
//
// The bare 400 the upstream answered with carried a code the client could
// not act on and no explanation. The mapped error names the upstream's own
// code and says the request is at fault, so a client can tell a refusal from
// a model failure and from an exhausted pool.
func TestLebrelRequestRefusalIsMappedOntoAReadableError(t *testing.T) {
	const connID = "lebrel-refusal-shape"
	defer ForgetLebrelPool(connID)

	up := newLebrelFakeUpstream(t, "unused")
	up.refuseWith = "agent_request_failed"
	lebrelFakeServer(t, up)

	recorder := httptest.NewRecorder()
	req := &Request{
		Ctx:          t.Context(),
		Client:       &http.Client{Timeout: 10 * time.Second},
		Provider:     "lebrel",
		Body:         lebrelFakeRequest(true),
		ConnectionID: connID,
		ConnData:     lebrelRefusalPoolConnData(2),
	}
	err := ForwardLebrel(recorder, req)
	if err == nil {
		t.Fatal("expected the refusal to be reported")
	}

	var upstream *proxy.UpstreamError
	if !errors.As(err, &upstream) {
		t.Fatalf("expected a *proxy.UpstreamError, got %T: %v", err, err)
	}
	if upstream.StatusCode != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", upstream.StatusCode)
	}
	body := string(upstream.Body)
	if !strings.Contains(body, "agent_request_failed") {
		t.Errorf("the error carries no code: %s", body)
	}
	if !strings.Contains(body, "refused the request") {
		t.Errorf("the error does not say what happened: %s", body)
	}
}

// The client must not be told the pool is empty.
//
// The pool comes back at the daily reset; a refusal does not come back at
// all. A client that read a refusal as an exhausted pool would wait for a
// reset that fixes nothing.
func TestLebrelRequestRefusalIsNotAnExhaustedPool(t *testing.T) {
	err := &lebrel.UpstreamError{
		StatusCode: 400,
		Code:       "agent_request_failed",
		Message:    "Agent request could not be completed",
	}
	if errors.Is(err, lebrel.ErrAccountExhausted) {
		t.Error("a request refusal must not read as an exhausted pool")
	}
	if !errors.Is(err, lebrel.ErrRequestRejected) {
		t.Error("a request refusal must read as a rejected request")
	}
}

// The upstream's own refusal must be readable at the wire.
//
// The upstream seals its refusals with the same transport it seals its
// answers with, so the text is only visible once the body is opened. The
// refusal's code has to survive that round trip, or the lane cannot tell a
// request refusal from any other 400.
func TestLebrelRequestRefusalIsRecognisedFromTheSealedBody(t *testing.T) {
	err := &lebrel.UpstreamError{
		StatusCode: 400,
		Code:       "agent_request_failed",
		Message:    "Agent request could not be completed",
		Body:       []byte(`{"error":{"code":"agent_request_failed","message":"Agent request could not be completed"}}`),
	}
	if !errors.Is(err, lebrel.ErrRequestRejected) {
		t.Error("the refusal was not recognised from the sealed body")
	}
	// A model refusal is a different thing and must not read as this one.
	model := &lebrel.UpstreamError{
		StatusCode: 400,
		Code:       "model_not_allowed",
		Message:    "model not allowed",
	}
	if errors.Is(model, lebrel.ErrRequestRejected) {
		t.Error("a model refusal must not read as a request refusal")
	}
}
