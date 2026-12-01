package providers

import "strings"

// spentCredentialMarkers are the sentences a provider uses when the credential
// itself is finished: the balance is empty, the key was revoked, or the account
// has no credit left. They describe durable state — waiting does not fix them —
// so the connection leaves routing instead of being retried with a cooldown.
var spentCredentialMarkers = []string{
	"insufficient_quota",
	"insufficient quota",
	"available tokens exhausted",
	"token quota exhausted",
	"quota exceeded",
	"insufficient credit",
	"insufficient_balance",
	"insufficient balance",
	"credit balance is too low",
	"payment required",
	"invalid_api_key",
	"invalid api key",
	"api key not valid",
	"incorrect api key",
	"account is deactivated",
}

// classifySpentCredential recognises a dead credential, whatever provider sent
// it. `402 Payment Required` is the one status that means "this account cannot
// pay" on its own; the marker list covers providers that answer 401/403 with a
// sentence instead of a status.
//
// This replaces per-provider hardcoding (the dahl branch in the chat fallback did
// exactly this for one provider): the rule belongs to the shape of the failure,
// not to a company name.
func classifySpentCredential(statusCode int, lowerError string, provider string) (ErrorClassification, bool) {
	// A provider with its own credential policy keeps it. minimax-code answers
	// 402 for a plan that resets, so its rule is "park for the reset window",
	// not "disable the account" — a difference no generic marker list can know.
	// Listing it here makes that explicit instead of leaving the outcome to the
	// order in which classifiers happen to run.
	if ownsCredentialPolicy(provider) {
		return ErrorClassification{}, false
	}
	// A 402 that names insufficient account funds is model-scoped, not spent:
	// on providers serving tiered models the account may still pay for other
	// tiers, so only the model is parked (see isModelScopedError in the chat
	// fallback, which pins this carve-out). The classifier runs first and its
	// DeactivateKey verdict would otherwise make that carve-out unreachable.
	// The exception mirrors the carve-out: "credits are exhausted" / "spending
	// limit" means the balance itself is gone, so the generic rule applies.
	if statusCode == 402 && isModelScopedFundsText(lowerError) {
		return ErrorClassification{}, false
	}
	if statusCode == 402 {
		return spentCredentialVerdict(), true
	}
	if statusCode != 401 && statusCode != 403 {
		return ErrorClassification{}, false
	}
	for _, marker := range spentCredentialMarkers {
		if strings.Contains(lowerError, marker) {
			return spentCredentialVerdict(), true
		}
	}
	return ErrorClassification{}, false
}

// isModelScopedFundsText mirrors the 402 carve-out in isModelScopedError
// (chat fallback): insufficient account funds on a tiered-model provider parks
// the model, it does not retire the connection — unless the text also says the
// credits themselves are exhausted or a spending limit was hit.
func isModelScopedFundsText(lowerError string) bool {
	if !strings.Contains(lowerError, "insufficient account funds") &&
		!strings.Contains(lowerError, "insufficient funds") {
		return false
	}
	return !strings.Contains(lowerError, "credits are exhausted") &&
		!strings.Contains(lowerError, "spending limit")
}

// ownedCredentialPolicy names the providers whose credential verdicts are decided
// by their own classifier (see errorclassify_minimax_code.go). They are skipped
// here even when a generic marker would match.
var ownedCredentialPolicy = map[string]bool{
	"minimax-code":        true,
	"minimax-code-global": true,
	"free-pi":             true,
}

func ownsCredentialPolicy(provider string) bool {
	return ownedCredentialPolicy[ResolveAlias(provider)]
}

// spentCredentialVerdict keeps the connection out of routing. CooldownMs stays 0:
// the account is disabled, not parked, and a cooldown on a disabled row would
// suggest it recovers by waiting.
func spentCredentialVerdict() ErrorClassification {
	return ErrorClassification{
		ShouldFallback: true,
		DeactivateKey:  true,
		Exhausted:      true,
	}
}
