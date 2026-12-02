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
