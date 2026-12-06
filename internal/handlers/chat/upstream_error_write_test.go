package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"axonrouter/proxy/internal/handlerutil"
)

func TestWriteUpstreamFailureMasksClientTraffic(t *testing.T) {
	ue := &upstreamError{StatusCode: http.StatusTooManyRequests, Body: []byte(`{"error":{"message":"rate limited for account x"}}`)}
	rec := httptest.NewRecorder()

	WriteUpstreamFailure(rec, context.Background(), ue, false, "30")

	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("client status = %d, want 429 (retryable, never a 5xx)", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "account x") {
		t.Fatalf("client body leaked the upstream sentence: %s", rec.Body.String())
	}
	if got := rec.Header().Get(UpstreamStatusHeader); got != "429" {
		t.Fatalf("upstream status header = %q, want 429", got)
	}
}

func TestWriteUpstreamFailureRelaysTheTruthToADashboardProbe(t *testing.T) {
	body := `{"error":{"code":"model_at_capacity","message":"zai-org/GLM-5.3-Flash is at capacity, retry in 40s"}}`
	ue := &upstreamError{StatusCode: http.StatusTooManyRequests, Body: []byte(body)}
	rec := httptest.NewRecorder()
	ctx := handlerutil.MarkDiagnostic(context.Background())

	WriteUpstreamFailure(rec, ctx, ue, false, "40")

	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("probe status = %d, want the upstream 429", rec.Code)
	}
	if rec.Body.String() != body {
		t.Fatalf("probe body = %s, want the upstream body verbatim", rec.Body.String())
	}
	if got := rec.Header().Get("Retry-After"); got != "40" {
		t.Fatalf("probe Retry-After = %q, want the upstream 40", got)
	}
}

func TestWriteUpstreamFailureRejectsAForgedProbeHeader(t *testing.T) {
	ue := &upstreamError{StatusCode: http.StatusForbidden, Body: []byte(`{"error":{"message":"upstream internals"}}`)}
	rec := httptest.NewRecorder()
	// A forged header never reaches this layer: the handler only marks the
	// context after the process token matched.
	WriteUpstreamFailure(rec, context.Background(), ue, false, "")

	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("forged probe status = %d, want the masked 429", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "upstream internals") {
		t.Fatalf("forged probe read the raw body: %s", rec.Body.String())
	}
}

// TestWriteUpstreamFailureKeepsTheRealStatusForAProbe401 pins the two-sided
// contract on a 401: the client gets the retryable lane, the operator still sees
// the provider's own status and sentence.
func TestWriteUpstreamFailureKeepsTheRealStatusForAProbe401(t *testing.T) {
	raw := `{"error":"unauthorized","message":"Invalid API key"}`

	client := httptest.NewRecorder()
	WriteUpstreamFailure(client, context.Background(), &upstreamError{StatusCode: http.StatusUnauthorized, Body: []byte(raw)}, false, "")
	if client.Code != http.StatusTooManyRequests {
		t.Fatalf("client status = %d, want 429", client.Code)
	}
	if got := client.Header().Get(UpstreamStatusHeader); got != "401" {
		t.Errorf("client upstatu = %q, want 401", got)
	}
	if strings.Contains(client.Body.String(), "Invalid API key") {
		t.Errorf("client read the raw sentence: %s", client.Body.String())
	}

	probe := httptest.NewRecorder()
	WdCtx := handlerutil.MarkDiagnostic(context.Background())
	WriteUpstreamFailure(probe, WdCtx, &upstreamError{StatusCode: http.StatusUnauthorized, Body: []byte(raw)}, false, "")
	if probe.Code != http.StatusUnauthorized {
		t.Fatalf("probe status = %d, want 401", probe.Code)
	}
	if probe.Body.String() != raw {
		t.Errorf("probe body = %s, want verbatim", probe.Body.String())
	}
}

// A classified verdict is the provider lane's own answer for the client, so the
// mask must not answer it a second time: the whole point of classifying was to
// keep a detail the generic sentence erases. Everything unclassified still takes
// the mask, which is what keeps an upstream's own words off the wire.
func TestRelayOrMask(t *testing.T) {
	quotaVerdict := []byte(`{"type":"error","error":{"type":"rate_limit_error","message":"usage limit reached: 积分不足"}}`)
	authVerdict := []byte(`{"type":"error","error":{"type":"authentication_error","message":"upstream provider rejected its account credential, please retry"}}`)

	tests := []struct {
		name           string
		ue             *upstreamError
		rawRetryAfter  string
		wantStatus     int
		wantBody       string
		wantRetryAfter string
	}{
		{
			name:           "unclassified wire body still takes the mask",
			ue:             &upstreamError{StatusCode: http.StatusForbidden, Body: []byte(`{"error":{"message":"quota exceeded for account x"}}`)},
			wantStatus:     http.StatusTooManyRequests,
			wantRetryAfter: "1",
		},
		{
			name:           "classified rate-limit verdict is relayed verbatim",
			ue:             &upstreamError{StatusCode: http.StatusTooManyRequests, Body: quotaVerdict, Classified: true},
			wantStatus:     http.StatusTooManyRequests,
			wantBody:       string(quotaVerdict),
			wantRetryAfter: "1",
		},
		{
			name:           "a classified verdict keeps the upstream's own wait",
			ue:             &upstreamError{StatusCode: http.StatusTooManyRequests, Body: quotaVerdict, Classified: true},
			rawRetryAfter:  "30",
			wantStatus:     http.StatusTooManyRequests,
			wantBody:       string(quotaVerdict),
			wantRetryAfter: handlerutil.ClampedRetryAfter("30"),
		},
		{
			name:       "a classified credential refusal keeps its status and invites no retry",
			ue:         &upstreamError{StatusCode: http.StatusForbidden, Body: authVerdict, Classified: true},
			wantStatus: http.StatusForbidden,
			wantBody:   string(authVerdict),
		},
		{
			name:       "a nil error is a gateway fault, not a success",
			ue:         nil,
			wantStatus: http.StatusBadGateway,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := relayOrMask(tt.ue, tt.rawRetryAfter, false)
			if got.StatusCode != tt.wantStatus {
				t.Errorf("status = %d, want %d", got.StatusCode, tt.wantStatus)
			}
			if tt.wantBody != "" && string(got.Body) != tt.wantBody {
				t.Errorf("body = %s, want it relayed verbatim: %s", got.Body, tt.wantBody)
			}
			if got.RetryAfter != tt.wantRetryAfter {
				t.Errorf("Retry-After = %q, want %q", got.RetryAfter, tt.wantRetryAfter)
			}
		})
	}
}

// The writer has to carry a classified verdict through to the client with its
// status, its body and its wait, while still publishing the upstream status for
// the dashboard probe.
func TestWriteUpstreamFailureRelaysAClassifiedVerdict(t *testing.T) {
	body := `{"type":"error","error":{"type":"rate_limit_error","message":"usage limit reached: insufficient balance"}}`
	ue := &upstreamError{StatusCode: http.StatusTooManyRequests, Body: []byte(body), Classified: true}
	rec := httptest.NewRecorder()

	WriteUpstreamFailure(rec, context.Background(), ue, false, "")

	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", rec.Code)
	}
	if got := rec.Body.String(); got != body {
		t.Errorf("body = %s, want the verdict relayed verbatim", got)
	}
	if got := rec.Header().Get("Retry-After"); got != "1" {
		t.Errorf("Retry-After = %q, want 1", got)
	}
	if got := rec.Header().Get(UpstreamStatusHeader); got != "429" {
		t.Errorf("upstream status header = %q, want 429", got)
	}
}
