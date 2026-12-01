package chat

import (
	"context"
	"errors"
	"net/http"
	"time"

	"axonrouter/proxy/internal/log"
	"axonrouter/proxy/internal/providers"
)

// recordHedgeCandidateFailure updates locks or error records for a failing hedge candidate.
func (h *ChatHandler) recordHedgeCandidateFailure(ctx context.Context, provider, model, connID string, err error) {
	if err == nil || connID == "" {
		return
	}
	var ue *upstreamError
	if !errors.As(err, &ue) {
		return
	}
	// One parse for every branch below: extractErrorText unmarshals the whole
	// body, and the old chain re-parsed it once per predicate.
	errText := extractErrorText(ue.Body)
	if providers.IsGonkaNode(provider) && providers.IsModelConcurrencyError(ue.StatusCode, ue.Body) {
		RecordGonkaModelConcurrencyBlocked(provider, model, 10*time.Second)
		log.WarnCtx(ctx, "hedging", "Gonka model concurrency saturated, cooling down model",
			"provider", provider, "model", model, "cooldown", (10 * time.Second).String())
		return
	}
	if providers.IsTokenHarborEmailVerificationRequired(errText) {
		if h.Repo != nil {
			_ = h.Repo.DisableConnectionWithReason(connID, ue.StatusCode, "Disabled by provider error policy: "+errText)
		}
		log.WarnCtx(ctx, "hedging", "candidate email unverified, disabling connection",
			"conn", connID, "provider", provider, "model", model)
		return
	}
	if providers.IsTokenHarborFreeModelsConsentRequired(errText) {
		// The account is healthy but the operator never confirmed free-model
		// data sharing, so every free model answers 403 until that click.
		// Park the account for the consent cooldown instead of letting each
		// hedged wave spend another ticket on it.
		if h.Repo != nil {
			until := time.Now().UTC().Add(providers.TokenHarborFreeModelsConsentCooldown)
			_ = h.Repo.LockConnectionRateLimit(connID, until, 0, ue.StatusCode, errText)
		}
		log.WarnCtx(ctx, "hedging", "candidate free-model consent missing, parking account",
			"conn", connID, "provider", provider, "model", model,
			"cooldown", providers.TokenHarborFreeModelsConsentCooldown.String())
		return
	}
	if providers.ResolveAlias(provider) == "tokenharbor" && providers.IsTokenHarborModelGone(ue.StatusCode, ue.Body) {
		h.recordModelDeprecation(ctx, provider, model, connID, ue)
		return
	}
	if providers.ResolveAlias(provider) == "tokenharbor" && providers.IsModelConcurrencyError(ue.StatusCode, ue.Body) {
		cooldownSec := 30
		lockKey := canonicalLockModel(provider, model)
		if h.Repo != nil {
			_ = h.Repo.LockConnectionModel(connID, lockKey, cooldownSec, 1)
			_ = h.Repo.RecordConnectionScopedError(connID, model, "chat", ue.StatusCode, errText, 1)
		}
		log.WarnCtx(ctx, "hedging", "candidate concurrency saturated, locking model on connection",
			"conn", connID, "provider", provider, "model", model, "cooldownSec", cooldownSec)
		return
	}
	if ue.StatusCode == http.StatusTooManyRequests {
		if h.Repo != nil {
			_ = h.Repo.RecordConnectionScopedError(connID, model, "chat", ue.StatusCode, errText, 1)
		}
		if providers.ResolveAlias(provider) == "tokenharbor" && h.Repo != nil {
			// TokenHarbor returns a concrete retry window in the 429
			// body. Hedged candidates bypass the sequential retry loop,
			// so without this lock the next request spends another
			// ticket on the same account while it is still throttled.
			var dur time.Duration
			var ok bool
			if providers.IsTokenHarborFreeAllowanceExhausted(errText) {
				dur, ok = tokenharborRollingWindow, true
			} else {
				dur, ok = parseRetryAfterHeader(ue.Header.Get("Retry-After"))
			}
			if !ok || dur <= 0 {
				dur, ok = extractResetDuration(ue.Body)
			}
			if dur > 0 {
				cooldownSec := ceilSeconds(dur)
				lockKey := canonicalLockModel(provider, model)
				_ = h.Repo.LockConnectionModel(connID, lockKey, cooldownSec, 1)
				if lockKey != model {
					_ = h.Repo.LockConnectionModel(connID, model, cooldownSec, 1)
				}
				log.WarnCtx(ctx, "hedging", "candidate rate limited, locking retry window",
					"conn", connID, "provider", provider, "model", model,
					"cooldownSec", cooldownSec)
			}
		}
	}
}
