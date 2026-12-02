package providers

import (
	"net/http"
	"strings"
)

// Freebuff refusals that are not about the request or the payload.
//
// The executor already recognises the three session-shaped answers (428, 409,
// 410) inside its own call path, but the dashboard probe, the combo fallback and
// the client-facing mask all run through the generic classifier. Without a
// provider rule, a banned account kept being routed until something else
// disabled it, and a waiting room parked nothing at all.
var (
	// A ban is the account's own state: no retry, no second model, no cooldown
	// that waiting fixes.
	freebuffBanMarkers = []string{
		`"banned"`,
		`"account_banned"`,
		`"account_suspended"`,
		`"tos_violation"`,
	}

	// A 401 saying the token is invalid is the account being dead, not the
	// client's own key: the dashboard probe already reads it that way
	// (probeFreebuff: "Invalid token or expired"). Without this, the account
	// stayed active and every later request paid the same round trip.
	freebuffDeadTokenMarkers = []string{
		// The service's 401 carries `error:"unauthorized"` and the sentence in
		// `message`; extractErrorText keeps the short code, so both spellings
		// have to be recognised.
		"unauthorized",
		"invalid api key",
		"invalid token",
		"token expired",
		"token_expired",
	}

	// The waiting room and the per-model lock both resolve on their own, and
	// both are about the seat the account holds right now, not about the payer.
	freebuffSeatMarkers = []string{
		"waiting_room_required",
		"model_locked",
	}

	// The country gate is permanent for this egress and account pair, but it is
	// not the credential being spent: a different pool can serve the same model.
	freebuffRegionMarkers = []string{
		"country_blocked",
		"country_not_supported",
		"region_not_supported",
	}
)

// classifyFreebuff answers Freebuff's own verdicts before the generic rules see
// them. Provider-scoped by construction: every branch returns early for any
// other provider.
func classifyFreebuff(statusCode int, lowerError, provider string) (ErrorClassification, bool) {
	if ResolveAlias(provider) != "freebuff" {
		return ErrorClassification{}, false
	}

	for _, marker := range freebuffBanMarkers {
		if freebuffBanStatus(statusCode) && strings.Contains(lowerError, marker) {
			return ErrorClassification{
				ShouldFallback: true,
				DeactivateKey:  true,
				BannedAccount:  true,
				CooldownMs:     0,
			}, true
		}
	}

	if statusCode == http.StatusUnauthorized {
		for _, marker := range freebuffDeadTokenMarkers {
			if strings.Contains(lowerError, marker) {
				return ErrorClassification{
					ShouldFallback: true,
					DeactivateKey:  true,
					CooldownMs:     0,
				}, true
			}
		}
	}

	for _, marker := range freebuffSeatMarkers {
		if strings.Contains(lowerError, marker) {
			return ErrorClassification{
				ShouldFallback: true,
				ModelScoped:    true,
				CooldownMs:     60 * 1000,
			}, true
		}
	}

	for _, marker := range freebuffRegionMarkers {
		if strings.Contains(lowerError, marker) {
			return ErrorClassification{
				ShouldFallback: true,
				ModelScoped:    true,
				CooldownMs:     30 * 60 * 1000,
			}, true
		}
	}

	return ErrorClassification{}, false
}

// freebuffBanStatus guards against a body that merely mentions the word
// "banned" in prose on a success-shaped status: only a refusal can ban.
func freebuffBanStatus(statusCode int) bool {
	switch statusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return true
	}
	return false
}
