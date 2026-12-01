package chat

import (
	"context"
	"net/http"
	"testing"
	"time"

	"axonrouter/proxy/internal/handlerutil"
	"axonrouter/proxy/internal/providers"
	"axonrouter/proxy/internal/resilience"
)

// A dashboard diagnostic probe must never be answered by the breaker: its
// purpose is to test whether the provider recovered, and a breaker verdict
// in its place (a synthesized 503 no upstream produced) leaves the operator
// no way to probe an open breaker back to health.
func TestResilienceAdmitBypassesDiagnosticProbe(t *testing.T) {
	provider := "test-" + t.Name()
	resilience.ResetAllBreakers()
	resilience.ResetSemaphores()
	t.Cleanup(func() {
		resilience.ResetAllBreakers()
		resilience.ResetSemaphores()
	})

	cfg := &providers.ProviderConfig{
		BaseURL:    "https://upstream.example/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	}
	h := &ChatHandler{Resilience: resilience.NewController(
		resilience.BreakerOptions{ResetTimeout: time.Minute},
		resilience.SemaphoreOptions{MaxConcurrency: 4, Timeout: 2 * time.Second},
	)}

	// Trip the breaker: report provider-level failures until admission
	// refuses, without assuming a threshold.
	tripped := false
	for i := 0; i < 50; i++ {
		if _, ok := h.resilienceAdmit(context.Background(), provider, cfg); !ok {
			tripped = true
			break
		}
		h.Resilience.ReportFailure(provider, "acct", "", func() {}, http.StatusBadGateway)
	}
	if !tripped {
		t.Fatal("could not trip the breaker with 50 provider-level failures")
	}

	if _, ok := h.resilienceAdmit(context.Background(), provider, cfg); ok {
		t.Fatal("expected the open breaker to refuse a normal request")
	}

	probeCtx := handlerutil.MarkDiagnostic(context.Background())
	release, ok := h.resilienceAdmit(probeCtx, provider, cfg)
	if !ok {
		t.Fatal("diagnostic probe must bypass an open breaker — it is the tool that tests recovery")
	}
	if release == nil {
		t.Fatal("probe bypass must still return a callable release")
	}
	release()
}
