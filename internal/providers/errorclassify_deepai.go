package providers

import (
	"net/http"
	"strings"
)

// classifyDeepAIAuth handles DeepAI Code's 401 `auth_required` refusal.
//
// The body is `{"error":{"type":"auth_required","code":"auth_required",
// "message":"Sign in to DeepAI to use DeepAI Code."}}`. The generic auth
// markers say "unauthorized"/"auth failed"/"invalid api key", so this verdict
// used to fall through to a 60s cooldown: the account stayed active, was drawn
// again on the next request, and a whole pool of dead sessions burned ten
// attempts before the client saw a 401. A session that answers auth_required
// needs the operator to sign in again, so deactivate it on the first verdict
// and let the selector rotate to a healthy account.
func classifyDeepAIAuth(statusCode int, lowerError string, provider string) (ErrorClassification, bool) {
	if provider != "deepai" || statusCode != http.StatusUnauthorized {
		return ErrorClassification{}, false
	}
	if !strings.Contains(lowerError, "auth_required") &&
		!strings.Contains(lowerError, "auth required") &&
		!strings.Contains(lowerError, "sign in to deepai") {
		return ErrorClassification{}, false
	}
	return ErrorClassification{
		ShouldFallback: true,
		DeactivateKey:  true,
	}, true
}

// The rest of the DeepAI Code lane's refusal vocabulary, from the shipped
// client (`deepAIAccountRejectionCode` in DeepAI-Code 0.3.58). Each verdict is
// about something other than "this credential is dead", and the generic rules
// read all of them as a one-minute throttle on a healthy account.
var (
	// The lane's version guard. Nothing about the account: our build sends a
	// header outside the range upstream accepts, so every account behind this
	// gateway fails identically. Parking or deactivating keys here is what
	// turns one stale build into a pool-wide outage.
	deepAILaneVersionMarkers = []string{"lane_version_unsupported"}

	// The sign-in behind the session was revoked and the lane's own check-in
	// was refused. The operator has to sign in again, exactly like
	// auth_required.
	deepAISessionRevokedMarkers = []string{"check_in_refused"}

	// The credential is valid; the host or network it arrives from is already
	// bound to a different account. Only the operator can clear the binding, so
	// the connection parks instead of being drawn again on every request.
	deepAIBindingMarkers = []string{"machine_bound", "network_bound"}

	// The model needs a paid seat, or the free theos that pay for it are
	// spent. The rest of the catalogue is unaffected.
	deepAIModelGateMarkers = []string{"pro_required", "theos_exhausted", "theos_insufficient"}
)

func classifyDeepAILane(statusCode int, lowerError, provider string) (ErrorClassification, bool) {
	switch ResolveAlias(provider) {
	case "deepai", "deepai-free":
	default:
		return ErrorClassification{}, false
	}
	lowerError = strings.ToLower(lowerError)

	if statusCode == http.StatusUpgradeRequired || containsAny(lowerError, deepAILaneVersionMarkers) {
		return ErrorClassification{ShouldFallback: true}, true
	}
	if containsAny(lowerError, deepAISessionRevokedMarkers) {
		return ErrorClassification{ShouldFallback: true, DeactivateKey: true}, true
	}
	if containsAny(lowerError, deepAIBindingMarkers) {
		return ErrorClassification{ShouldFallback: true, CooldownMs: cooldownBannedAccount}, true
	}
	if containsAny(lowerError, deepAIModelGateMarkers) {
		return ErrorClassification{
			ShouldFallback: true,
			ModelScoped:    true,
			CooldownMs:     cooldownBannedAccount,
			Exhausted:      true,
		}, true
	}
	return ErrorClassification{}, false
}

func containsAny(haystack string, markers []string) bool {
	for _, marker := range markers {
		if strings.Contains(haystack, marker) {
			return true
		}
	}
	return false
}
