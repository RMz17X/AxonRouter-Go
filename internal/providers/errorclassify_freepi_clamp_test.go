package providers

import (
	"net/http"
	"testing"
)

// TestClassifyFreePiUnparsedStaysSeatScoped pins the F1 fix: a free-pi failure
// whose body carries no refusal envelope must never be classified by the generic
// rules, which answer 403 with an account-wide lock and 404 with the durable
// banned-account class — parking all seats because one response was unreadable.
func TestClassifyFreePiUnparsedStaysSeatScoped(t *testing.T) {
	bodies := []struct {
		name string
		body string
	}{
		{name: "edge html 403", body: "<html><body>403 Forbidden</body></html>"},
		{name: "plain text 404", body: "404 page not found"},
		{name: "envelope without a code", body: `{"error":{"message":"something went wrong"}}`},
		{name: "empty body", body: ""},
	}
	statuses := []int{
		http.StatusUnauthorized,
		http.StatusForbidden,
		http.StatusNotFound,
		http.StatusTooManyRequests,
		http.StatusBadGateway,
	}

	for _, s := range statuses {
		for _, b := range bodies {
			t.Run(http.StatusText(s)+"/"+b.name, func(t *testing.T) {
				cls := ClassifyErrorWithBody(s, b.body, []byte(b.body), 0, "free-pi")
				if !cls.ModelScoped {
					t.Fatalf("status %d with %q is not model-scoped: %+v", s, b.name, cls)
				}
				if cls.DeactivateKey {
					t.Fatalf("status %d with %q deactivates the key", s, b.name)
				}
				if cls.BannedAccount || cls.Exhausted {
					t.Fatalf("status %d with %q lands in the account class: %+v", s, b.name, cls)
				}
				if !cls.ShouldFallback {
					t.Fatalf("status %d with %q stops the chain instead of trying another seat", s, b.name)
				}
				if cls.CooldownMs <= 0 || cls.CooldownMs > 3600*1000 {
					t.Fatalf("status %d with %q has an out-of-range cooldown: %d ms", s, b.name, cls.CooldownMs)
				}
			})
		}
	}
}

// TestClassifyFreePiEnvelopeStillWins guards the other direction: a parsable
// envelope keeps its own verdict (a request-scoped code locks nothing), so the
// clamp did not swallow the provider's real answers.
func TestClassifyFreePiEnvelopeStillWins(t *testing.T) {
	body := []byte(`{"code":"context_too_long","message":"too long"}`)
	cls := ClassifyErrorWithBody(http.StatusBadRequest, string(body), body, 0, "free-pi")
	if cls.CooldownMs != 0 || cls.ShouldFallback || cls.ModelScoped {
		t.Fatalf("request-scoped envelope stopped being request-scoped: %+v", cls)
	}

	busy := []byte(`{"code":"model_at_capacity","message":"busy","retry_after_seconds":90}`)
	cls = ClassifyErrorWithBody(http.StatusTooManyRequests, string(busy), busy, 0, "free-pi")
	if !cls.ModelScoped || !cls.ShouldFallback || cls.CooldownMs != 91_000 {
		t.Fatalf("model_at_capacity verdict changed: %+v", cls)
	}
}
