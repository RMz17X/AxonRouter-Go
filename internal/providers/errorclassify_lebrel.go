package providers

import (
	"net/http"
	"strings"
)

// The Lebrel bridge's failure vocabulary. Every branch is provider-scoped:
// the same words coming from any other provider must not pick these up.
//
// The important split is model vs account. The bridge serves a pool of
// session-cookie accounts against one upstream, and its refusals have two
// distinct causes:
//
//   - the free endpoint does not carry the requested model (the upstream
//     marks it `selectable: false` while its free window is closed). That is
//     a property of the model, so the model is parked — never the account.
//   - every account in the pool is out of turns (20/day/account, reset at
//     00:00 UTC). That is a property of the pool, so the model is parked for
//     longer, but no account is retired either: the accounts come back at the
//     daily reset.
var (
	// The bridge refuses a model the upstream does not serve on the free
	// endpoint. The bridge answers 404 for it, so the model is parked and
	// the request may fall through to another provider.
	lebrelModelMarkers = []string{
		"model_not_allowed",
		"model not allowed",
		"not available on this encrypted endpoint",
		"does not serve lebrel/",
	}

	// The pool is exhausted. Every account has spent its 20 turns for the
	// day; the reset is at 00:00 UTC, so the cooldown runs to the next reset
	// rather than a minute.
	lebrelExhaustedMarkers = []string{
		"all_accounts_exhausted",
		"all accounts are exhausted",
		"all lebrel accounts are exhausted",
		// The picture lane's own vocabulary: the daily picture allowance
		// (20/day/account) is spent on every account in the pool. It is the
		// same condition as the chat turns being spent — the reset is at
		// 00:00 UTC either way — so it is classified the same way.
		"pictures_day_used",
		"all lebrel accounts are out of pictures",
	}

	// The bridge refused our credential: the bridge key does not match the
	// one the bridge was started with. The connection cannot serve until the
	// operator re-keys it — nothing to lock, nothing to retry.
	lebrelAuthMarkers = []string{
		"invalid_api_key",
		"invalid api key",
		"invalid bridge key",
		"unauthorized",
	}

	// The bridge could not sign any account in: the pool's sessions all
	// expired and the re-login failed. The accounts are fine, the bridge's
	// credentials are not — so the connection is retired rather than the
	// accounts.
	lebrelReloginMarkers = []string{
		"lebrel re-login failed",
		"re-login failed",
	}
)

// classifyLebrel answers the bridge's verdicts before the generic rules.
func classifyLebrel(statusCode int, lowerError, provider string) (ErrorClassification, bool) {
	if ResolveAlias(provider) != LebrelID {
		return ErrorClassification{}, false
	}
	// Lowercased here rather than trusted from the caller: the chat lane hands
	// in already-lowercased text, but tests and future callers should not have
	// to know that.
	lowerError = strings.ToLower(lowerError)

	// A model the free endpoint does not carry: park the model and let the
	// fallback try elsewhere. Never the account — every account in the pool
	// gets the same refusal, and retiring them would empty the pool for a
	// reason that has nothing to do with them.
	if statusCode == http.StatusNotFound {
		for _, marker := range lebrelModelMarkers {
			if strings.Contains(lowerError, marker) {
				return ErrorClassification{
					ShouldFallback: true,
					ModelScoped:    true,
					CooldownMs:     60 * 1000,
				}, true
			}
		}
	}

	// Every account is out of turns until the daily reset. Park the model,
	// not the accounts: they come back at 00:00 UTC.
	if statusCode == http.StatusBadGateway {
		for _, marker := range lebrelExhaustedMarkers {
			if strings.Contains(lowerError, marker) {
				return ErrorClassification{
					ShouldFallback: true,
					ModelScoped:    true,
					CooldownMs:     60 * 60 * 1000,
				}, true
			}
		}
	}

	// The bridge refused our credential: the key is wrong, or the account's
	// OAuth state expired and the bridge itself is unauthenticated. Either
	// way this connection cannot serve until the operator re-keys it.
	if statusCode == http.StatusUnauthorized {
		for _, marker := range lebrelAuthMarkers {
			if strings.Contains(lowerError, marker) {
				return ErrorClassification{
					ShouldFallback: true,
					DeactivateKey:  true,
					CooldownMs:     0,
				}, true
			}
		}
	}

	// The pool's sessions all expired and the bridge could not sign any of
	// them back in. The bridge is running with stale credentials — retire
	// the connection, not the accounts.
	if statusCode == http.StatusUnauthorized || statusCode == http.StatusBadGateway {
		for _, marker := range lebrelReloginMarkers {
			if strings.Contains(lowerError, marker) {
				return ErrorClassification{
					ShouldFallback: true,
					DeactivateKey:  true,
					CooldownMs:     0,
				}, true
			}
		}
	}

	return ErrorClassification{}, false
}
