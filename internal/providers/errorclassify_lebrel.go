package providers

import (
	"net/http"
	"strings"
	"time"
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

	// The upstream refused our credential: the bridge key does not match the
	// one the bridge was started with. The connection cannot serve until the
	// operator re-keys it — nothing to lock, nothing to retry.
	lebrelAuthMarkers = []string{
		"invalid_api_key",
		"invalid api key",
		"invalid bridge key",
		"unauthorized",
	}

	// One account in the pool ran out of credit.
	//
	// The balance belongs to ONE account: the upstream answers
	// "Insufficient credit balance to reserve this request" for the account
	// that tried to spend, and the other accounts still have their balance.
	// So the account is parked until the daily reset and the request
	// rotates on — the pool CONNECTION is never disabled, because one
	// account's empty balance says nothing about the connection's key.
	//
	// The generic spent-credential rules answer 402 and 401/403 credit text
	// with DeactivateKey, which retires the whole connection over one
	// account's balance. That is what this branch replaces.
	lebrelCreditMarkers = []string{
		"insufficient credit",
		"insufficient balance",
		"insufficient_quota",
		"insufficient quota",
	}

	// The bridge could not sign any account in: the pool's sessions all
	// expired and the re-login failed. The accounts are fine, the bridge's
	// credentials are not — so the connection is retired rather than the
	// accounts.
	lebrelReloginMarkers = []string{
		"lebrel re-login failed",
		"re-login failed",
	}

	// The upstream refused the REQUEST: its agent route answered
	// `agent_request_failed` for a conversation shape it will not accept.
	//
	// This is neither the model nor the account nor the credential — every
	// account gets the same refusal for the same request — so nothing is
	// parked and the connection is not retired. The request is at fault, and
	// the lane's own folding (see internal/lebrel.NormalizeOpenAIMessages) is
	// what keeps requests out of this state in the first place.
	lebrelRequestMarkers = []string{
		"agent_request_failed",
		"agent request could not be completed",
	}
)

// lebrelDailyResetCooldownMs is how long a lebrel account stays parked
// after it spent its daily allowance.
//
// The upstream resets the chat and picture allowances at 00:00 UTC, so the
// park runs to the next UTC midnight. The instant is computed rather than
// guessed: a fixed "one hour" park made the account come back at the wrong
// time — either before the reset, where it burned a turn on a refusal, or
// long after it, where the operator's pool looked smaller than it was.
//
// The value is capped at 24h so a clock skew cannot park an account for
// days; the account comes back the next day either way.
func lebrelDailyResetCooldownMs() int {
	now := time.Now().UTC()
	reset := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).Add(24 * time.Hour)
	ms := reset.Sub(now).Milliseconds()
	if ms < 0 {
		ms = 24 * 60 * 60 * 1000
	}
	return int(ms)
}

// classifyLebrel answers the bridge's verdicts before the generic rules.
func classifyLebrel(statusCode int, lowerError, provider string) (ErrorClassification, bool) {
	if ResolveAlias(provider) != LebrelID {
		return ErrorClassification{}, false
	}
	// Lowercased here rather than trusted from the caller: the chat lane hands
	// in already-lowercased text, but tests and future callers should not have
	// to know that.
	lowerError = strings.ToLower(lowerError)

	// An account ran out of credit. The branch comes FIRST: the refusal
	// arrives as 402 and as 403, and both statuses are claimed by a later
	// branch — the 403 would be read as a dead session, and the generic
	// spent-credential rules would retire the whole connection.
	//
	// The verdict parks the ACCOUNT until the daily reset and never retires
	// the connection: the balance belongs to one account, and the other
	// accounts in the pool still have theirs. The request rotates on.
	for _, marker := range lebrelCreditMarkers {
		if strings.Contains(lowerError, marker) {
			return ErrorClassification{
				ShouldFallback: true,
				Exhausted:      true,
				CooldownMs:     lebrelDailyResetCooldownMs(),
				DeactivateKey:  false,
				ModelScoped:    false,
			}, true
		}
	}

	// The upstream refused the REQUEST. Nothing is parked: the refusal says
	// nothing about the model, the account or the credential, so a cooldown
	// here would take a working connection out of service over a request the
	// client can fix by changing what it sends.
	//
	// The check comes FIRST among the 4xx branches: the refusal is a 400, and
	// a 400 that matched a later branch would park the wrong thing.
	for _, marker := range lebrelRequestMarkers {
		if strings.Contains(lowerError, marker) {
			return ErrorClassification{ShouldFallback: false}, true
		}
	}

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

	// Every account is out of turns until the daily reset. Park the ACCOUNT,
	// not the model.
	//
	// The account is a row now — one session account per connection — and
	// the allowance resets at 00:00 UTC, so the park runs to the next UTC
	// midnight and not to "now plus an hour". The old one-hour park was a
	// guess that made the account come back at the wrong time: it either
	// stayed out of rotation after the reset, or it came back before the
	// reset and burned a turn on a refusal.
	//
	// The MODEL is not parked: the free endpoint still serves it, and every
	// other account in the pool can answer with it.
	if statusCode == http.StatusBadGateway {
		for _, marker := range lebrelExhaustedMarkers {
			if strings.Contains(lowerError, marker) {
				return ErrorClassification{
					ShouldFallback: true,
					Exhausted:      true,
					CooldownMs:     lebrelDailyResetCooldownMs(),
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
