package chat

import (
	"axonrouter/proxy/internal/log"
	"axonrouter/proxy/internal/providers"
	"context"
	"errors"
	"net/http"
	"time"
)

// tokenharborWaveBudget bounds one hedge wave. A wave that has not committed
// within this window is abandoned and a fresh set of accounts is tried; the
// 90s provider budget still bounds the whole request. Short retry windows
// need time to elapse, so exhausted tickets are revisited after cooldown.
const tokenharborWaveBudget = 6 * time.Second

// tokenharborRevisitAfter lets a hedge wheel come back to an account once its
// short retry lock has expired. Without it a 15s retry account is spent once
// and never re-tried inside the 90s budget, which is why long hedges used to
// die after walking the same pool a single time.
const tokenharborRevisitAfter = 20 * time.Second

// tokenharborRollingWindow is the free-tier allowance window TokenHarbor
// quotes in its 429 body. An account that spent the period's allowance is
// useless until the next rolling day; retrying it on an Hourly reset only
// burns proxy reputation and model-limit tickets.
const tokenharborRollingWindow = 7 * 24 * time.Hour

func tokenharborWaveTimeout(provider string) time.Duration {
	if providers.ResolveAlias(provider) == "tokenharbor" {
		return tokenharborWaveBudget
	}
	return 0
}

// executeHedgedWaves runs hedged waves over the provider's connections
// until one candidate commits, the candidate pool is walked, or the
// provider's shared admission budget runs out. A wave whose candidates
// all fail fast (instant 429s from a saturated queue) is followed
// immediately by the next wave of fresh connections — the tickets are
// ammunition — while a wave of silently queued candidates consumes the
// admission budget and ends the request with a retryable verdict.
// Used for TokenHarbor, whose free-tier queue makes a single sequential
// draw both slow and unreliable.
func (h *ChatHandler) executeHedgedWaves(
	ctx context.Context,
	w http.ResponseWriter,
	provider string,
	model string,
	requestedModel string,
	comboName string,
	body []byte,
	isStream bool,
	translateResponse bool,
	endpoint string,
	allConns []*ProviderConnection,
	hedgeDelay time.Duration,
	maxAttempts int,
) error {
	budget := h.HedgeAdmissionTimeout(provider)
	// One trip counter for the whole waves run: identical credential errors
	// stay identical across waves, so wave 3 must not re-walk what wave 1
	// already proved global.
	authTrips := newHedgeAuthFailFast()
	var deadline time.Time
	if budget > 0 {
		deadline = time.Now().Add(budget)
	}
	tried := make(map[string]time.Time, len(allConns))
	var lastErr error
	for wave := 0; ; wave++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		remaining := make([]*ProviderConnection, 0, len(allConns))
		for _, c := range allConns {
			if c == nil || time.Since(tried[c.ID]) < tokenharborRevisitAfter {
				continue
			}
			remaining = append(remaining, c)
		}
		candidates := h.pickHedgeCandidates(remaining, provider, model, maxAttempts)
		if len(candidates) == 0 {
			if budget > 0 && len(tried) > 0 && time.Now().Before(deadline) {
				wait := time.Duration(0)
				for _, at := range tried {
					if d := tokenharborRevisitAfter - time.Since(at); d > wait {
						wait = d
					}
				}
				if wait > 0 {
					timer := time.NewTimer(wait)
					select {
					case <-timer.C:
					case <-ctx.Done():
						timer.Stop()
						return ctx.Err()
					}
					continue
				}
			}
			if lastErr != nil {
				return lastErr
			}
			// Nothing was ever launched (e.g. every connection is
			// model-locked): never report success for a request nobody
			// served — return a real error so the caller falls through
			// to the sequential path's lock/wait semantics.
			return &upstreamError{
				StatusCode: http.StatusServiceUnavailable,
				Body:       []byte(`{"error":{"message":"no eligible upstream connections available, please retry","type":"server_error","code":"upstream_unavailable"}}`),
			}
		}
		for _, c := range candidates {
			tried[c.ID] = time.Now()
		}
		var waveTimeout time.Duration
		if budget > 0 {
			waveTimeout = time.Until(deadline)
			if wt := tokenharborWaveTimeout(provider); wt > 0 && waveTimeout > wt {
				waveTimeout = wt
			}
			if waveTimeout <= 0 {
				return &admissionTimeoutError{ue: &upstreamError{
					StatusCode: http.StatusTooManyRequests,
					Body:       []byte(`{"error":{"message":"Upstream admission timed out: no candidate produced output within the admission budget, please retry","type":"server_error","code":"upstream_unavailable"}}`),
				}}
			}
		}
		log.InfoCtx(ctx, "hedging", "hedged wave dispatch",
			"provider", provider, "model", model, "wave", wave, "candidates", len(candidates))
		err := h.executeHedged(ctx, w, provider, model, requestedModel, comboName, body, isStream, translateResponse, endpoint, candidates, hedgeDelay, maxAttempts, waveTimeout, authTrips)
		if err == nil {
			return nil
		}
		if authTrips.tripped() {
			// The shared counter already proved the credential failures
			// are a global upstream condition: stop the waves run here
			// instead of re-walking the pool one tripping wave at a time.
			// The caller falls through to the sequential loop, so the
			// request still gets the standing per-account handling.
			return err
		}
		if isAdmissionTimeout(err) {
			if tokenharborWaveTimeout(provider) > 0 && time.Now().Before(deadline) {
				// This wave's tickets never got admitted. Keep the provider
				// verdict as a fallback but spend the remaining budget on a
				// fresh slice of the very large account pool.
				lastErr = err
				continue
			}
			return err
		}
		// Identical-failure classes: every remaining candidate would
		// fail the same way, so stop instead of walking the pool.
		var ue *upstreamError
		if errors.As(err, &ue) && (providers.IsModelFitError(ue.StatusCode, ue.Body) ||
			providers.IsUnsupportedMediaError(ue.StatusCode, ue.Body) ||
			providers.IsModelConcurrencyError(ue.StatusCode, ue.Body)) {
			return err
		}
		lastErr = err
		if budget <= 0 {
			// No admission budget: a single wave is the whole policy
			// (the standing behaviour for every other provider).
			return lastErr
		}
	}
}
