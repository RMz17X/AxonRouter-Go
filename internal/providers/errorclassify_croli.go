package providers

import (
	"net/http"
	"strings"
)

// The croli2api bridge's failure vocabulary. Every branch is provider-scoped:
// the same words coming from any other provider must not pick these up.
//
// The important split is channel vs account. The bridge serves a shared Croli
// pool, so "no available channel" is the pool being down for that model — an
// account cooldown would retire a healthy bridge and, worse, never come back
// off a model the pool simply does not serve right now.
var (
	croliChannelMarkers = []string{
		"no available channel",
		"model_not_found",
		"model not found",
	}

	croliAuthMarkers = []string{
		"unauthorized",
		"invalid api key",
		"device key unusable",
		"unknown_device",
	}

	// The bridge signs every request; reaching upstream without that signature
	// answers access_denied "update Croli". Through the bridge it should not
	// happen at all, so when it does the request is misconfigured, not the
	// account — nothing to lock, nothing to retry.
	croliBypassMarkers = []string{
		"access_denied",
		"update croli",
	}
)

// classifyCroli answers the bridge's verdicts before the generic rules.
func classifyCroli(statusCode int, lowerError, provider string) (ErrorClassification, bool) {
	if ResolveAlias(provider) != CroliID {
		return ErrorClassification{}, false
	}
	// Lowercased here rather than trusted from the caller: the chat lane hands
	// in already-lowercased text, but tests and future callers should not have
	// to know that.
	lowerError = strings.ToLower(lowerError)

	// A channel that is down, or a model the pool does not serve: park the
	// model for a minute and let the fallback try elsewhere. Never the account.
	if statusCode == http.StatusServiceUnavailable || statusCode == http.StatusNotFound {
		for _, marker := range croliChannelMarkers {
			if strings.Contains(lowerError, marker) {
				return ErrorClassification{
					ShouldFallback: true,
					ModelScoped:    true,
					CooldownMs:     60 * 1000,
				}, true
			}
		}
	}

	// The bridge refused our credential: the key is wrong, or the account's
	// OAuth state expired (~24-30h per the bridge docs) and the bridge itself
	// is unauthenticated. Either way this connection cannot serve until the
	// operator re-logs the bridge.
	if statusCode == http.StatusUnauthorized {
		for _, marker := range croliAuthMarkers {
			if strings.Contains(lowerError, marker) {
				return ErrorClassification{
					ShouldFallback: true,
					DeactivateKey:  true,
					CooldownMs:     0,
				}, true
			}
		}
	}

	for _, marker := range croliBypassMarkers {
		if strings.Contains(lowerError, marker) {
			return ErrorClassification{
				ShouldFallback: false,
				CooldownMs:     0,
			}, true
		}
	}

	return ErrorClassification{}, false
}
