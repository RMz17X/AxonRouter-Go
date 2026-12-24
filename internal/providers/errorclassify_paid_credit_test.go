package providers

import (
	"net/http"
	"testing"
)

// The paid-credit refusal is an account-level credit exhaustion.
//
// "This model requires paid credit and is not available on the free layer."
// says the ACCOUNT's plan cannot serve the model. Other accounts of the pool
// still carry the paid tier, so the account is parked on the quota cooldown
// and the request rotates — the account is never disabled, because a plan
// that cannot pay comes back with the tier, unlike a dead credential.
func TestClassifyErrorPaidCreditParksTheAccount(t *testing.T) {
	const message = "This model requires paid credit and is not available on the free layer."
	cls := ClassifyErrorForProvider(http.StatusBadRequest, message, 0, "opencode")
	if !cls.ShouldFallback {
		t.Errorf("ShouldFallback = false, want true: the request must rotate to the next account")
	}
	if cls.CooldownMs != QuotaExhaustedCooldownMs {
		t.Errorf("CooldownMs = %d, want %d (one hour)", cls.CooldownMs, QuotaExhaustedCooldownMs)
	}
	if cls.DeactivateKey {
		t.Error("DeactivateKey = true, want false: a short plan is not a dead credential")
	}
	if cls.BannedAccount {
		t.Error("BannedAccount = true, want false: the account is parked, not banned")
	}
}

// The second spelling of the same verdict is the same class, and the verdict
// does not depend on the status the upstream sent it with.
func TestClassifyErrorPaidCreditFreeLayerSpelling(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusForbidden, http.StatusServiceUnavailable} {
		cls := ClassifyErrorForProvider(status, "This model is not available on the free layer.", 0, "opencode")
		if !cls.ShouldFallback {
			t.Errorf("status %d: ShouldFallback = false, want true", status)
		}
		if cls.CooldownMs != QuotaExhaustedCooldownMs {
			t.Errorf("status %d: CooldownMs = %d, want %d (one hour)", status, cls.CooldownMs, QuotaExhaustedCooldownMs)
		}
		if cls.DeactivateKey {
			t.Errorf("status %d: DeactivateKey = true, want false", status)
		}
	}
}

// A revoked grant still classifies as a dead credential.
//
// The paid-credit matcher must not swallow it: the banned-account class
// (24h, durable) is a different verdict from the paid-credit park, and an
// account whose grant was revoked must not come back with a one-hour timer.
func TestClassifyErrorPaidCreditKeepsRevokedGrantDead(t *testing.T) {
	cls := ClassifyErrorForProvider(http.StatusUnauthorized, "invalid_grant", 0, "opencode")
	if !cls.BannedAccount {
		t.Error("BannedAccount = false, want true: a revoked grant stays a dead credential")
	}
	if cls.CooldownMs == QuotaExhaustedCooldownMs {
		t.Errorf("CooldownMs = %d, want the paid-credit cooldown to be reserved for the paid-credit verdict", cls.CooldownMs)
	}
}

// A plain 400 validation error stays request-scoped.
//
// Every account would answer it the same way, so nothing is parked and there
// is no rotation: the request is at fault, not the account.
func TestClassifyErrorPaidCreditKeepsValidationErrorRequestScoped(t *testing.T) {
	cls := ClassifyErrorForProvider(http.StatusBadRequest, "invalid request: messages must not be empty", 0, "opencode")
	if cls.ShouldFallback {
		t.Error("ShouldFallback = true, want false: a validation refusal is the request's fault")
	}
	if cls.CooldownMs != 0 {
		t.Errorf("CooldownMs = %d, want 0 for a request-scoped refusal", cls.CooldownMs)
	}
	if cls.DeactivateKey {
		t.Error("DeactivateKey = true, want false")
	}
}
