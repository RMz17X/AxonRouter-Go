package chat

import (
	"axonrouter/proxy/internal/db"
	"axonrouter/proxy/internal/handlerutil"
	"axonrouter/proxy/internal/headroom"
	"axonrouter/proxy/internal/log"
	"axonrouter/proxy/internal/middleware"
	"axonrouter/proxy/internal/observ"
	"axonrouter/proxy/internal/providers"
	"axonrouter/proxy/internal/proxy/executor"
	"axonrouter/proxy/internal/proxy/smart"
	"axonrouter/proxy/internal/thinking"
	"axonrouter/proxy/internal/tokensaver"
	"axonrouter/proxy/internal/tracing"
	"axonrouter/proxy/internal/translator"
	"axonrouter/proxy/internal/usagetracker"
	"bytes"
	"context"
	"crypto/sha256"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	internalproxy "axonrouter/proxy/internal/proxy"
)

// StatusClientClosedRequest is the canonical HTTP status for client connection aborts (nginx 499).
const StatusClientClosedRequest = 499

// clientClosedBody is the JSON body that travels with StatusClientClosedRequest.
// Single-sourced so the combo and account-fallback paths cannot drift apart.
const clientClosedBody = `{"error":{"message":"client closed request","type":"client_closed_request","code":499}}`

// borrowZenKeyForGo returns the identity and key of an active opencode-zen
// connection for the paid go lane, which shares the same backend account.
// Only used when no go connection exists at all; resolution goes through the
// standard connection path so health, stickiness and token refresh apply.
func (h *ChatHandler) borrowZenKeyForGo(ctx context.Context, model string) (connID, connName, connEmail, apiKey string, err error) {
	zenConns, err := h.Repo.GetProviderConnections("opencode-zen", true)
	if err != nil {
		return "", "", "", "", err
	}
	for _, c := range zenConns {
		connObj, connData, err := h.getBestConnectionWithContext(ctx, "opencode-zen", c.ID, nil, model)
		if err != nil || connObj == nil || connData == nil {
			continue
		}
		if apiKey := extractAPIKey(connData); apiKey != "" {
			return connObj.ID, connObjName(connObj), connObjEmail(connObj), apiKey, nil
		}
	}
	return "", "", "", "", fmt.Errorf("no active opencode-zen connection with an API key")
}

// handleAccountFallback attempts to forward a request with automatic account fallback.
func (h *ChatHandler) handleAccountFallback(
	ctx context.Context,
	w http.ResponseWriter,
	provider string,
	model string,
	pinnedConnectionID string,
	body []byte,
	isStream bool,
	translateResponse bool,
	endpoint string,
) (retErr error) {
	// Publish a short gate verdict on every classified refusal, whichever
	// writer ends up emitting the error. The defer runs before the caller
	// writes a status, so the header is still settable here.
	defer func() { publishOpenCodeGateVerdict(w, provider, retErr) }()
	if isClientCanceled(ctx, nil) {
		return clientClosedError()
	}
	if FallbackAttemptRecorderFrom(ctx) == nil {
		ctx = WithFallbackAttemptRecorder(ctx, NewFallbackAttemptRecorder())
	}
	ctx = withTokenSaverCache(ctx)
	body = repairToolCallIDsInJSON(body)
	if pinnedConnectionID != "" {
		connObj, connData, err := h.getBestConnectionWithContext(ctx, provider, pinnedConnectionID, nil, model)
		if err != nil {
			return fmt.Errorf("pinned connection %s: %w", pinnedConnectionID, err)
		}
		log.DebugCtx(ctx, "fallback", "pinned", "pinnedConn", pinnedConnectionID, "connObj", connObj.ID)
		fwdErr := h.tryForwardWithConnection(forwardRequestParams{
			Ctx: ctx, W: w, Provider: provider, Model: model,
			ConnectionID: connObj.ID, ConnName: connObjName(connObj), ConnEmail: connObjEmail(connObj),
			ConnData: connData, Body: body, Attempts: 1,
			IsStream: isStream, TranslateResponse: translateResponse, Endpoint: endpoint,
		})
		if fwdErr != nil && isConnInFlightCapError(fwdErr) {
			// The pinned account is at its in-flight cap: that is not a
			// failure and carries no verdict on the connection, so fall
			// through to the rotation loop below and let another account
			// serve this request instead of failing it.
			log.DebugCtx(ctx, "fallback", "pinned connection at in-flight cap, rotating", "conn", connObj.ID)
		} else {
			if fwdErr != nil {
				// A pinned attempt skips the fallback loop below, so the loop's
				// pool-fitness classification never sees its failures — most
				// importantly the idle prober's, which pins every connection it
				// checks. Classify the failure here so a stalling egress is
				// penalized no matter which lane exposed it. There is no retry:
				// pinned means pinned.
				h.classifyPoolFailure(ctx, provider, model, connObj.ID, connData, fwdErr)
				var ue *upstreamError
				if errors.As(fwdErr, &ue) && isOpencodeEgressRefusal(provider, ue) {
					if poolID := attemptPoolID(connData); poolID != "" {
						strike, parked := parkOpenCodeEgress(provider, poolID, ue)
						log.WarnCtx(ctx, "fallback", "pinned opencode egress parked",
							"provider", provider, "model", model, "pool", poolID,
							"strike", strike, "parkedSec", int(parked.Seconds()))
					}
				}
			}
			return fwdErr
		}
	}

	if !handlerutil.IsProbeContext(ctx) && (!h.Repo.IsProviderAvailable(provider, model) || IsProviderModelBroken(provider, model)) {
		log.WarnCtx(ctx, "fallback", "skip unhealthy", "provider", provider, "model", model)
		return fmt.Errorf("provider %s/%s is unhealthy", provider, model)
	}

	observ.IncFallback(provider, model, observ.FallbackReasonUnhealthy)

	allConns, err := h.Repo.GetProviderConnections(provider, true)
	if err != nil || len(allConns) == 0 {
		// opencode-go shares its backend account with opencode-zen: with no
		// go connection configured, borrow the key from an active zen
		// connection (key only — provider, BaseURL and lanes stay go).
		// Operator-requested; the borrow is logged so it stays visible.
		if provider == "opencode-go" {
			if connID, connName, connEmail, apiKey, bErr := h.borrowZenKeyForGo(ctx, model); bErr == nil {
				log.WarnCtx(ctx, "fallback", "opencode-go has no connection, borrowing opencode-zen key", "conn", connID)
				return h.tryForwardWithConnection(forwardRequestParams{
					Ctx: ctx, W: w, Provider: provider, Model: model,
					ConnectionID: connID, ConnName: connName, ConnEmail: connEmail,
					ConnData: &ConnectionData{APIKey: apiKey, ProxyPoolID: h.ResolveProviderProxyPoolID(provider)}, Body: body, Attempts: 1,
					IsStream: isStream, TranslateResponse: translateResponse, Endpoint: endpoint,
				})
			} else {
				log.DebugCtx(ctx, "fallback", "no zen key to borrow for opencode-go", "error", bErr)
			}
		}
		if cfg, ok := providers.KnownProviders[provider]; ok && (cfg.NoAuth || cfg.DefaultAPIKey != "") {

			if !cfg.NoAuth {
				// A keyed provider with a configured default key keeps the
				// original single attempt: there is no NoAuth virtual
				// connection to re-bind through the pool resolver.
				proxyPoolID := h.ResolveProviderProxyPoolID(provider)
				if err := h.tryForwardWithConnection(forwardRequestParams{
					Ctx: ctx, W: w, Provider: provider, Model: model,
					ConnectionID: "default", ConnData: &ConnectionData{APIKey: cfg.DefaultAPIKey, ProxyPoolID: proxyPoolID}, Body: body, Attempts: 1,
					IsStream: isStream, TranslateResponse: translateResponse, Endpoint: endpoint,
				}); err != nil {
					return opencodeClosureError(provider, model, err)
				}
				return nil
			}
			// The free lane is NoAuth, so this branch is its normal path.
			// A 429 refusal is an egress verdict, not an account fault: park
			// the pool that answered and retry the next one, bounded by the
			// same rotation cap as the account loop.
			excludedPools := map[string]bool{}
			rotations := 0
			var lastErr error
			for {
				if rotations >= opencodeEgressRotateMax() {
					log.WarnCtx(ctx, "fallback", "noauth egress rotation cap reached",
						"provider", provider, "model", model, "rotations", rotations)
					break
				}
				connObj, connData, err := h.getBestConnectionWithContext(ctx, provider, "", nil, model, excludedPools)
				if err != nil || connObj == nil {
					if lastErr == nil {
						if err != nil {
							lastErr = fmt.Errorf("no usable connection for provider %s: %w", provider, err)
						} else {
							lastErr = fmt.Errorf("no usable connection for provider %s", provider)
						}
					}
					break
				}
				fwdErr := h.tryForwardWithConnection(forwardRequestParams{
					Ctx: ctx, W: w, Provider: provider, Model: model,
					ConnectionID: connObj.ID, ConnName: connObjName(connObj), ConnEmail: connObjEmail(connObj),
					ConnData: connData, Body: body, Attempts: 1,
					IsStream: isStream, TranslateResponse: translateResponse, Endpoint: endpoint,
				})
				if fwdErr == nil {
					return nil
				}
				lastErr = fwdErr
				var ue *upstreamError
				if !errors.As(fwdErr, &ue) {
					break
				}
				poolID := attemptPoolID(connData)
				if isOpencodeEgressRefusal(provider, ue) {
					if poolID == "" {
						break
					}
					strike, parked := parkOpenCodeEgress(provider, poolID, ue)
					log.WarnCtx(ctx, "fallback", "noauth opencode egress parked, rotating pool",
						"provider", provider, "model", model, "pool", poolID,
						"strike", strike, "parkedSec", int(parked.Seconds()))
					excludedPools[poolID] = true
					rotations++
					continue
				}
				if isOpencodeFreeTierRefusal(provider, ue) {
					// A 403 is a shape verdict: rotate once without a strike.
					if poolID == "" {
						break
					}
					excludedPools[poolID] = true
					rotations++
					continue
				}
				break
			}
			// Same contract as the multi-connection loop's return: a
			// free-tier refusal leaves this path as the classified answer,
			// not the upstream body verbatim.
			return opencodeClosureError(provider, model, lastErr)
		}
		observ.IncFallback(provider, model, observ.FallbackReasonNoConnection)
		return fmt.Errorf("no active connections for provider: %s", provider)
	}

	var strat db.ProviderStrategy
	affinityEligible := false
	if h.Repo != nil {
		if settings, sErr := h.Repo.GetSettings(); sErr == nil && settings != nil {
			strat = connRotationStrategy(settings, provider)
			affinityEligible = isAffinityEligibleStrategy(strat.RotateStrategy)
		}
	}

	// Apply provider connection routing strategy (round-robin, sticky, random) or session affinity
	if len(allConns) > 1 && strat.RotateStrategy != "" && strat.RotateStrategy != "none" {
		sessionID := handlerutil.GetSessionID(ctx)
		hasAffinity := false
		if sessionID != "" && affinityEligible {
			if boundID, ok := h.getSessionAffinity().Get(provider, model, sessionID); ok && boundID != "" {
				for idx, c := range allConns {
					if c != nil && c.ID == boundID {
						if idx > 0 {
							bound := allConns[idx]
							copy(allConns[1:idx+1], allConns[0:idx])
							allConns[0] = bound
						}
						hasAffinity = true
						break
					}
				}
				if !hasAffinity {
					h.getSessionAffinity().Evict(provider, model, sessionID)
				}
			}
		}
		if !hasAffinity {
			effectiveStrat := strat
			if sessionID != "" && affinityEligible {
				effectiveStrat.StickyLimit = 1
			}
			allConns = h.applyConnectionStrategy(ctx, allConns, effectiveStrat)
		}
	}

	// MiniMax Code bills per account, and the credits snapshot the claim
	// sweep maintains already orders the video lane's candidates. Chat rides
	// the same evidence: solvent accounts lead, richest first, everything
	// else keeps its order behind them. Placed after the strategy sweep so
	// a rotation cannot scatter the balance order again.
	if minimaxBalanceOrderedProviders()[provider] {
		if ranks := miniMaxBalanceRanks.ranksFor(h.Repo, provider); len(ranks) > 0 {
			allConns = orderMiniMaxCandidatesByBalance(allConns, ranks)
		}
	}

	var seatBudgetMs int
	if h.Repo != nil {
		if settings, err := h.Repo.GetSettings(); err == nil && settings != nil {
			seatBudgetMs = settings.SeatAttemptBudgetMs
			if settings.ProviderOverrides != nil {
				if ov, ok := settings.ProviderOverrides[provider]; ok && ov.SeatBudgetMs > 0 {
					seatBudgetMs = ov.SeatBudgetMs
				}
			}
		}
	}
	if seatBudgetMs > 0 {
		ctx = internalproxy.WithSeatBudget(ctx, seatBudgetMs)
	}

	if shouldHedge, hedgeDelay, maxAttempts := h.shouldHedgeProvider(provider); shouldHedge && len(allConns) > 1 && !handlerutil.IsProbeContext(ctx) {
		if providers.ResolveAlias(provider) == "tokenharbor" {
			// TokenHarbor runs on hedged waves under one admission
			// budget: success and a budget verdict are final here; any
			// other wave error falls through to the sequential loop
			// below so the standing bookkeeping still runs.
			waveErr := h.executeHedgedWaves(ctx, w, provider, model, "", "", body, isStream, translateResponse, endpoint, allConns, hedgeDelay, maxAttempts)
			if waveErr == nil {
				return nil
			}
			if isAdmissionTimeout(waveErr) {
				return waveErr
			}
			var wue *upstreamError
			if errors.As(waveErr, &wue) && providers.IsModelConcurrencyError(wue.StatusCode, wue.Body) {
				return waveErr
			}
			log.WarnCtx(ctx, "hedging", "tokenharbor waves exhausted, falling back to sequential attempts", "provider", provider, "model", model, "err", waveErr)
		}
		candidates := h.pickHedgeCandidates(allConns, provider, model, maxAttempts)
		if len(candidates) > 1 {
			log.InfoCtx(ctx, "hedging", "dispatching hedged request", "provider", provider, "model", model, "candidates", len(candidates), "delay", hedgeDelay)
			hedgeErr := h.executeHedged(ctx, w, provider, model, "", "", body, isStream, translateResponse, endpoint, candidates, hedgeDelay, maxAttempts, h.HedgeAdmissionTimeout(provider), newHedgeAuthFailFast())
			if hedgeErr == nil {
				return nil
			}
			var ue *upstreamError
			if errors.As(hedgeErr, &ue) && providers.IsModelConcurrencyError(ue.StatusCode, ue.Body) {
				return hedgeErr
			}
		}
	}

	var excludeIDs []string
	// Pools already refused by an OpenCode free-tier gate in this turn. The
	// resolver filters them out, so the retry walks to the next egress instead
	// of burning a healthy account.
	excludedPools := map[string]bool{}
	// Distinct proxy pools refused by the opencode gate in this request. The
	// account loop can visit hundreds of connections; without a bound a fresh
	// credential on an already-parked egress would walk all of them.
	egressRotations := 0
	var lastErr error
	sawConnInFlightCap := false
	attemptsSent := 0
	decoyOnlyFails := 0
	maxAccountAttempts := 10
	if providers.ResolveAlias(provider) == "tokenharbor" {
		maxAccountAttempts = 2
	}
	if providers.ResolveAlias(provider) == providers.LebrelID {
		// A Lebrel row is ONE session account, and an account out of credit
		// stays out until the next 00:00 UTC. The pool is walked account by
		// account, so the budget has to cover a pool of accounts that are
		// all spent — ten attempts stopped the walk while healthy accounts
		// were still waiting. The first-byte budget stays the time bound.
		maxAccountAttempts = 25
	}
	// A deactivated account is removed from the pool for good, so it is not
	// evidence that the pool is exhausted: keep rotating through the next
	// accounts instead of surfacing the first ten dead keys to the client.
	// The wider ceiling still bounds the walk when every account is dead.
	const maxAccountAttemptsAfterDeactivation = 64
	deadRotations := 0
	for _, c := range allConns {
		if isClientCanceled(ctx, lastErr) {
			return clientClosedError()
		}
		if egressRotations >= opencodeEgressRotateMax() {
			log.WarnCtx(ctx, "fallback", "egress rotation cap reached, stopping account attempts",
				"provider", provider, "model", model, "rotations", egressRotations)
			break
		}
		// The first-byte budget is spent: another attempt would start against
		// an expired deadline and fail immediately, so the chain stops here
		// and reports the timeout. Without this the loop would walk every
		// remaining candidate, each one failing on the spot, and the client
		// would see the last of those failures instead of the timeout that
		// actually describes the situation.
		if spent, waited := firstByteBudgetSpent(ctx); spent {
			log.WarnCtx(ctx, "fallback", "first-byte budget spent, stopping account rotation",
				"provider", provider, "model", model, "waitedMs", waited.Milliseconds())
			return firstByteTimeoutUpstreamError(waited)
		}
		if slices.Contains(excludeIDs, c.ID) {
			continue
		}
		connObj, connData, err := h.getBestConnectionWithContext(ctx, provider, c.ID, excludeIDs, model, excludedPools)
		if err != nil || connObj == nil {
			if lastErr == nil && err != nil {
				lastErr = err
			}
			continue
		}
		apiKey := extractAPIKey(connData)
		if apiKey == "" {
			providerCfg, pErr := h.getProviderConfig(provider, connData)
			if pErr == nil && providerCfg.DefaultAPIKey != "" {
				apiKey = providerCfg.DefaultAPIKey
			} else if lebrelNativeConnData(connData) {
				// The native Lebrel lane's credential is the account pool, not
				// a key. tryForwardWithConnection exempts it for that reason;
				// the loop must apply the same exemption, or it skips the pool
				// before the attempt is ever made and the lane is unreachable.
				// The key stays empty on purpose: the lane never puts one on
				// the wire, so there is nothing to leak.
			} else {
				if lastErr == nil {
					lastErr = fmt.Errorf("connection %s has no API key", connObj.ID)
				}
				continue
			}
		}
		// connObj, not the loop candidate: a candidate in cooldown can resolve
		// to a different account (force fallback), and the usage row, the logs
		// and the exclusion below must all name the account that was dialled.
		// attemptCtx carries that account on the log axis for this attempt's
		// post-mortem lines below; tryForwardWithConnection stamps its own
		// context the same way for the lines inside the attempt.
		attemptCtx := withConnAccount(ctx, connObjName(connObj), connObjEmail(connObj))
		log.DebugCtx(attemptCtx, "fallback", "connection", "conn", connObj.ID, "candidate", c.ID)
		attemptStart := time.Now()
		if err := h.tryForwardWithConnection(forwardRequestParams{
			Ctx: ctx, W: w, Provider: provider, Model: model,
			ConnectionID: connObj.ID, ConnName: connObjName(connObj), ConnEmail: connObjEmail(connObj),
			ConnData: connData, Body: body, Attempts: attemptCount(ctx),
			IsStream: isStream, TranslateResponse: translateResponse, Endpoint: endpoint,
		}); err == nil {
			RecordAttemptFromContext(ctx, connObj.ID, connObjName(connObj), provider, model, 200, nil, time.Since(attemptStart).Milliseconds())
			if sessionID := handlerutil.GetSessionID(ctx); sessionID != "" && affinityEligible {
				h.getSessionAffinity().Bind(provider, model, sessionID, connObj.ID)
			}
			return nil
		} else if isConnInFlightCapError(err) {
			// The account is at its in-flight cap: rotate without
			// recording a failure, a lock, or an attempt against the
			// per-request budget — nothing was sent upstream.
			sawConnInFlightCap = true
			excludeIDs = append(excludeIDs, connObj.ID)
			log.DebugCtx(attemptCtx, "fallback", "connection at in-flight cap, rotating",
				"conn", connObj.ID, "provider", provider, "model", model)
			continue
		} else if isConnectionUnusableError(err) {
			// The connection cannot serve this request at all — a shape
			// problem (no bridge URL, no session accounts), not an upstream
			// failure and not a verdict on the credential. Rotate without
			// recording a failure, a lock, or an attempt against the
			// per-request budget: nothing was sent, and a batch of stale rows
			// ahead of a working pool must not exhaust the budget before the
			// pool is reached.
			if lastErr == nil {
				lastErr = err
			}
			excludeIDs = append(excludeIDs, connObj.ID)
			log.DebugCtx(attemptCtx, "fallback", "connection unusable, rotating",
				"conn", connObj.ID, "provider", provider, "model", model, "error", err)
			continue
		} else if errors.Is(err, internalproxy.ErrResponseStarted) && !errors.Is(err, internalproxy.ErrStreamPreambleOnly) {
			// The response was committed before this attempt failed — the
			// native Lebrel lane writes an SSE preamble before its first
			// upstream turn. Rotating to another account would write a second
			// status line and a second body onto the response the client is
			// already reading, so the failure is final for this request; the
			// usage row is written by the failure path below.
			lastErr = err
			log.WarnCtx(attemptCtx, "fallback", "response already committed, not rotating to another account",
				"conn", connObj.ID, "provider", provider, "model", model, "error", err)
			break
		} else {
			lastErr = err
			observ.IncFallback(provider, model, observ.FallbackReasonUpstreamError)
			RecordAttemptFromContext(ctx, connObj.ID, connObjName(connObj), provider, model, 0, err, time.Since(attemptStart).Milliseconds())
			// A first-byte timeout is not the account's fault: the upstream
			// did not answer in time, which says nothing about the credential.
			// The connection is excluded for this turn so the chain moves on,
			// but no lock and no cooldown is written — a slow provider must
			// not be recorded as a broken account, or a healthy pool drains
			// itself under load.
			//
			// The reclassification itself happens in tryForwardWithConnection,
			// the single point every attempt passes through, so the error
			// arriving here is already the timeout error.
			if timedOut, waited := firstByteTimeoutError(ctx, err); timedOut {
				excludeIDs = append(excludeIDs, connObj.ID)
				lastErr = firstByteTimeoutUpstreamError(waited)
				attemptsSent++
				if spent, _ := firstByteBudgetSpent(ctx); spent {
					log.WarnCtx(attemptCtx, "fallback", "first-byte budget spent, stopping account rotation",
						"conn", connObj.ID, "provider", provider, "model", model,
						"waitedMs", waited.Milliseconds())
					break
				}
				log.WarnCtx(attemptCtx, "fallback", "first-byte timeout, rotating without locking",
					"conn", connObj.ID, "provider", provider, "model", model,
					"waitedMs", waited.Milliseconds())
				continue
			}
			var ue *upstreamError
			if errors.As(lastErr, &ue) {
				if ue.StatusCode == http.StatusTooManyRequests || ue.StatusCode == http.StatusUnauthorized || ue.StatusCode == http.StatusForbidden {
					if sessionID := handlerutil.GetSessionID(ctx); sessionID != "" {
						h.getSessionAffinity().Evict(provider, model, sessionID)
					}
				}
			}
		}
		attemptsSent++
		attemptLimit := maxAccountAttempts
		if deadRotations > 0 {
			attemptLimit = maxAccountAttemptsAfterDeactivation
		}
		if attemptsSent >= attemptLimit {
			log.WarnCtx(attemptCtx, "fallback", "max account attempts reached for provider",
				"provider", provider, "model", model, "attempts", attemptsSent)
			break
		}
		// A decoy-only response is a model-behaviour mismatch for this
		// request shape, not an account fault: the model keeps reaching
		// for a cloaked decoy name on every account (17 of 17 draws
		// measured live on 2026-11-10, one request). One redraw covers
		// variance; beyond that, stop burning accounts on this member
		// and let the caller's fallback move on to the next one.
		if errors.Is(lastErr, translator.ErrDecoyOnlyResponse) {
			decoyOnlyFails++
			if decoyOnlyFails >= 2 {
				log.WarnCtx(attemptCtx, "fallback", "decoy-only responses repeated, giving up on this member",
					"provider", provider, "model", model, "attempts", decoyOnlyFails)
				break
			}
		}
		// A node-state refusal (contract ended, lifetime quota spent) answers 403, which
		// is a retryable status, so without this it would fall into the generic branch
		// below and park the connection for two minutes on the model *and* on the
		// account — for a fact about the node, not about the credential. The combo loops
		// already intercept it before their writers; the single-provider path arrives
		// here, through a pinned connection that skipped the selection-time check.
		if _, refused := providerLimitRefusal(lastErr); refused {
			log.InfoCtx(attemptCtx, "fallback", "provider node state, not locking the account",
				"provider", provider, "model", model, "conn", connObj.ID)
			excludeIDs = append(excludeIDs, connObj.ID)
			continue
		}

		var ue *upstreamError
		errors.As(lastErr, &ue)
		if poolID := h.classifyPoolFailure(attemptCtx, provider, model, connObj.ID, connData, lastErr); poolID != "" {
			excludedPools[poolID] = true
			continue
		}

		if ue != nil && providers.IsModelDeprecation(ue.StatusCode, ue.Body) {
			// A retired model fails on every account of this provider, so the
			// remaining connections are skipped and the badge the operator
			// needs is recorded before the client sees the 410 (#179). The
			// lastErr still returns when every account is out, so a direct
			// request keeps reporting the upstream's own body.
			h.recordModelDeprecation(ctx, provider, model, connObj.ID, ue)
			excludeIDs = append(excludeIDs, connObj.ID)
			lastErr = ue
			continue
		}
		if ue != nil && providers.IsModelConcurrencyError(ue.StatusCode, ue.Body) {
			log.WarnCtx(attemptCtx, "fallback", "model cluster concurrency saturated, breaking account retries",
				"conn", connObj.ID, "provider", provider, "model", model)
			cooldownSec := 30
			if providers.IsGonkaNode(provider) {
				cooldownSec = int(RecordGonkaModelConcurrencyBlocked(provider, model).Seconds())
			}
			lockKey := canonicalLockModel(provider, model)
			_ = h.Repo.LockConnectionModel(connObj.ID, lockKey, cooldownSec, 1)
			_ = h.Repo.RecordConnectionScopedError(connObj.ID, model, "chat", ue.StatusCode, extractErrorText(ue.Body), 1)
			excludeIDs = append(excludeIDs, connObj.ID)
			lastErr = ue
			break
		}
		if ue != nil && (providers.IsUnsupportedMediaError(ue.StatusCode, ue.Body) || providers.IsModelFitError(ue.StatusCode, ue.Body)) {
			// The model cannot take this payload — media it does not
			// accept, or a prompt shape/size it rejects. Every other
			// account of this provider answers identically, so rotating
			// accounts only burns the pool (a vision request to a
			// text-only model used to try every account before
			// failing). The account is healthy: nothing is locked, and
			// the error returns at once so a combo can advance to a
			// member that can serve the request.
			log.WarnCtx(attemptCtx, "fallback", "model cannot serve this payload, breaking account retries",
				"conn", connObj.ID, "provider", provider, "model", model)
			lastErr = ue
			break
		}
		if isClientCanceled(ctx, lastErr) {
			return clientClosedError()
		}
		if errors.As(lastErr, &ue) && (providers.RetryableStatusCodes[ue.StatusCode] ||
			providers.IsUpstreamMethodNotAllowed(ue.StatusCode, ue.Body) ||
			lebrelParkableRefusal(provider, ue)) {
			if handlerutil.IsProbeContext(ctx) {
				excludeIDs = append(excludeIDs, connObj.ID)
				continue
			}
			// A free-tier refusal says nothing about the account or the model:
			// the gate is not serving this EGRESS at the moment. Exclude the
			// pool that served the attempt and retry the same account through
			// the next one; with every pool excluded the resolver stops
			// binding a pool (errNoUsablePool) and the retry goes direct.
			// Cooling the account down would mark it unhealthy over an egress
			// verdict, so the cooldown stays untouched.
			if isOpencodeEgressRefusal(provider, ue) {
				poolID := attemptPoolID(connData)
				if poolID != "" {
					strike, parked := parkOpenCodeEgress(provider, poolID, ue)
					log.WarnCtx(attemptCtx, "fallback", "opencode egress parked, rotating pool",
						"conn", connObj.ID, "provider", provider, "model", model,
						"pool", poolID, "strike", strike, "parkedSec", int(parked.Seconds()))
					excludedPools[poolID] = true
					egressRotations++
					continue
				}
				log.WarnCtx(attemptCtx, "fallback", "opencode egress refusal, not locking the account",
					"conn", connObj.ID, "provider", provider, "model", model)
				excludeIDs = append(excludeIDs, connObj.ID)
				continue
			}
			if isOpencodeFreeTierRefusal(provider, ue) {
				// A 403 is a request-shape verdict, not an egress strike.
				// Rotate once so a different edge may serve the request, but
				// leave account cooldown and the strike ledger untouched.
				if poolID := attemptPoolID(connData); poolID != "" {
					excludedPools[poolID] = true
					egressRotations++
				}
				excludeIDs = append(excludeIDs, connObj.ID)
				continue
			}
			// Extract error text from upstream body for classification
			errorText := extractErrorText(ue.Body)
			// Local circuit breaker short-circuit (forward.go resilienceAdmit): do not
			// overwrite the connection's real upstream lastError in WebUI/Admin.
			if ue.StatusCode == http.StatusServiceUnavailable && strings.EqualFold(strings.TrimSpace(errorText), "provider temporarily unavailable") {
				excludeIDs = append(excludeIDs, connObj.ID)
				lastErr = ue
				break
			}
			// Get current backoff level from this connection
			currentBackoffLevel := h.Repo.GetConnectionBackoffLevel(connObj.ID)
			// Classify error to get dynamic cooldown; provider-scoped rules
			// key off the canonical provider the request routed to.
			var nodePolicy *providers.ErrorPolicy
			if h.Repo != nil && provider != "" {
				if _, nodeData, err := h.Repo.GetProviderNodeByID(provider); err == nil && nodeData != nil {
					nodePolicy = nodeData.ErrorPolicy
				}
			}
			classification := providers.ClassifyErrorWithPolicyAndBody(ue.StatusCode, errorText, ue.Body, currentBackoffLevel, provider, nodePolicy)
			if !classification.ShouldFallback {
				// Request-level refusal (upstream shouldFallback: false —
				// a safety review, a content filter): the request is at
				// fault, not the account, so nothing is locked and no
				// state is written; this connection is simply done for
				// the turn. Mirrors the combo path's guard in
				// comboLockRetryable.
				excludeIDs = append(excludeIDs, connObj.ID)
				lastErr = ue
				continue
			}
			cooldownSec := cooldownSecForClassification(ue.StatusCode, classification, ue, provider)
			errMsg := errorText
			if errMsg == "" {
				errMsg = fmt.Sprintf("%d upstream error", ue.StatusCode)
			}
			lockKey := canonicalLockModel(provider, model)
			// A banned-class verdict (404 NOT_FOUND and its siblings)
			// says the account does not have the model at all, so the
			// lock gets the durable twin the quota auto-release cannot
			// lift; every other class keeps the transient lock alone.
			lockFn := h.Repo.LockConnectionModel
			if classification.BannedAccount {
				lockFn = h.Repo.LockConnectionModelGone
			}
			lockFn(connObj.ID, lockKey, cooldownSec, classification.NewBackoffLevel)
			if lockKey != model {
				_ = lockFn(connObj.ID, model, cooldownSec, classification.NewBackoffLevel)
			}
			// Account-scoped cooldown alongside the per-model locks, so the
			// selector can skip this account before spending a request
			// (upstream applyErrorState). Only lock if error is account-scoped,
			// not model-scoped (e.g. 401 auth issues), so unrelated models stay available.
			// The classifier's own ModelScoped verdict wins over the text
			// guess: the gated CodeBuddy sentences (model busy, throttle
			// wording) carry no quota text for isModelScopedError to see,
			// and parking the account for them was the bug they fix.
			switch {
			case classification.DeactivateKey:
				// The connection leaves routing below. A cooldown on a disabled
				// row only suggests it comes back by waiting, which is the one
				// thing a spent credential never does.
			case classification.ModelScoped || isModelScopedError(ue.StatusCode, errorText, model, ue.Body):
				if recErr := h.Repo.RecordConnectionScopedError(connObj.ID, model, "chat", ue.StatusCode, errorText, classification.NewBackoffLevel); recErr != nil {
					log.WarnCtx(attemptCtx, "fallback", "record connection error failed", "conn", connObj.ID, "error", recErr)
				}
			default:
				until := time.Now().UTC().Add(time.Duration(cooldownSec) * time.Second)
				if lockErr := h.Repo.LockConnectionRateLimit(connObj.ID, until, classification.NewBackoffLevel, ue.StatusCode, errorText); lockErr != nil {
					log.WarnCtx(attemptCtx, "fallback", "rate limit lock failed", "conn", connObj.ID, "error", lockErr)
				}
				h.getSessionAffinity().EvictConnection(connObj.ID)
			}
			log.WarnCtx(attemptCtx, "fallback", "connection locked", append([]any{
				"conn", connObj.ID, "provider", provider, "model", model,
				"lockKey", lockKey, "status", ue.StatusCode, "cooldown_s", cooldownSec,
			}, connIdentityKV(connObj)...)...)

			errLower := strings.ToLower(errorText)
			if classification.DeactivateKey {
				if h.Repo != nil {
					_ = h.Repo.DisableConnectionWithReason(connObj.ID, ue.StatusCode, "Disabled by provider error policy: "+errorText)
				}
				deadRotations++
				h.getSessionAffinity().EvictConnection(connObj.ID)
			} else if strings.Contains(errLower, "validation_required") || strings.Contains(errLower, "verify your account") {
				if h.Repo != nil {
					_ = h.Repo.SetConnectionVerificationRequired(connObj.ID, "Verify your account to continue. PERMISSION_DENIED VALIDATION_REQUIRED")
				}
				h.getSessionAffinity().EvictConnection(connObj.ID)
			} else if strings.Contains(errLower, "no project id") {
				if h.Repo != nil {
					_ = h.Repo.DisableConnectionWithReason(connObj.ID, http.StatusBadRequest, "antigravity: no project ID — onboard the account in Antigravity (antigravity.google) then re-login")
				}
				h.getSessionAffinity().EvictConnection(connObj.ID)
			} else if strings.Contains(errLower, "invalid_grant") || strings.Contains(errLower, "token revoked") || strings.Contains(errLower, "refresh_token_reused") || strings.Contains(errLower, "refresh_token_revoked") || strings.Contains(errLower, "refresh token has been revoked") {
				if h.Repo != nil {
					_ = h.Repo.DisableConnectionWithReason(connObj.ID, http.StatusUnauthorized, "OAuth token revoked or expired: "+errorText)
				}
				h.getSessionAffinity().EvictConnection(connObj.ID)
			} else if providers.LooksLikeToSDisabled(ue.StatusCode, string(ue.Body)) || strings.Contains(errLower, "terms of service") || strings.Contains(errLower, "tos_violation") || strings.Contains(errLower, "account has been deleted") || strings.Contains(errLower, "account has been banned") || strings.Contains(errLower, "account suspended") || strings.Contains(errLower, "account disabled") || strings.Contains(errLower, "account_review") || strings.Contains(errLower, "this account is under review") {
				if h.Repo != nil {
					_ = h.Repo.DisableConnectionWithReason(connObj.ID, http.StatusForbidden, "Account disabled: "+errorText)
				}
				h.getSessionAffinity().EvictConnection(connObj.ID)
			} else if (provider == "infinall" || provider == "inf") && (ue.StatusCode == http.StatusUnauthorized || ue.StatusCode == http.StatusForbidden) {
				if h.Repo != nil {
					_ = h.Repo.DisableConnectionWithReason(connObj.ID, ue.StatusCode, "Infinall refresh_token expired or revoked: "+errorText)
				}
				deadRotations++
				h.getSessionAffinity().EvictConnection(connObj.ID)
			}

			excludeIDs = append(excludeIDs, connObj.ID)
			continue
		}

		// If client disconnected or canceled, stop immediately
		if isClientCanceled(ctx, lastErr) {
			return clientClosedError()
		}
		if ctx.Err() != nil {
			return lastErr
		}

		// Non-retryable error, transport error, or client failure: exclude this connection
		// and auto-rotate to the next available account if one exists!
		excludeIDs = append(excludeIDs, connObj.ID)
		log.WarnCtx(attemptCtx, "fallback", "account failed, auto-rotating to next connection",
			"conn", connObj.ID, "provider", provider, "model", model, "error", lastErr)
		continue
	}
	if lastErr != nil {
		if isClientCanceled(ctx, lastErr) {
			return clientClosedError()
		}
		// The terminal guard for a streamed turn.
		//
		// A streaming failure that carried only the preamble leaves the
		// response committed with an empty body: the status is gone, but the
		// client has read no answer. Every rotation above has been tried, so
		// the turn ends here — and it ends with exactly ONE in-band error
		// frame plus [DONE], whatever path led to this point.
		//
		// The error is marked ErrResponseStarted as well: the response IS
		// committed now, so the callers above must not write a second body
		// onto it.
		if isStream && errors.Is(lastErr, internalproxy.ErrStreamPreambleOnly) && ctx.Err() == nil {
			var ue *upstreamError
			if errors.As(lastErr, &ue) && len(ue.Body) > 0 {
				_, _ = fmt.Fprintf(w, "data: %s\n\n", ue.Body)
			}
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			return errors.Join(lastErr, internalproxy.ErrResponseStarted)
		}
		return opencodeClosureError(provider, model, lastErr)
	}
	if sawConnInFlightCap {
		return &upstreamError{StatusCode: http.StatusTooManyRequests, Body: []byte(`{"error":{"message":"all connections for this provider are at their in-flight limit","type":"rate_limit_error","code":429}}`)}
	}
	return fmt.Errorf("no available connections for provider: %s", provider)
}

// lebrelParkableRefusal reports whether an upstream refusal is a Lebrel
// verdict about an ACCOUNT's empty allowance — and therefore a verdict the
// account loop can park, exclude and rotate on.
//
// The native Lebrel lane answers a pool with no usable account with HTTP
// 502 and the code `all_accounts_exhausted`, and an account with an empty
// balance with the upstream's own credit wording. Both are facts about the
// ACCOUNT, and both clear at the next 00:00 UTC, so the connection is
// parked until then, excluded from this turn and skipped by the next one.
//
// The condition is provider-scoped on purpose: the same words coming from
// another provider must not pick up Lebrel's allowance semantics.
func lebrelParkableRefusal(provider string, ue *upstreamError) bool {
	if ue == nil {
		return false
	}
	if providers.ResolveAlias(provider) != providers.LebrelID {
		return false
	}
	body := strings.ToLower(string(ue.Body))
	for _, marker := range []string{
		"all_accounts_exhausted",
		"insufficient credit",
		"insufficient balance",
		"insufficient_quota",
		"insufficient quota",
	} {
		if strings.Contains(body, marker) {
			return true
		}
	}
	return false
}

// opencodeClosureError turns a free-tier refusal that survived the executor's
// retries into a response the caller can act on, instead of forwarding the
// upstream body verbatim.
//
// The gate refuses in two shapes (see isOpencodeFreeTierRefusal): a 403
// FreeTierError when it is not serving free traffic from this egress at that
// moment, and a 429 FreeUsageLimitError once the free budget is spent. That is
// a temporary unavailability of a shared free tier, not a verdict on the
// caller's credentials — but a 403 is read as "you are not allowed" by every
// client, including this gateway's own callers, so an agent loop stops
// mid-tool-call and the user is left with a wall of text about downloading
// OpenCode.
//
// The classified answer keeps the caller's back-off honest: 429/503 plus a
// Retry-After, so a client waits and retries rather than giving up or assuming
// its key is wrong. The upstream's own wording is preserved in the message so
// the cause is still diagnosable, and the type names the condition so a client
// can branch on it without string matching.
type opencodeRefusalDetail struct {
	StatusCode int
	ErrorType  string
	Message    string
	RetryAfter int
}

func classifyOpencodeFreeTierRefusal(provider string, body []byte) opencodeRefusalDetail {
	msg := extractErrorText(body)
	lower := strings.ToLower(msg)
	// The type token is the stable half of the payload. extractErrorText keeps
	// only the message, and the usage-limit message ("Free usage limit reached.
	// Subscribe to OpenCode Go to keep going") names neither a rate limit nor a
	// quota — so the token has to be read for the shape to be classified.
	token := strings.ToLower(string(body))

	switch {
	case strings.Contains(lower, "not available in your country") ||
		strings.Contains(lower, "country_blocked") ||
		strings.Contains(lower, "country not allowed") ||
		strings.Contains(lower, "region"):
		return opencodeRefusalDetail{
			StatusCode: http.StatusForbidden,
			ErrorType:  opencodeClassifiedRegionBlocked,
			Message:    fmt.Sprintf("OpenCode's free tier is not available in your region (%s). Route through a proxy pool in a supported country.", provider),
		}

	case isOpencodeQuotaRefusal(lower, token):
		return opencodeRefusalDetail{
			StatusCode: http.StatusTooManyRequests,
			ErrorType:  opencodeClassifiedQuotaExhausted,
			Message:    fmt.Sprintf("OpenCode free tier rate limit or quota exceeded for this egress. Retry in about 60s, rotate proxy pool, or use a paid %s key.", provider),
			RetryAfter: 60,
		}

	case strings.Contains(lower, "upgrade required") ||
		strings.Contains(lower, "upgrade_required") ||
		strings.Contains(lower, "client version") ||
		strings.Contains(lower, "version deprecated"):
		return opencodeRefusalDetail{
			StatusCode: http.StatusUpgradeRequired,
			ErrorType:  opencodeClassifiedUpgradeRequired,
			Message:    "OpenCode client version is deprecated or requires upgrade.",
		}

	case strings.Contains(lower, "detect abuse traffic") ||
		strings.Contains(lower, "abuse"):
		return opencodeRefusalDetail{
			StatusCode: http.StatusServiceUnavailable,
			ErrorType:  opencodeClassifiedAbuseDetected,
			Message:    "OpenCode free tier gateway flagged abuse traffic on this egress. Route through a clean residential/ISP proxy pool, or retry in about 30s.",
			RetryAfter: 30,
		}

	default:
		const retryAfterSeconds = 30
		return opencodeRefusalDetail{
			StatusCode: http.StatusServiceUnavailable,
			ErrorType:  opencodeClassifiedUnavailable,
			Message: fmt.Sprintf(
				"OpenCode's free tier is not serving requests right now. This is an upstream condition rather than a problem with your request or credentials. Retry in about %ds, or use a paid %s key or another provider.",
				retryAfterSeconds, provider,
			),
			RetryAfter: retryAfterSeconds,
		}
	}
}

// isOpencodeQuotaRefusal reports whether the gate's answer is its usage-limit
// shape: the FreeUsageLimitError type token, or prose naming a rate limit or a
// quota (the 403 lane reports the same condition in words).
func isOpencodeQuotaRefusal(msg, token string) bool {
	return strings.Contains(token, "freeusagelimiterror") ||
		strings.Contains(msg, "rate limit") ||
		strings.Contains(msg, "too many requests") ||
		strings.Contains(msg, "quota") ||
		strings.Contains(msg, "usage limit")
}

func opencodeClosureError(provider, model string, err error) error {
	var ue *upstreamError
	if !errors.As(err, &ue) || !isOpencodeFreeTierRefusal(provider, ue) {
		return err
	}
	detail := classifyOpencodeFreeTierRefusal(provider, ue.Body)
	body, _ := json.Marshal(map[string]any{
		"error": map[string]any{
			"message": detail.Message,
			"type":    detail.ErrorType,
			"code":    detail.StatusCode,
		},
	})
	log.Warn("fallback", "opencode free tier refused after retries; reporting classified failure",
		"provider", provider, "model", model, "type", detail.ErrorType, "status", detail.StatusCode)
	header := http.Header{
		"Content-Type": []string{"application/json"},
	}
	if detail.RetryAfter > 0 {
		header.Set("Retry-After", fmt.Sprint(detail.RetryAfter))
	}
	return &upstreamError{
		StatusCode: detail.StatusCode,
		Body:       body,
		Header:     header,
	}
}

// tryForwardWithConnection attempts a single upstream request using the given connection data.
// isAnthropicUpstream reports whether the request is headed to Anthropic's
// native Messages API (as opposed to an anthropic-compatible custom node).
func isAnthropicUpstream(provider string, cfg *providers.ProviderConfig) bool {
	if cfg == nil {
		return false
	}
	if cfg.UpstreamIsAnthropic {
		return true
	}
	if provider != "claude" && provider != "anthropic" {
		return false
	}
	if cfg == nil {
		return false
	}
	targetURL := cfg.BaseURL
	// Backward compatibility: if an unmigrated test or caller still supplies
	// the old header set, resolve the destination from it.
	if cfg.StaticHeaders != nil {
		if relayTarget, ok := cfg.StaticHeaders["x-relay-target"]; ok && relayTarget != "" {
			targetURL = relayTarget + cfg.StaticHeaders["x-relay-path"]
		}
	}
	return targetURL == "https://api.anthropic.com/v1/messages" ||
		strings.HasPrefix(targetURL, "https://api.anthropic.com/v1/messages?")
}

// servesClaudeMessages reports whether the provider's own endpoint speaks
// Anthropic Messages, so the body reaches it in Claude format and the reply
// comes back Claude-shaped.
//
// That is a different question from isAnthropicUpstream: Anthropic's own API
// additionally needs the beta query, the OAuth cloaking and the beta-flag
// merge below, none of which a third-party Messages endpoint wants. A provider
// declares the wire format on its registry entry (Format: "claude"), which is
// the same field the /v1/models metadata publishes.
func servesClaudeMessages(provider string, cfg *providers.ProviderConfig) bool {
	return cfg != nil && cfg.Format == providers.FormatClaude
}

// isOpenAIChatBody reports whether a request body is in the OpenAI Chat
// Completions shape rather than the Claude Messages shape. The discriminators
// cannot appear in a genuine Claude request: assistant messages carry
// tool_calls, tool results arrive as role:"tool" messages, and tools are
// declared as {type:"function", function:{...}}.
func isOpenAIChatBody(body []byte) bool {
	var probe struct {
		Messages []map[string]any `json:"messages"`
		Tools    []map[string]any `json:"tools"`
	}
	if err := json.Unmarshal(body, &probe); err != nil {
		return false
	}
	for _, m := range probe.Messages {
		if _, ok := m["tool_calls"]; ok {
			return true
		}
		if m["role"] == "tool" {
			return true
		}
	}
	for _, t := range probe.Tools {
		if _, ok := t["function"]; ok {
			return true
		}
		if t["type"] == "function" {
			return true
		}
	}
	return false
}

// isClaudeMessagesBody reports whether a request body is in the Claude
// Messages shape rather than the OpenAI Chat Completions shape. The
// discriminators cannot appear in a genuine OpenAI request: a top-level
// system or context_management field, tools declared with input_schema, and
// tool_use / tool_result content blocks.
func isClaudeMessagesBody(body []byte) bool {
	var probe struct {
		System            any              `json:"system"`
		ContextManagement any              `json:"context_management"`
		Messages          []map[string]any `json:"messages"`
		Tools             []map[string]any `json:"tools"`
	}
	if err := json.Unmarshal(body, &probe); err != nil {
		return false
	}
	if probe.System != nil || probe.ContextManagement != nil {
		return true
	}
	for _, t := range probe.Tools {
		if _, ok := t["input_schema"]; ok {
			return true
		}
	}
	for _, m := range probe.Messages {
		blocks, ok := m["content"].([]any)
		if !ok {
			continue
		}
		for _, b := range blocks {
			bm, ok := b.(map[string]any)
			if !ok {
				continue
			}
			if bm["type"] == "tool_use" || bm["type"] == "tool_result" {
				return true
			}
		}
	}
	return false
}

func appendBetaQuery(u string) string {
	if strings.Contains(u, "beta=true") {
		return u
	}
	if strings.Contains(u, "?") {
		return u + "&beta=true"
	}
	return u + "?beta=true"
}

// forwardRequestParams bundles tryForwardWithConnection inputs. Ten positional
// params (including two adjacent bools) made call sites unreadable and
// extension error-prone; named fields fix the call sites while the function
// body intentionally keeps short local aliases.
type forwardRequestParams struct {
	Ctx               context.Context
	W                 http.ResponseWriter
	Provider          string
	Model             string
	RequestedModel    string
	ComboName         string
	Attempts          int
	Protocol          string
	StartedAt         time.Time
	ConnectionID      string
	ConnName          string // human-readable account name, for logs
	ConnEmail         string
	ConnData          *ConnectionData
	Body              []byte
	IsStream          bool
	TranslateResponse bool
	Endpoint          string
}

// resolveExecutor returns the executor that owns a provider, falling back to
// the Responses lane forwarder for a custom openai-compatible node.
//
// executor.Get is an exact map lookup, so a custom node — whose id is dynamic
// ("openai-compatible-responses-<suffix>") — can never claim one. A node whose
// stored apiType is "responses" therefore reached the generic chat forwarder,
// which posts messages[] and nested tools to an endpoint that accepts only
// input[] and flat tools ("function tool name is required"). The fallback is
// consulted only when no registered executor matched, so codex, grok-cli, muse
// and opencode* keep their own.
//
// A Claude-wire request keeps the generic path: the Messages format is not the
// Responses format, and the conversion the executor performs would strip the
// Claude blocks the upstream expects.
func resolveExecutor(
	provider, wireModel string,
	cfg *providers.ProviderConfig,
	claudeNative, upstreamClaude bool,
) executor.Executor {
	if exec := executor.Get(provider); exec != nil {
		return exec
	}
	if claudeNative || upstreamClaude {
		return nil
	}
	if executor.UpstreamSpeaksResponses(provider, wireModel, cfg) {
		return executor.ForwardCompatibleResponses
	}
	return nil
}

func (h *ChatHandler) tryForwardWithConnection(f forwardRequestParams) error {
	ctx, w := f.Ctx, f.W
	// Name the account on the response before anything can write a status: a
	// caller outside this package (the dashboard's model test) needs to know
	// which connection answered a credential-level refusal.
	if w != nil && f.ConnectionID != "" {
		w.Header().Set("X-Axonrouter-Connection-Id", f.ConnectionID)
	}
	// The attempt's account goes on the context before anything else derives
	// from it, so the whole serving trail below — proxy pick, upstream
	// forward, stream end, usage, failures — logs under this attempt's
	// account (withConnAccount), never under a sibling attempt's.
	ctx = withConnAccount(ctx, f.ConnName, f.ConnEmail)
	provider, model := f.Provider, f.Model
	connectionID, connData := f.ConnectionID, f.ConnData

	// The first-byte deadline bounds the wait for the upstream's first byte.
	// It is applied here, on the attempt context, because this is the frame
	// that owns the transport call, the peek and the body read: cancelling it
	// unblocks the in-flight read and closes the upstream socket, so a
	// timed-out attempt leaves nothing behind for the rest of the chain.
	//
	// The budget belongs to the request, not to this attempt. Every attempt
	// derives its deadline from the same instant, so a chain that rotates
	// through candidates cannot add their waits together past the edge's own
	// idle timeout — which is what produced the 524s measured on
	// 2026-11-18 (809 edge timeouts against a 120 s application timeout).
	attemptCtx, cancelAttempt := firstByteAttemptContext(ctx)
	defer cancelAttempt()
	ctx = attemptCtx
	// Antigravity's per-account concurrency ceiling (see conn_inflight.go):
	// refuse the attempt once the shared counter says the connection is at
	// its cap, so the caller rotates instead of drawing the bare-429 the
	// ceiling answers. The counter spans replicas; a local one would let
	// every node admit one generation per account.
	// Probes bypass the cap — they are single, brief, and their job is to
	// measure the upstream, not to compete with serving traffic.
	if providers.ResolveAlias(provider) == "antigravity" && !handlerutil.IsProbeContext(ctx) {
		if !tryAcquireConnSlot(ctx, connectionID, antigravityMaxInFlightPerConn) {
			return errConnInFlightCap
		}
		defer releaseConnSlot(connectionID)
	}
	body, isStream := f.Body, f.IsStream
	translateResponse, endpoint := f.TranslateResponse, f.Endpoint
	// Unified thinking normalisation, inbound half: capture the client's
	// reasoning intent before any converter rewrites the body. model stays
	// the requested id for logs/usage; wireModel is suffix-free.
	body, wireModel, thinkingIntent := h.prepareInboundThinking(ctx, provider, model, body, f.Endpoint == "/v1/v1/messages" || f.Endpoint == "/v1/messages")
	ctx = translator.WithUsageCapture(ctx)
	// The entry handlers seed the body-size prompt estimate only for
	// non-Claude-native streaming requests, so an attempt that reaches
	// here through a Claude-native dispatch (a Messages-speaking combo
	// member re-entered as a Messages request) carries no estimate at
	// all — and a segment-counting upstream's prompt total then passes
	// to the client unfloored, pinning its context meter at ~0% (the
	// unfloored lane in the 2026-11-13 meter census: identical forwarded
	// prompts closing at prompt_tokens 89 on one lane and 446K on the
	// other). Seed it here, at the one point every attempt crosses,
	// from the attempt's own body. An estimate already on the context
	// is the entry handler's, computed on the client's original body,
	// and wins.
	if isStream && translator.PromptEstimateFromContext(ctx) == 0 {
		ctx = translator.WithPromptEstimate(ctx, translator.EstimatePromptTokens(body))
	}

	providerCfg, err := h.getProviderConfig(provider, connData)
	if err != nil {
		return fmt.Errorf("get config for %s/%s: %w", provider, model, err)
	}
	// anthropic-compatible nodes fronting a Claude model need Anthropic-Beta flags (parity #3797)
	if (provider == "claude" || strings.HasPrefix(provider, "anthropic-compatible-") || strings.HasPrefix(provider, "anthropic")) && strings.HasPrefix(model, "claude-") {
		if providerCfg.StaticHeaders == nil {
			providerCfg.StaticHeaders = make(map[string]string)
		}
		if _, ok := providerCfg.StaticHeaders["Anthropic-Beta"]; !ok {
			providerCfg.StaticHeaders["Anthropic-Beta"] = "prompt-caching-scope-2026-01-05, context-management-2025-06-27"
		}
	}

	// OAuth connections (e.g. Claude subscription logins) must authenticate
	// with "Authorization: Bearer" against the beta endpoint, matching the
	// Next.js dashboard (open-sse/executors/default.js + registry/claude.js).
	// Sending the OAuth access token via x-api-key makes api.anthropic.com
	// return 401 "API key is invalid" even after a successful token refresh.
	// A connection is OAuth when it only carries an accessToken (no apiKey).
	isAnthropic := isAnthropicUpstream(provider, providerCfg)
	// OAuth = connection carries only an accessToken, OR the token itself is
	// an Anthropic OAuth token (some connections store sk-ant-oat in APIKey).
	isOAuth := isAnthropic && connData != nil &&
		((connData.APIKey == "" && connData.AccessToken != "") ||
			strings.Contains(connData.APIKey, "sk-ant-oat"))
	if isOAuth {
		providerCfg.AuthHeader = "Authorization"
		providerCfg.AuthScheme = "bearer"
		if providerCfg.StaticHeaders != nil && providerCfg.StaticHeaders["x-relay-path"] != "" {
			providerCfg.StaticHeaders["x-relay-path"] = appendBetaQuery(providerCfg.StaticHeaders["x-relay-path"])
		} else {
			providerCfg.BaseURL = appendBetaQuery(providerCfg.BaseURL)
		}
	}

	apiKey := resolveProviderAuthToken(provider, connData, extractAPIKey(connData))
	if apiKey == "" {
		if providerCfg.DefaultAPIKey != "" {
			apiKey = providerCfg.DefaultAPIKey
		} else if lebrelNativeConnData(connData) {
			// The native Lebrel lane's credential is the account pool,
			// not a key: the session cookie in the pool is what spends
			// the free allowance. Refusing the connection here for a
			// missing API key would make the whole lane unreachable —
			// the executor never gets to read the pool.
			//
			// The key stays empty on purpose. The lane does not put it
			// on the wire, so there is nothing to leak, and the empty
			// value is what tells the rest of the frame that this
			// connection authenticates another way.
		} else {
			return &upstreamError{StatusCode: http.StatusUnauthorized, Body: []byte(`{"error":{"message":"no API key found","type":"auth_error","code":401}}`)}
		}
	}

	if connectionID != "" && !lebrelNativeConnData(connData) {
		// The native Lebrel lane has no OAuth token to refresh: its
		// session lives in the account pool, and the lane renews it
		// itself when an account's cookie goes stale. Asking the OAuth
		// refresher about it would only produce a confusing failure on a
		// connection that has no refresh token.
		rekey, _, err := h.refreshOAuthTokenIfExpired(connectionID, apiKey)
		if err == nil {
			apiKey = rekey
		} else {
			log.WarnCtx(ctx, "fallback", "OAuth token refresh error", "conn", connectionID, "error", err)
			errLower := strings.ToLower(err.Error())
			if strings.Contains(errLower, "invalid_grant") || strings.Contains(errLower, "token revoked") || strings.Contains(errLower, "refresh_token_reused") {
				if h.Repo != nil {
					_ = h.Repo.DisableConnectionWithReason(connectionID, http.StatusUnauthorized, "OAuth token refresh failed: "+err.Error())
				}
				return &upstreamError{
					StatusCode: http.StatusUnauthorized,
					Body:       []byte(fmt.Sprintf(`{"error":{"message":"OAuth token refresh failed: %s","type":"auth_error","code":401}}`, err.Error())),
				}
			}
		}
	}
	apiKey = NormalizeProviderToken(provider, apiKey)

	// Token savers + provider-format normalization:
	// - /v1/messages (claudeNative): body stays Claude format; savers inject
	//   into top-level "system".
	// - /v1/chat/completions to an Anthropic upstream: the body is OpenAI
	//   format and would otherwise be forwarded raw; convert it to a
	//   spec-compliant Claude Messages payload (top-level system, tools,
	//   merged roles) — same conversion the dashboard applies server-side.
	// claudeNative indicates the CLIENT body is in Claude Messages format.
	// Requires an Anthropic upstream too: chat.go converts /v1/messages
	// requests for non-Anthropic providers (DeepSeek, OpenAI-compatible) to
	// OpenAI format before the fallback, and passing endpoint "/v1/v1/messages"
	// alone would wrongly inject a top-level "system" the upstream ignores.
	//
	// A /v1/messages client is only converted away from Claude format when the
	// upstream cannot answer in it. That is true of two kinds of provider: one
	// routing some of its models to a Messages endpoint (opencode-zen's Claude
	// and Qwen lanes), and one whose own endpoint speaks Messages outright
	// (minimax-code on MiniMax's mavis gateway). Both keep the client's own
	// wire format end to end — upstream resolveTransport picks the
	// sourceFormat-matched transport and skips translation.
	messagesClient := endpoint == "/v1/v1/messages" || endpoint == "/v1/messages"
	// A Messages-speaking provider answers a Messages client in its own wire
	// format, whichever of the two ways it earns that: a model routed to a
	// Messages endpoint (opencode-zen's Claude and Qwen lanes), or an endpoint
	// that speaks Messages outright (minimax-code on the mavis gateway).
	// Anthropic's own two provider ids are the third way, and they follow the
	// same rule chat.go applies when it decides whether to convert at all: it
	// keeps the body in Claude format for provider "claude"/"anthropic"
	// whatever base URL the connection carries. Mirrored here, because this
	// flag is also what says "the body arriving is Claude-shaped" — without
	// the name check a relay or proxy override made isAnthropic false, the
	// outbound thinking pass ran with target "openai", and
	// FilterToOpenAIFormatJSON rewrote a Claude body's tools into
	// {type:"function",function:{…}} on its way to a Messages API.
	claudeNative := messagesClient && (isAnthropic ||
		provider == "claude" || provider == "anthropic" ||
		executor.ServesMessagesEndpoint(provider, model) ||
		servesClaudeMessages(provider, providerCfg))

	// upstreamClaude is what the executor needs to translate the Claude reply
	// back for a Chat Completions client. Anthropic's own API and a third-party
	// Messages endpoint both answer in Claude, but only Anthropic's wants the
	// beta query, the OAuth cloaking and the beta-flag merge below.
	upstreamClaude := isAnthropic || servesClaudeMessages(provider, providerCfg)
	compressStart := time.Now()
	pipedBody, origTokens, savedTokens, savedPct := h.applyTokenSavers(ctx, body, claudeNative)
	compressDurMs := int(time.Since(compressStart).Milliseconds())
	if compressDurMs <= 0 {
		compressDurMs = 1
	}

	// Strip unservable legacy media from earlier turns if this specific candidate cannot serve it.
	pipedBody = StripLegacyMediaForModel(pipedBody, provider, model)

	// G11: a target whose wire format cannot fetch a remote image would
	// receive the URL as a dead reference — the Gemini translator turns
	// it into a fileData part with a wildcard "image/*" mime type that
	// Google rejects, and MiniMax's gateway refuses remote URLs
	// outright. The rewrite has to happen HERE, while the body is still
	// in the client's own shape: the prefetch scanner matches
	// client-shaped image parts, and after the translations below the
	// parts wear the target's wire shape and the scan finds nothing
	// (this call used to sit at the end of the pipeline, where it was
	// a no-op for exactly the targets it exists for). Fail-open: any
	// refusal leaves the body as-is.
	pipedBody = prefetchImagesForTarget(ctx, provider, model, providerCfg, pipedBody)

	var claudeToolMap map[string]string
	if upstreamClaude {
		if !claudeNative || isOpenAIChatBody(pipedBody) {
			// Raw OpenAI-format body would be invalid at the Messages API:
			// convert to a spec-compliant Claude payload (top-level system,
			// tools, merged roles) — what the dashboard does server-side.
			// claudeNative describes the CLIENT's endpoint, not the body in
			// hand: a combo whose earlier members needed the OpenAI working
			// body hands this attempt an OpenAI-shaped body even for a
			// /v1/messages client, so the body's own shape decides too.
			pipedBody = executor.EnsureClaudeMessagesFor(pipedBody, provider, model)
		}
		// The OpenAI→Claude conversion merges turns, so a client body whose
		// last message was a tool result can still land on an assistant turn.
		// A prefill is the client's own choice, so it is detected on the
		// pre-conversion body (upstream ensureTrailingUserTurn, claude.js:345-349).
		prefill := translator.ClaudeIntentionalPrefill(body)
		pipedBody = translator.EnsureTrailingUserTurnBody(pipedBody, prefill)

		// OAuth connections (or sk-ant-oat tokens) require Claude-Code-shaped requests:
		// billing-header system block + metadata.user_id + cloaked tools,
		// or the API 429s (anti-abuse fingerprinting).
		if isOAuth || strings.Contains(apiKey, "sk-ant-oat") {
			pipedBody = applyClaudeCloaking(pipedBody, apiKey, handlerutil.GetSessionID(ctx))
			var reqMap map[string]any
			if err := json.Unmarshal(pipedBody, &reqMap); err == nil {
				claudeToolMap = cloakClaudeTools(reqMap)
				if out, err := json.Marshal(reqMap, json.Deterministic(true)); err == nil {
					pipedBody = out
				}
			}
		}
	}

	// Mirror of the Claude-lane gate above for OpenAI-wire attempts: a combo
	// whose earlier members needed the Claude working body hands this attempt
	// a Claude-shaped body (top-level system, tool_use blocks,
	// context_management). Lenient OpenAI endpoints ignore the foreign
	// fields, but strict ones (Gonka/dahl) reject them outright — "Chat
	// completions parameter \"system\" is currently rejected" — so the body's
	// own shape decides here too: convert before the OpenAI filter below.
	// Gemini-native attempts are excluded: their forward path consumes the
	// working body in either shape by design.
	if !upstreamClaude && !providerCfg.IsGeminiNative() &&
		!executor.UpstreamSpeaksResponses(provider, wireModel, providerCfg) &&
		isClaudeMessagesBody(pipedBody) {
		if converted, err := translator.TranslateClaudeToOpenAI(pipedBody); err == nil {
			pipedBody = converted
		} else {
			log.Warn("fallback", "claude→openai conversion failed", "provider", provider, "model", model, "error", err)
		}
	}

	// A body that asked for thinking summaries must not also carry the
	// redact-thinking beta: it asks Anthropic for signature-only thinking blocks
	// and would blank exactly what the client requested. The header map is
	// shared with the registry, so this edits a request-local copy.
	if isAnthropic && thinking.BodyMentionsThinking(pipedBody) && executor.WantsThinkingSummaries(pipedBody) {
		providerCfg.StaticHeaders = providers.WithoutBetaFlag(
			providerCfg.StaticHeaders, providers.AnthropicBetaRedactThinking,
		)
	}

	if isAnthropic {
		// The caller's own beta flags are merged into the upstream request
		// instead of being dropped: a client asking for a beta the gateway does
		// not list would be refused without ever being told why. The registry
		// header map is shared, so this edits a request-local copy.
		if clientBeta := handlerutil.GetClientAnthropicBeta(ctx); clientBeta != "" {
			merged := providers.MergeAnthropicBeta(providerCfg.StaticHeaders["Anthropic-Beta"], clientBeta)
			if merged != "" {
				providerCfg.StaticHeaders = providers.WithHeader(providerCfg.StaticHeaders, "Anthropic-Beta", merged)
			}
		}

		// Claude OAuth wants x-claude-code-session-id to agree with the
		// metadata.user_id the cloak generates, otherwise the API sees two
		// different sessions for one request.
		if isOAuth || strings.Contains(apiKey, "sk-ant-oat") {
			if sid := claudeSessionIDFromBody(pipedBody); sid != "" {
				if providerCfg.StaticHeaders["x-claude-code-session-id"] == "" {
					providerCfg.StaticHeaders = providers.WithHeader(
						providerCfg.StaticHeaders, "x-claude-code-session-id", sid,
					)
				}
			}
		}
	}

	// Sanitize tool schemas for all OpenAI-compatible providers (opencode, gemini-openai, etc.)
	// Fixes misplaced `required` inside `properties` and missing `items` for arrays.
	if sanitized, err := translator.SanitizeOpenAITools(pipedBody); err == nil && sanitized != nil && string(sanitized) != string(pipedBody) {
		log.Debug("fallback", "sanitized tools", "provider", provider, "model", model, "conn", connectionID[:min(8, len(connectionID))], "beforeBytes", len(pipedBody), "afterBytes", len(sanitized))
		pipedBody = sanitized
	} else if err != nil {
		log.Warn("fallback", "sanitize failed", "provider", provider, "model", model, "error", err)
	}
	// DeepSeek answers 400 "Tool names must be unique" for a request that
	// declares the same tool twice, so same-name definitions are collapsed at
	// the last point before dispatch — after every conversion (OpenAI →
	// Claude for an Anthropic upstream included), like upstream
	// dedupeTools in open-sse/handlers/chatCore.js. Scoped by model id, so no
	// other provider's tool array is touched.
	if deduped := translator.DedupeToolsDeepSeek(pipedBody, model); len(deduped) != len(pipedBody) {
		log.Debug("fallback", "deduped duplicate tool names", "provider", provider, "model", model)
		pipedBody = deduped
	}
	// DeepSeek (and Kimi) thinking mode requires every assistant message echoed
	// back with a reasoning_content field whenever the request declares tools;
	// OpenAI-shaped clients drop it when replaying history, and the API answers
	// 400 ("The reasoning_content in the thinking mode must be passed back to
	// the API") without it. A placeholder satisfies the validator; reasoning the
	// client really sent is preserved. Port of upstream
	// utils/reasoningContentInjector.js, run at the same last-point-before-
	// dispatch stage as the tool collapse above. Internal provider/model rules
	// decide applicability (any provider serving a deepseek/kimi model id), so
	// the call itself is unconditional on non-Claude lanes.
	if !upstreamClaude {
		pipedBody = executor.InjectReasoningContent(pipedBody, provider)
		if provider == "deepseek" {
			// DeepSeek V4 models think by default and reject required/named
			// tool_choice while thinking is on ("Thinking mode does not
			// support this tool_choice"); downgrade the pin to auto so the
			// turn is served instead of failing with 400.
			pipedBody = executor.NormalizeDeepSeekThinkingToolChoice(pipedBody)
		}
	}

	// Fit tool names exceeding MaxToolNameLength (64 chars) to prevent upstream HTTP 400.
	fittedBody, fittedToolMap := translator.FitToolNames(pipedBody)
	if len(fittedToolMap) > 0 {
		log.Debug("fallback", "fitted long tool names", "provider", provider, "model", model, "count", len(fittedToolMap))
		pipedBody = fittedBody
		w = executor.NewToolNameRestoringWriter(w, fittedToolMap)
		ctx = translator.WithToolNameMap(ctx, fittedToolMap)
		if claudeToolMap == nil {
			claudeToolMap = make(map[string]string, len(fittedToolMap))
		}
		for k, v := range fittedToolMap {
			claudeToolMap[k] = v
		}
	}

	// (The remote-image prefetch runs earlier in this pipeline, before
	// translation — see the G11 note above StripLegacyMediaForModel.)

	// Codex Fast intent: the account's stored preference is the fallback, and a
	// body that carries its own intent wins. Applied after every body rewrite
	// above so a saver or a prefetch cannot reorder or drop the service tier.
	var accountFastOpt *bool
	if connData != nil && connData.ProviderSpecificData != nil {
		if v, ok := connData.ProviderSpecificData["codexFastMode"].(bool); ok {
			accountFastOpt = &v
		}
	}
	if fastBody, modified := ApplyCodexFastMode(ctx, pipedBody, provider, accountFastOpt); modified {
		pipedBody = fastBody
	}

	// Unified thinking normalisation, outbound half (port of open-sse
	// applyThinking and filterToOpenAIFormat). Runs last on the wire body so
	// no converter can resurrect a dialect the target rejects. Claude-native
	// clients author their own Claude thinking and keep their existing
	// handling.
	//
	// The target format is the wire the upstream speaks, not the shape the
	// client sent: a Responses-native upstream (opencode, muse, a custom
	// node on a /responses endpoint) reads reasoning:{effort,summary} and
	// rejects a top-level reasoning_effort, so the pass runs there too —
	// upstream applies the thinking pass for every target format
	// (open-sse/translator/index.js:137). The mandatory-reasoning clamp is
	// part of the writer, so the Responses lane gets it as well.
	if !claudeNative {
		target := "openai"
		switch {
		case executor.UpstreamSpeaksResponses(provider, wireModel, providerCfg):
			target = "openai-responses"
		case isAnthropic || upstreamClaude:
			// A provider whose own endpoint speaks the Messages format
			// (minimax-code on the mavis gateway) gets the Claude wire: its
			// body was converted above, and the OpenAI filter would strip the
			// tool_use blocks and rewrite its tools into a shape the Messages
			// API rejects.
			target = "claude"
		}
		pipedBody = thinking.ApplyJSON(pipedBody, target, provider, wireModel, thinkingIntent)
		if target == "openai" && !providerCfg.IsGeminiNative() {
			filtered, filterErr := translator.FilterToOpenAIFormatJSON(pipedBody, translator.FilterOptions{
				PreserveCacheControl: providers.PreservesCacheControl(provider),
			})
			if filterErr != nil {
				// The request lost every message. The upstream answers an
				// empty messages array with a 400, so the gateway says so
				// itself instead of spending the call.
				return &upstreamError{
					StatusCode: http.StatusBadRequest,
					Body:       []byte(`{"error":{"type":"invalid_request_error","message":"the request carries no messages"}}`),
				}
			}
			pipedBody = filtered
		}
	}

	// A custom openai-compatible node answers 400 "max_tokens and
	// max_completion_tokens cannot both be set" on a streaming request that
	// carries both (repro: bansos/gpt-6-luna on api.sakoo.biz.id — whose
	// backend is GitHub models). A client may spell either field; when both
	// are present the explicit max_completion_tokens value wins and
	// max_tokens is dropped, and when the client sent neither the upstream's
	// own default is honoured.
	//
	// The condition is the wire the body is in, not the client endpoint that
	// reached here: a /v1/responses client is converted to Chat Completions
	// before this point when the target speaks Chat (a custom
	// openai-compatible node), and that conversion keeps both fields as sent.
	// Gating on the endpoint alone left the pair on the wire for exactly the
	// lane this fix came from. A Claude body and a Responses body carry
	// neither field, so the normalizer is a no-op there.
	if !claudeNative && !upstreamClaude && !executor.UpstreamSpeaksResponses(provider, wireModel, providerCfg) {
		pipedBody = normalizeChatTokenFields(pipedBody)
	}

	// Strict pattern validation: strip regex lookarounds and malformed patterns
	// that OpenAI, DeepSeek, and strict JSON Schema validators reject with HTTP 400.
	if !claudeNative && !upstreamClaude {
		pipedBody = sanitizeOutboundToolSchemas(pipedBody, provider)
	}

	// Strict OpenAI-compatible upstreams (Mistral-hosted DeepSeek/GLM lanes,
	// Mistral Vibe) reject a replayed reasoning trace in assistant history with
	// 422 extra_forbidden. Strip it from the wire body after every rewrite
	// above — including InjectReasoningContent and the thinking pass — so no
	// later stage can put the field back. Provider-scoped quirk; other lanes
	// keep their reasoning verbatim. Port of upstream #4220 dropMessageFields.
	if !claudeNative && !upstreamClaude {
		pipedBody = executor.StripReasoningContentFromHistory(pipedBody, provider)
	}

	start := time.Now()
	metrics := &streamMetrics{}
	var fwdErr error

	// The names behind this in-flight request. The forwarder carries both: for
	// a combo request RequestedModel is the combo the client asked for and
	// ComboName marks that a combo served it, while model/provider name the
	// member that is doing the work. The dashboard animates exactly that hop.
	requestedName := f.RequestedModel
	if requestedName == "" {
		requestedName = translator.RequestedModelFromContext(ctx)
	}
	comboName := f.ComboName
	usagetracker.GetTracker().TrackPendingRequested(requestedName, comboName, model, provider, connectionID, true, false, isStream)
	defer func() {
		hasErr := fwdErr != nil
		usagetracker.GetTracker().TrackPendingRequested(requestedName, comboName, model, provider, connectionID, false, hasErr, isStream)
	}()

	// A connection bound to a pool that cannot serve traffic must fail before
	// anything is sent: the first request is the one that would otherwise
	// escape from the real IP while the error only shows on the next attempt.
	httpClient, clientErr := h.getClientForConnectionCtx(ctx, connData)
	if clientErr != nil {
		// Marshalled, not concatenated: the pool name is user-supplied and a
		// quote in it produced a body that no longer parsed as JSON, so both
		// the client and the diagnostics reader saw "request failed" instead
		// of why the egress refused the request.
		errBody, mErr := json.Marshal(map[string]any{
			"error": map[string]string{"type": "proxy_error", "message": clientErr.Error()},
		})
		if mErr != nil {
			errBody = []byte(`{"error":{"type":"proxy_error","message":"proxy pool unavailable"}}`)
		}
		fwdErr = &upstreamError{StatusCode: http.StatusBadGateway, Body: errBody}
		// Failing closed on an unusable pool is a failed upstream attempt, and
		// upstream records it: the same condition throws out of proxyFetch.js
		// ("Proxy required but failed"), inside executor.execute, so chatCore.js
		// catches it and writes both the requestDetails error row and the
		// isError TrackPending. Assigning fwdErr before returning is also what
		// makes the deferred TrackPending above report isError=true, which is
		// how the topology card learns this provider failed.
		connName, connEmail := identityNames(h.connIdentityKVOr(f, connectionID))
		proxyFailInfo := &UsageLogInfo{
			Provider:              provider,
			Model:                 model,
			ConnectionID:          connectionID,
			ConnName:              connName,
			ConnEmail:             connEmail,
			Endpoint:              endpoint,
			IsStream:              isStream,
			Egress:                resolveEgress(connData, providerCfg).LogValue(),
			OriginalInputTokens:   origTokens,
			SavedTokens:           savedTokens,
			SavedPercent:          savedPct,
			CompressionDurationMs: compressDurMs,
		}
		h.fillEgressIP(proxyFailInfo, connData, providerCfg)
		h.LogFailure(
			ctx,
			proxyFailInfo,
			nil,
			fwdErr,
			time.Since(start).Milliseconds(),
			body,
			metrics,
		)
		log.WarnCtx(ctx, "fallback", "upstream blocked by proxy egress", "provider", provider, "model", model, "error", clientErr)
		return fwdErr
	}
	// The client carries the strict-proxy marker itself, but the executors'
	// DoRequest path sees only ctx, so the decision travels on both. A
	// connection with nothing proxied at all is left unmarked: strict there
	// means "never replay this request directly", not "a proxy must exist".
	if connData != nil && (connData.ProxyPoolID != "" || connData.ConnectionProxyEnabled || connData.StrictProxy) {
		ctx = internalproxy.WithStrictProxy(ctx, true)
	}
	if providers.IsLocalByDesign(provider) {
		ctx = internalproxy.WithAllowLoopback(ctx)
	}
	sessionID := handlerutil.GetSessionID(ctx)

	// The outbound guardrail tap goes here, not inside a response handler:
	// this is the one point every dispatch path shares, so a provider with a
	// registered executor is covered by exactly the same policy as one
	// without. Placing it per handler left every executor-backed provider —
	// which is most of the catalog — completely unfiltered, while the unit
	// tests, which exercise a provider with no executor, still passed.
	//
	// The resolved policy goes on the context so the executors pick it up
	// where they write, and a stream is tapped at the writer itself, because a
	// buffered body could still be judged whole but a stream cannot be taken
	// back once its first byte is out.
	ctx = h.withOutboundPolicy(ctx)
	gtapWriter, gtap := guardrailTap(ctx, w, endpoint, isStream)
	if gtap != nil {
		// Closed on the way out so the held window is discharged on the error
		// paths below as well as the success one.
		w = gtapWriter
		defer gtap.Close()
	}

	// Provider-scope capacity limits (docs/provider-limits-plan.md, PR 2). A custom
	// provider is one upstream endpoint shared by every connection under it, so its
	// RPM/TPM/concurrency are enforced here — once per attempt, against the body
	// about to be sent — rather than in a middleware: the provider is only known
	// after model resolution, and a refusal must fail over to the next candidate
	// instead of ending the request.
	//
	// The slot is released when this attempt ends, on every path including
	// failover. Holding it for the rest of the request would let one pass lock the
	// node out of the concurrency it was granted (D6).
	providerSlot, providerRefusal := h.acquireProviderAttempt(ctx, provider, model, connectionID, pipedBody)
	if providerRefusal != nil {
		return providerRefusal
	}
	if providerSlot != nil {
		defer providerSlot.Release()
	}

	// Hand the usage meter a way to reconcile the limiter's TPM reservations —
	// the caller's own and this provider's — against what the turn actually cost.
	//
	// Both are read back off the context rather than recomputed: the limiter
	// estimated from the body it had already read, and estimating twice from a
	// body that may have been rewritten since would settle the charge against a
	// number that was never charged.
	reserved, keyReserved := middleware.ReservedTokensFromContext(ctx)
	if (keyReserved || providerSlot != nil) && h.RateLimiter != nil {
		clientKey := requestKeyFromContext(ctx)
		ctx = middleware.WithTokenSettler(ctx, func(actual int) {
			if keyReserved && clientKey != nil {
				if limit := h.RateLimiter.EffectiveTPM(h.rateLimitDefaults(), clientKey); limit > 0 {
					h.RateLimiter.SettleTokenUsage(clientKey.ID, limit, reserved, actual)
				}
			}
			// The provider's TPM is charged prompt-side and settled with the
			// turn's prompt+completion total, which is the accounting the plan
			// chose (D7, decision 3).
			providerSlot.Settle(actual)
		})
	}

	// Inject served route response headers (x-9router-provider, x-9router-model, etc.)
	// before any executor or forwarding function writes headers to w.
	injectRouteHeaders(w, provider, model, f.ComboName, f.Attempts)

	if exec := resolveExecutor(provider, wireModel, providerCfg, claudeNative, upstreamClaude); exec != nil {
		execReq := &executor.Request{
			Ctx:            ctx,
			Client:         httpClient,
			Config:         providerCfg,
			Provider:       provider,
			APIKey:         apiKey,
			Body:           pipedBody,
			IsStream:       isStream,
			ClaudeClient:   endpoint == "/v1/v1/messages" || endpoint == "/v1/messages",
			TranslateResp:  translateResponse,
			ConnectionID:   connectionID,
			SessionID:      sessionID,
			ToolNameMap:    claudeToolMap,
			UpstreamClaude: upstreamClaude && !claudeNative,
			ResponseBuf:    &streamNoteWriter{w: &metrics.ResponseBuf, note: metrics.NoteOutput},
			StartTime:      start,
			TTFT:           &metrics.TTFT,
		}
		// client_id cloaking: hand the connection's providerSpecificData
		// (fingerprintId) to executors that mimic an official client.
		if connData != nil && len(connData.ProviderSpecificData) > 0 {
			execReq.ConnData = connData.ProviderSpecificData
		}
		// Cross-process session coordination (e.g. Freebuff leases): nil
		// when no repo (tests), so executors fall back to memory only.
		if h.Repo != nil {
			execReq.Leases = h.Repo
			execReq.ConnUpdater = h.Repo
		}
		fwdErr = exec(w, execReq)
		execReq.Release()
	} else if providerCfg.IsGeminiNative() {
		fwdErr = h.forwardGeminiNativeRequest(ctx, w, provider, providerCfg, apiKey, connectionID, pipedBody, isStream, translateResponse, metrics, httpClient)
	} else {
		fwdErr = h.forwardRequest(ctx, w, providerCfg, apiKey, pipedBody, isStream, translateResponse, metrics, httpClient, provider, upstreamClaude, claudeNative)
	}

	// A tap that cut the stream must win over whatever the dispatch returned:
	// the dispatch succeeded as far as it knew, so a blocked stream would
	// otherwise be logged, billed, and cooled down as a served turn.
	fwdErr = guardrailStreamOutcome(gtap, fwdErr)

	// A first-byte timeout is reclassified here, at the single point where
	// every attempt passes: the pinned lane, the account-rotation loop and
	// the combo lane all call this function, so each of them sees the same
	// classification.
	//
	// The reclassification matters for two decisions. The client gets a 504
	// instead of a 502, because the gateway waited and nothing answered —
	// that is a timeout, not a bad upstream. And the account is not blamed:
	// the failure is not an upstreamError carrying a retryable status, so the
	// pool-fitness and lock paths leave the connection alone. A provider that
	// is merely slow must not be recorded as broken, or a healthy pool drains
	// itself the first time it is under load.
	if fwdErr != nil && !errors.Is(fwdErr, internalproxy.ErrResponseStarted) {
		if timedOut, waited := firstByteTimeoutError(ctx, fwdErr); timedOut {
			log.WarnCtx(ctx, "fallback", "first-byte timeout, rotating without locking",
				"provider", provider, "model", model, "conn", connectionID,
				"waitedMs", waited.Milliseconds())
			return firstByteTimeoutUpstreamError(waited)
		}
	}

	var ue *upstreamError
	if errors.As(fwdErr, &ue) && ue.StatusCode == http.StatusUnauthorized && connectionID != "" && !lebrelNativeConnData(connData) {
		// The native Lebrel lane renews a stale session itself: the
		// account's cookie is replaced in the pool when the upstream
		// refuses it. There is no OAuth refresh token to exchange here,
		// so the reactive refresh would only log a failure that says
		// nothing about the real cause.
		refreshedKey, _, rErr := h.forceRefreshOAuthToken(connectionID)
		if rErr != nil {
			log.WarnCtx(ctx, "fallback", "reactive 401 token refresh failed", "conn", connectionID, "provider", provider, "error", rErr)
		} else if refreshedKey != "" && refreshedKey != apiKey {
			log.InfoCtx(ctx, "fallback", "reactive 401 token refresh success, retrying request", "conn", connectionID)
			apiKey = NormalizeProviderToken(provider, refreshedKey)
			// The retry reuses this metrics value, and the first attempt may
			// already have captured chunks before the 401. Reset it so the
			// rate and max-gap metrics describe the retry alone instead of
			// blending two attempts and counting the refresh pause as a gap.
			metrics.Reset()
			if exec := resolveExecutor(provider, wireModel, providerCfg, claudeNative, upstreamClaude); exec != nil {
				retryReq := &executor.Request{
					Ctx:            ctx,
					Client:         httpClient,
					Config:         providerCfg,
					Provider:       provider,
					APIKey:         apiKey,
					Body:           pipedBody,
					IsStream:       isStream,
					ClaudeClient:   endpoint == "/v1/v1/messages" || endpoint == "/v1/messages",
					TranslateResp:  translateResponse,
					ConnectionID:   connectionID,
					SessionID:      sessionID,
					ToolNameMap:    claudeToolMap,
					UpstreamClaude: upstreamClaude && !claudeNative,
					ResponseBuf:    &streamNoteWriter{w: &metrics.ResponseBuf, note: metrics.NoteOutput},
					StartTime:      start,
					TTFT:           &metrics.TTFT,
				}
				// Same client_id cloaking as the first attempt: a refreshed
				// retry without ConnData would fall back to a random id and
				// re-brand the request mid-conversation.
				if connData != nil && len(connData.ProviderSpecificData) > 0 {
					retryReq.ConnData = connData.ProviderSpecificData
				}
				if h.Repo != nil {
					retryReq.Leases = h.Repo
				}
				fwdErr = exec(w, retryReq)
				retryReq.Release()
			} else if providerCfg.IsGeminiNative() {
				fwdErr = h.forwardGeminiNativeRequest(ctx, w, provider, providerCfg, apiKey, connectionID, pipedBody, isStream, translateResponse, metrics, httpClient)
			} else {
				fwdErr = h.forwardRequest(ctx, w, providerCfg, apiKey, pipedBody, isStream, translateResponse, metrics, httpClient, provider, upstreamClaude, claudeNative)
			}
		}
	}

	// Codex answers an exhausted 5h/7d window with a 429 carrying
	// usage_limit_reached and the exact reset. Caching it lets the next
	// picker pass skip this account instead of spending a request to
	// rediscover the same 429 (mirrors the Antigravity quota cache).
	//
	// When the body carries no reset, read live quota instead — throttled to
	// one wham call per 30s per connection. That only blocks the account if
	// the reading is actually exhausted, so a per-request or burst 429 on an
	// otherwise healthy account caches a healthy reading and blocks nothing.
	if errors.As(fwdErr, &ue) && provider == "codex" && connectionID != "" && ue.StatusCode == http.StatusTooManyRequests {
		if resetAt := NoteCodexQuotaError(connectionID, ue.StatusCode, ue.Body); resetAt != nil {
			log.InfoCtx(ctx, "fallback", "codex quota exhausted, cached until reset", "conn", shortConnID(connectionID), "resetAt", resetAt.Format(time.RFC3339))
		} else if _, qErr := RefreshCodexQuota(ctx, httpClient, connectionID, apiKey); qErr != nil {
			log.DebugCtx(ctx, "fallback", "codex quota refresh failed", "conn", shortConnID(connectionID), "error", qErr)
		}
	}

	latencyMs := time.Since(start).Milliseconds()

	// Lightweight request trace for /debug/traces (provider/model latency).
	completed := fwdErr == nil
	if !completed && isClientCanceled(ctx, fwdErr) && metrics != nil && metrics.ResponseBuf.Len() > 0 {
		completed = true
	}
	if !completed && (metrics == nil || metrics.ResponseBuf.Len() == 0) {
		clearRouteHeaders(w)
	}

	status := "error"
	var zc *internalproxy.ZeroContentError
	if completed {
		status = strconv.Itoa(http.StatusOK)
	} else if isClientCanceled(ctx, fwdErr) {
		status = strconv.Itoa(StatusClientClosedRequest)
	} else if errors.As(fwdErr, &zc) {
		status = strconv.Itoa(http.StatusOK)
	} else if ue, ok := fwdErr.(*upstreamError); ok && ue.StatusCode > 0 {
		status = strconv.Itoa(ue.StatusCode)
	}
	tracing.Record(tracing.Span{
		Provider:   provider,
		Model:      model,
		Status:     status,
		DurationMs: latencyMs,
		TTFTMs:     metrics.TTFT,
	})

	usage := translator.GetAndClearUsage(ctx)
	if completed {
		// A dashboard "Test" probe (POST /api/models/test) is dispatched into
		// this very handler, and it reaches the provider for real — but it is
		// not operator traffic. Recording it wrote a usageHistory row and a
		// byProvider bucket, so the probed provider appeared on the Usage
		// Overview topology map having "served" a request nobody sent, and
		// the daily totals counted a token bill that was never metered
		// (#280). Every other probe side effect here is already gated on the
		// context; this is the one that was not.
		if handlerutil.IsProbeContext(ctx) {
			fwdErr = nil
			return nil
		}
		// Clear any existing model lock and account-scoped cooldown on
		// success (matching Next.js clearAccountError/resetAccountState),
		// so an account that recovered is not kept out of rotation until
		// the cooldown expires on its own. One guarded statement does
		// the three clears the code used to issue separately: with no
		// lock, cooldown or error state present — the common case — it
		// matches zero rows and takes no row lock (review F1; see
		// ClearConnectionSuccessState).
		lockKey := canonicalLockModel(provider, model)
		if clearErr := h.Repo.ClearConnectionSuccessState(connectionID, lockKey, model); clearErr != nil {
			log.WarnCtx(ctx, "fallback", "success state clear failed", "provider", provider, "model", lockKey, "conn", connectionID, "error", clearErr)
		}
		// A served request proves the account is usable again, so drop any
		// cached quota block rather than leaving it to expire on its own.
		if provider == "codex" {
			ClearCodexQuotaBlock(connectionID)
		}
		// A served request proves the model is alive, so a badge recorded by
		// an earlier 410 must not outlive it (#179).
		h.clearModelDeprecation(provider, model)
		if usage == nil {
			usage = &translator.OpenAIUsage{}
		}
		reqModel := f.RequestedModel
		if reqModel == "" {
			reqModel = translator.RequestedModelFromContext(ctx)
		}
		if reqModel == "" {
			reqModel = model
		}
		protocol := f.Protocol
		if protocol == "" {
			protocol = resolveProtocol(endpoint)
		}
		startedAt := f.StartedAt
		if startedAt.IsZero() {
			startedAt = time.Now().Add(-time.Duration(latencyMs) * time.Millisecond)
		}

		logInfo := &UsageLogInfo{
			Provider:              provider,
			Model:                 model,
			RequestedModel:        reqModel,
			ComboName:             f.ComboName,
			Protocol:              protocol,
			IsStream:              isStream,
			CacheSource:           resolveCacheSource(usage),
			StartedAt:             startedAt,
			ConnectionID:          connectionID,
			APIKey:                apiKey,
			Endpoint:              endpoint,
			Egress:                resolveEgress(connData, providerCfg).LogValue(),
			OriginalInputTokens:   origTokens,
			SavedTokens:           savedTokens,
			SavedPercent:          savedPct,
			CompressionDurationMs: compressDurMs,
		}
		h.fillEgressIP(logInfo, connData, providerCfg)
		logInfo.ConnName, logInfo.ConnEmail = identityNames(h.connIdentityKVOr(f, connectionID))
		h.logUsage(ctx, logInfo, usage, latencyMs, body, metrics)
		if !handlerutil.IsProbeContext(ctx) {
			RecordProviderModelSuccess(provider, model)
		}
		metrics.ResponseBuf.Reset()

		if connData != nil {
			poolID := connData.ResolvedProxyPoolID
			if poolID == "" {
				poolID = connData.ProxyPoolID
			}
			if poolID != "" && poolID != "__none__" && poolID != "direct" {
				smart.DefaultTracker.RecordSuccess(provider, poolID, time.Duration(latencyMs)*time.Millisecond)
			}
		}

		fwdErr = nil
		return nil
	}

	// Consume any terminal usage even when streaming aborts, then persist one
	// failure row. A later fallback attempt gets its own usage holder because
	// the outer handler installs capture once and tryForward never replaces it.
	statusCode := 0
	if errors.As(fwdErr, &ue) {
		statusCode = ue.StatusCode
	} else if errors.As(fwdErr, &zc) {
		statusCode = http.StatusOK
	}
	identity := h.connIdentityKVOr(f, connectionID)
	// Every failure line below carries the egress: a 401/429 from a provider
	// that rate-limits by IP is only diagnosable if the log says whether the
	// request actually left through the pool.
	identity = append(identity, "egress", resolveEgress(connData, providerCfg).LogValue())
	egressIP, egressChanged := h.egressIPSnapshot(connData, providerCfg, connectionID)
	if egressIP != "" {
		identity = append(identity, "egress_ip", egressIP)
	}
	if egressChanged != "" {
		identity = append(identity, "egress_changed", egressChanged)
	}
	connName, connEmail := identityNames(identity)
	reqModel := f.RequestedModel
	if reqModel == "" {
		reqModel = translator.RequestedModelFromContext(ctx)
	}
	if reqModel == "" {
		reqModel = model
	}
	protocol := f.Protocol
	if protocol == "" {
		protocol = resolveProtocol(endpoint)
	}
	startedAt := f.StartedAt
	if startedAt.IsZero() {
		startedAt = time.Now().Add(-time.Duration(latencyMs) * time.Millisecond)
	}

	h.LogFailure(
		ctx,
		&UsageLogInfo{
			Provider:              provider,
			Model:                 model,
			RequestedModel:        reqModel,
			ComboName:             f.ComboName,
			Protocol:              protocol,
			IsStream:              isStream,
			StartedAt:             startedAt,
			ConnectionID:          connectionID,
			ConnName:              connName,
			ConnEmail:             connEmail,
			APIKey:                apiKey,
			Endpoint:              endpoint,
			Egress:                resolveEgress(connData, providerCfg).LogValue(),
			EgressIP:              egressIP,
			EgressChanged:         egressChanged,
			OriginalInputTokens:   origTokens,
			SavedTokens:           savedTokens,
			SavedPercent:          savedPct,
			CompressionDurationMs: compressDurMs,
		},
		usage,
		fwdErr,
		latencyMs,
		body,
		metrics,
	)
	metrics.ResponseBuf.Reset()
	if isClientCanceled(ctx, fwdErr) {
		log.InfoCtx(ctx, "fallback", "client canceled request", append([]any{
			"provider", provider, "model", model,
		}, identity...)...)
	} else if projectProbeCached(connectionID) {
		log.DebugCtx(ctx, "fallback", "upstream skipped (cached no-project)", append([]any{
			"provider", provider, "model", model, "error", fwdErr,
		}, identity...)...)
	} else if errors.As(fwdErr, &zc) {
		log.WarnCtx(ctx, "fallback", "upstream returned zero usable content", append([]any{
			"provider", provider, "model", model,
			"status", statusCode,
		}, identity...)...)
	} else {
		log.WarnCtx(ctx, "fallback", "upstream failed", append([]any{
			"provider", provider, "model", model,
			"status", statusCode, "error", fwdErr,
		}, identity...)...)
	}

	if !errors.As(fwdErr, &zc) {
		observ.IncUpstreamError(provider, model, statusCode)
		if !handlerutil.IsProbeContext(ctx) && !isClientCanceled(ctx, fwdErr) && providerBreakerShouldCount(provider, fwdErr) {
			RecordProviderModelFailure(provider, model)
		}
	}
	// A client that hung up is not an upstream failure. Returning the raw error
	// here made every abort surface as a bare 502 at the write sites in chat.go:
	// the caller saw "upstream error: context canceled" and the request log
	// recorded a 5xx for a disconnect the gateway did not cause. The combo path
	// already reports this as 499, so the two agree.
	if isClientCanceled(ctx, fwdErr) {
		return clientClosedError()
	}
	return fwdErr
}

// clientClosedError is the answer a client abort gets on every path: the
// canonical 499 with the body the combo path has always sent. Upstream #5639
// made the abort a first-class outcome — it is not a provider failure, so it
// must not be re-shaped into a 502 on the way to the client.
//
// The helper exists so every path builds the SAME error: a caller that sees
// one cannot tell which path answered it.
func clientClosedError() *upstreamError {
	return &upstreamError{StatusCode: StatusClientClosedRequest, Body: []byte(clientClosedBody)}
}

// isClientCanceled reports whether the client that asked for this response
// went away. A deadline the gateway set for itself is not that: the dashboard
// model probe wraps its own call in a 45s timeout, and treating that expiry as
// a hangup reported "HTTP 499: client closed request" for a model that was
// merely still queued upstream. Only an explicit cancel counts, plus the 499
// this package already produced.
func isClientCanceled(ctx context.Context, err error) bool {
	if ctx != nil && errors.Is(ctx.Err(), context.Canceled) {
		return true
	}
	var ue *upstreamError
	if errors.As(err, &ue) && ue.StatusCode == StatusClientClosedRequest {
		return true
	}
	return false
}

// applyTokenSavers runs RTK compression and prompt injection on the request body.
// claudeNative indicates the body is in Claude Messages format (endpoint
// /v1/messages): system prompts must go to the top-level "system" field —
// a role:"system" message is rejected by the Anthropic API.
// false from compress/inject means nothing changed (or unparseable) — keep original, not a failure.
//
// Results are cached per request (token_saver_cache.go): every fallback
// attempt receives the same client body, so only the first attempt for a
// given (body, claudeNative) pays the compression cost.
func (h *ChatHandler) applyTokenSavers(ctx context.Context, body []byte, claudeNative bool) ([]byte, int, int, int) {
	cache := tokenSaverCacheFrom(ctx)
	if cache == nil {
		return h.applyTokenSaversUncached(ctx, body, claudeNative)
	}
	key := tokenSaverCacheKey{bodyHash: sha256.Sum256(body), claudeNative: claudeNative}
	if e, ok := cache.get(key); ok {
		return e.body, e.origTokens, e.savedTokens, e.savedPct
	}
	out, origTokens, savedTokens, savedPct := h.applyTokenSaversUncached(ctx, body, claudeNative)
	cache.put(key, tokenSaverCacheEntry{body: out, origTokens: origTokens, savedTokens: savedTokens, savedPct: savedPct})
	return out, origTokens, savedTokens, savedPct
}

func (h *ChatHandler) applyTokenSaversUncached(ctx context.Context, body []byte, claudeNative bool) ([]byte, int, int, int) {
	if h.TokenSaver == nil {
		return body, 0, 0, 0
	}
	// Prompt-injection guard: tag (never block) flagged user content. Early
	// detection here means operators can see abuse before it reaches upstream.
	// Toggle via settings.injectionGuardEnabled (off bypasses the scan).
	if h.TokenSaver.InjectionGuardEnabled() {
		if inj := tokensaver.DetectInjection(body); inj.Flagged {
			log.WarnCtx(ctx, "guard", "prompt injection flagged", "reasons", inj.Reasons, "messageId", inj.MessageID)
		}
	}
	out := body
	var origTokens, savedTokens, savedPct int
	rtkEnabled := h.TokenSaver.RTKEnabled()
	inputCompressionEnabled := h.TokenSaver.CavemanInputMode()
	cavemanEnabled := h.TokenSaver.CavemanEnabled()
	autoClarity := cavemanEnabled && h.TokenSaver.CavemanAutoClarity()
	inject := tokensaver.InjectSystemPrompt
	if claudeNative {
		inject = tokensaver.InjectSystemPromptClaude
	}
	if rtkEnabled || inputCompressionEnabled || autoClarity {
		var rtkCfg tokensaver.RTKConfig
		if rtkEnabled {
			rtkCfg = h.TokenSaver.RTKConfig()
		}
		preserveKeywords := ""
		if inputCompressionEnabled {
			preserveKeywords = h.TokenSaver.CavemanPreserveKeywords()
		}
		next, rtkChanged, inputChanged, bypass := tokensaver.ProcessRequestMessages(
			out,
			rtkCfg,
			preserveKeywords,
			rtkEnabled,
			inputCompressionEnabled,
			autoClarity,
		)
		if rtkChanged {
			origTokens = len(out) / 4
			compressedTokens := len(next) / 4
			savedTokens = origTokens - compressedTokens
			savedPct = 0
			if origTokens > 0 {
				savedPct = (savedTokens * 100) / origTokens
			}
			log.InfoCtx(
				ctx, "token_saver", "RTK compressed tool output",
				"orig_est", origTokens,
				"compressed_est", compressedTokens,
				"saved_est", savedTokens,
				"saved_pct", fmt.Sprintf("%d%%", savedPct),
			)
		}
		if rtkChanged || inputChanged {
			out = next
		}
		if cavemanEnabled {
			if !bypass {
				prompt := tokensaver.GetCavemanPromptWithLang(h.TokenSaver.CavemanLevel(), h.TokenSaver.CavemanLanguage())
				if next, did := inject(out, prompt); did {
					out = next
				}
			}
		}
	} else if cavemanEnabled {
		prompt := tokensaver.GetCavemanPromptWithLang(h.TokenSaver.CavemanLevel(), h.TokenSaver.CavemanLanguage())
		if next, did := inject(out, prompt); did {
			out = next
		}
	}
	if h.TokenSaver.PonytailEnabled() {
		prompt := tokensaver.GetPonytailPrompt(h.TokenSaver.PonytailLevel())
		if next, did := inject(out, prompt); did {
			out = next
		}
	}
	if h.TokenSaver.ADHDEnabled() {
		prompt := tokensaver.GetADHDPrompt(h.TokenSaver.ADHDLevel())
		if next, did := inject(out, prompt); did {
			out = next
		}
	}
	// Headroom runs after the in-process savers and before the global prompt, so
	// it never sees the prompt this process is about to add.
	//
	// The client is built per call rather than cached on the handler: the proxy
	// URL is an operator setting that can change while requests are in flight,
	// and a shared client would need a lock around every field read to stay
	// correct. Compress itself fails open on every refusal, so the only cost of
	// not caching is one struct allocation.
	if h.TokenSaver.HeadroomEnabled() {
		if url, timeoutMs := h.TokenSaver.HeadroomEndpoint(); url != "" {
			client := headroom.NewClient(url, "", nil)
			if next, did, err := client.Compress(ctx, out, "", timeoutMs); err == nil && did {
				out = next
			}
		}
	}
	// Global system prompt, last in the chain so the prefix stays the first
	// thing the model reads and the suffix its last word — after every style
	// prompt has been appended in between.
	if h.TokenSaver.SystemPromptEnabled() {
		if prefix := h.TokenSaver.SystemPromptPrefix(); prefix != "" {
			if next, did := tokensaver.InjectPrefixSystemPrompt(out, prefix, claudeNative); did {
				out = next
			}
		}
		if suffix := h.TokenSaver.SystemPromptSuffix(); suffix != "" {
			if next, did := tokensaver.InjectSuffixSystemPrompt(out, suffix, claudeNative); did {
				out = next
			}
		}
	}
	return out, origTokens, savedTokens, savedPct
}

func resolveProtocol(endpoint string) string {
	if endpoint == "/v1/messages" {
		return "Claude-Messages"
	}
	if strings.Contains(endpoint, "gemini") {
		return "Gemini"
	}
	return "OpenAI-Chat"
}

func resolveCacheSource(u *translator.OpenAIUsage) string {
	if u != nil && (u.CachedTokens > 0 || (u.PromptTokensDetails != nil && u.PromptTokensDetails.CachedTokens > 0)) {
		return "Upstream (Provider)"
	}
	return "None"
}

// extractErrorText attempts to extract a human-readable error message from an upstream error JSON body.
// Returns "" when the body isn't parseable or has no message field.
func extractErrorText(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	var rawMap map[string]any
	if err := json.Unmarshal(body, &rawMap); err == nil && rawMap != nil {
		var parts []string
		// 1. Check displayMsg (Tencent / CodeBuddy)
		if dm, ok := rawMap["displayMsg"]; ok {
			if s, ok := dm.(string); ok && s != "" {
				parts = append(parts, s)
			} else if m, ok := dm.(map[string]any); ok {
				if en, ok := m["en"].(string); ok && en != "" {
					parts = append(parts, en)
				} else if zh, ok := m["zh"].(string); ok && zh != "" {
					parts = append(parts, zh)
				}
			}
		}
		// 2. Check msg (Tencent / CodeBuddy, Alibaba, Baidu)
		if len(parts) == 0 {
			if msg, ok := rawMap["msg"].(string); ok && msg != "" {
				parts = append(parts, msg)
			}
		}
		// 3. Check standard error.message or message
		if len(parts) == 0 {
			if errVal, ok := rawMap["error"]; ok {
				if errStr, ok := errVal.(string); ok && errStr != "" {
					parts = append(parts, errStr)
				} else if errMap, ok := errVal.(map[string]any); ok {
					if msg, ok := errMap["message"].(string); ok && msg != "" {
						parts = append(parts, msg)
					}
					if st, ok := errMap["status"].(string); ok && st != "" {
						parts = append(parts, st)
					}
					if details, ok := errMap["details"].([]any); ok {
						for _, d := range details {
							if dm, ok := d.(map[string]any); ok {
								if r, ok := dm["reason"].(string); ok && r != "" {
									parts = append(parts, r)
								}
							}
						}
					}
				}
			}
		}
		if len(parts) == 0 {
			if msg, ok := rawMap["message"].(string); ok && msg != "" {
				parts = append(parts, msg)
			} else if detail, ok := rawMap["detail"].(string); ok && detail != "" {
				parts = append(parts, detail)
			} else if dm, ok := rawMap["detail"].(map[string]any); ok {
				if msg, ok := dm["message"].(string); ok && msg != "" {
					parts = append(parts, msg)
				}
				if st, ok := dm["status"].(string); ok && st != "" {
					parts = append(parts, st)
				}
			}
		}

		res := strings.Join(parts, " ")
		// Append upstream app-level error code if present (AxonRouter JS parity: appendUpstreamCode)
		var codeStr string
		if codeVal, ok := rawMap["code"]; ok && codeVal != nil {
			switch cv := codeVal.(type) {
			case float64:
				if cv > 0 {
					codeStr = strconv.FormatInt(int64(cv), 10)
				}
			case string:
				codeStr = cv
			}
		}
		if codeStr == "" {
			if errVal, ok := rawMap["error"]; ok {
				if errMap, ok := errVal.(map[string]any); ok {
					if c, ok := errMap["code"].(string); ok && c != "" {
						codeStr = c
					}
				}
			}
		}
		if codeStr != "" && res != "" && !strings.Contains(res, codeStr) {
			res = fmt.Sprintf("%s (code %s)", res, codeStr)
		} else if res == "" && codeStr != "" {
			res = fmt.Sprintf("upstream error (code %s)", codeStr)
		}
		if res != "" {
			return res
		}
	}
	trimmed := bytes.TrimSpace(body)
	if bytes.HasPrefix(trimmed, []byte("<!DOCTYPE html")) || bytes.HasPrefix(trimmed, []byte("<html")) {
		lower := strings.ToLower(string(trimmed))
		if strings.Contains(lower, "cloudflare") || strings.Contains(lower, "attention required") {
			return "Cloudflare WAF challenge (Attention Required!): check User-Agent or network proxy"
		}
		if titleStart := strings.Index(lower, "<title>"); titleStart != -1 {
			titleEnd := strings.Index(lower[titleStart:], "</title>")
			if titleEnd != -1 {
				return "upstream returned HTML: " + strings.TrimSpace(string(trimmed[titleStart+7:titleStart+titleEnd]))
			}
		}
		return "upstream returned HTML error page"
	}
	return ""
}

var (
	resetsInRegex           = regexp.MustCompile(`(?i)(?:resets?|try\s+again|retry)\s+(?:in|after)\s+(?:about\s+)?([0-9]+(?:\.[0-9]+)?\s*(?:seconds?|sec|minutes?|min|hours?|hr|ms)\b|[0-9hms\.]+)`)
	codebuddyResetDateRegex = regexp.MustCompile(`(?i)(\d{4}-\d{2}-\d{2})\s+(\d{2}:\d{2}:\d{2})(?:\s*UTC\+?([0-9:]+))?`)
)

func normalizeDurationString(s string) string {
	s = strings.ToLower(strings.TrimRight(strings.TrimSpace(s), "."))
	s = strings.ReplaceAll(s, " ", "")
	for _, suf := range []string{"seconds", "second", "sec"} {
		if strings.HasSuffix(s, suf) {
			return strings.TrimSuffix(s, suf) + "s"
		}
	}
	for _, suf := range []string{"minutes", "minute", "min"} {
		if strings.HasSuffix(s, suf) {
			return strings.TrimSuffix(s, suf) + "m"
		}
	}
	for _, suf := range []string{"hours", "hour", "hr"} {
		if strings.HasSuffix(s, suf) {
			return strings.TrimSuffix(s, suf) + "h"
		}
	}
	return s
}

const (
	minResetCooldown = 5 * time.Second
	maxResetCooldown = 72 * time.Hour
)

// extractResetDuration attempts to extract a structured reset duration from an error payload.
// It parses:
// 1. Google RPC ErrorInfo metadata: quotaResetDelay ("1h12m28.109534319s")
// 2. Text message patterns: "Resets in 1h12m28s."
// 3. Clamps duration between 5 seconds and 2 hours to prevent deadlock / indefinite lockout.
func extractResetDuration(body []byte) (time.Duration, bool) {
	if len(body) == 0 {
		return 0, false
	}

	// 1. Google RPC error details
	var rpcErr struct {
		Error struct {
			Message string `json:"message"`
			Details []struct {
				Metadata map[string]string `json:"metadata"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &rpcErr); err == nil {
		for _, d := range rpcErr.Error.Details {
			if delayStr, ok := d.Metadata["quotaResetDelay"]; ok && delayStr != "" {
				delayStr = strings.TrimRight(delayStr, ".")
				if dur, err := time.ParseDuration(delayStr); err == nil && dur > 0 {
					return clampResetDuration(dur), true
				}
			}
		}
		if rpcErr.Error.Message != "" {
			if matches := resetsInRegex.FindStringSubmatch(rpcErr.Error.Message); len(matches) > 1 {
				raw := normalizeDurationString(matches[1])
				if dur, err := time.ParseDuration(raw); err == nil && dur > 0 {
					return clampResetDuration(dur), true
				}
			}
		}
	}

	// 2. Fallback regex on raw body string
	if matches := resetsInRegex.FindSubmatch(body); len(matches) > 1 {
		raw := normalizeDurationString(string(matches[1]))
		if dur, err := time.ParseDuration(raw); err == nil && dur > 0 {
			return clampResetDuration(dur), true
		}
	}

	// 2b. TokenHarbor retry pattern: "You can send your next request in 59 min 1 s."
	if dur, ok := providers.ParseTokenHarborRetryDuration(string(body)); ok && dur > 0 {
		return clampResetDuration(providers.TokenHarborAdjustedCooldown(dur)), true
	}

	// 3. CodeBuddy date-time pattern (e.g. 2026-09-28 14:30:00 or with UTC offset)
	if matches := codebuddyResetDateRegex.FindSubmatch(body); len(matches) > 2 {
		dateStr := string(matches[1])
		timeStr := string(matches[2])
		tzOffset := "+08:00"
		if len(matches) > 3 && len(matches[3]) > 0 {
			tz := string(matches[3])
			if !strings.Contains(tz, ":") {
				if num, err := strconv.Atoi(tz); err == nil {
					tzOffset = fmt.Sprintf("+%02d:00", num)
				}
			} else if !strings.HasPrefix(tz, "+") && !strings.HasPrefix(tz, "-") {
				tzOffset = "+" + tz
			} else {
				tzOffset = tz
			}
		}
		if tm, err := time.Parse(time.RFC3339, fmt.Sprintf("%sT%s%s", dateStr, timeStr, tzOffset)); err == nil {
			dur := time.Until(tm)
			if dur > 0 {
				return clampResetDuration(dur), true
			}
		}
	}

	return 0, false
}

func clampResetDuration(dur time.Duration) time.Duration {
	if dur < minResetCooldown {
		return minResetCooldown
	}
	if dur > maxResetCooldown {
		return maxResetCooldown
	}
	return dur
}

// extractRetryAfter extracts a retryAfter ISO timestamp from an upstream error JSON body.
// Checks quotaResetDelay, "Resets in X", or common field names: retryAfter, retry_after, resetsAt, resets_at.
// Returns "" when not found or not parseable.
func extractRetryAfter(body []byte) string {
	if dur, ok := extractResetDuration(body); ok {
		return time.Now().UTC().Add(dur).Format(time.RFC3339)
	}
	var parsed struct {
		RetryAfter string `json:"retryAfter"`
		RetryAlt   string `json:"retry_after"`
		ResetsAt   string `json:"resetsAt"`
		ResetsAlt  string `json:"resets_at"`
		Error      struct {
			RetryAfter string `json:"retryAfter"`
			RetryAlt   string `json:"retry_after"`
			ResetsAt   string `json:"resetsAt"`
			ResetsAlt  string `json:"resets_at"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return ""
	}
	if parsed.RetryAfter != "" {
		return parsed.RetryAfter
	}
	if parsed.RetryAlt != "" {
		return parsed.RetryAlt
	}
	if parsed.ResetsAt != "" {
		return parsed.ResetsAt
	}
	if parsed.ResetsAlt != "" {
		return parsed.ResetsAlt
	}
	if parsed.Error.RetryAfter != "" {
		return parsed.Error.RetryAfter
	}
	if parsed.Error.RetryAlt != "" {
		return parsed.Error.RetryAlt
	}
	if parsed.Error.ResetsAt != "" {
		return parsed.Error.ResetsAt
	}
	if parsed.Error.ResetsAlt != "" {
		return parsed.Error.ResetsAlt
	}
	return ""
}

// formatRetryAfter formats an ISO timestamp into a human-readable "reset after Xm Ys" string.
// Returns "" when the timestamp is empty, unparseable, or in the past.
func formatRetryAfter(isoTimestamp string) string {
	if isoTimestamp == "" {
		return ""
	}
	parsed, err := time.Parse(time.RFC3339, isoTimestamp)
	if err != nil {
		return ""
	}
	// time.Until is a Duration in nanoseconds. Dividing by 1000 yielded
	// milliseconds, so a 150s cooldown read as "reset after 41399h" and
	// contradicted the Retry-After header sent alongside it.
	remaining := time.Until(parsed)
	if remaining <= 0 {
		return "reset after 0s"
	}
	totalSec := int((remaining + time.Second - 1) / time.Second) // ceil
	h := totalSec / 3600
	m := (totalSec % 3600) / 60
	s := totalSec % 60
	var parts []string
	if h > 0 {
		parts = append(parts, fmt.Sprintf("%dh", h))
	}
	if m > 0 {
		parts = append(parts, fmt.Sprintf("%dm", m))
	}
	if s > 0 || len(parts) == 0 {
		parts = append(parts, fmt.Sprintf("%ds", s))
	}
	return "reset after " + strings.Join(parts, " ")
}

// claudeSessionIDFromBody reads the session id the cloak wrote into
// metadata.user_id, so it can be echoed in x-claude-code-session-id.
func claudeSessionIDFromBody(body []byte) string {
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		return ""
	}
	meta, _ := req["metadata"].(map[string]any)
	if meta == nil {
		return ""
	}
	userID, _ := meta["user_id"].(string)
	return extractClaudeSessionIdFromUserId(userID)
}

func isAccountAuthFailure(lower string) bool {
	return strings.Contains(lower, "no credentials") ||
		strings.Contains(lower, "invalid_grant") ||
		strings.Contains(lower, "invalid token") ||
		strings.Contains(lower, "token type is not supported") ||
		strings.Contains(lower, "authentication expired") ||
		strings.Contains(lower, "token expired") ||
		strings.Contains(lower, "account suspended") ||
		strings.Contains(lower, "account disabled") ||
		strings.Contains(lower, "incorrect api key") ||
		strings.Contains(lower, "invalid api key") ||
		strings.Contains(lower, "organization is not supported") ||
		strings.Contains(lower, "insufficient funds for organization") ||
		strings.Contains(lower, "terms of service") ||
		strings.Contains(lower, "tos_violation") ||
		strings.Contains(lower, "disabled in this account")
}

// isModelQuotaText reports a refusal that names one model's quota rather than
// the account's standing. These lock the model, not the connection: a Qoder
// account whose paid models are out of credits still serves its free ones, and
// parking the whole connection answered `dfmodel` with "all in cooldown" after
// a single `dmodel` refusal.
func isModelQuotaText(errorText string) bool {
	upper := strings.ToUpper(errorText)
	return strings.Contains(upper, "QUOTA_EXHAUSTED") ||
		strings.Contains(errorText, "Individual quota reached") ||
		strings.Contains(upper, "MODEL_CAPACITY_EXHAUSTED") ||
		strings.Contains(upper, "CONCURRENCY CAPACITY") ||
		strings.Contains(upper, "MODEL_CONCURRENCY") ||
		// DeepAI paid machine requirement (unmetered models remain available)
		strings.Contains(upper, "MACHINE_REQUIRED") ||
		strings.Contains(upper, "FREE DAILY THEOS") ||
		strings.Contains(upper, "DAILY FREE THEOS") ||
		// Qoder's billing envelope: code 110/112 or a pricingUrl field
		// (qoderIsBillingBlock). The refusal is per model — the account's
		// free models keep working while a paid one is out of credits.
		strings.Contains(upper, "PRICINGURL") ||
		strings.Contains(upper, "PRICING_URL") ||
		// Qoder's queue window (qoderQueuedTimeout): the model is briefly out
		// of capacity, which throttles that model alone. Locking the account
		// here parked every other model on it behind one busy queue.
		strings.Contains(upper, "STILL QUEUED")
}

func mentionsGate(lower string) bool {
	return strings.Contains(lower, "is not supported") ||
		strings.Contains(lower, "not supported") ||
		strings.Contains(lower, "model access is disabled") ||
		strings.Contains(lower, "endpoint is unavailable")
}

// isModelScopedError reports whether an upstream retryable error is
// specific to the requested model (e.g. 429 model quota, 402 insufficient funds
// for paid models, or 401 "model is not supported") rather than an account-scoped
// credential failure. For model-scoped errors, only LockConnectionModel and
// RecordConnectionError are set so that unrelated healthy models on the same account
// remain available.
// isOpencodeFreeTierRefusal reports whether an upstream failure is the OpenCode
// free-tier gate refusing to serve this traffic, rather than a problem with the
// account, key or request.
//
// The gate answers in two shapes, and both mean the same thing — it is not
// serving this egress at that moment:
//
//   - 403 with a body whose type is FreeTierError, when the request does not
//     look like the official client.
//   - 429 with a body whose type is FreeUsageLimitError ("Free usage limit
//     reached. Subscribe to OpenCode Go to keep going"), when the free budget
//     accounted to this egress is spent.
//
// Neither says anything about the caller's credentials, and both are read as a
// verdict on the request by every client — so neither may be forwarded verbatim;
// see opencodeClosureError. The 429 in particular must not cool the account
// down: the account is healthy, the egress is not.
//
// The provider check keeps every other provider's 403/429 handling untouched,
// and the body check keeps a genuine OpenCode auth or billing error on the
// normal path.
func isOpencodeFreeTierRefusal(provider string, ue *upstreamError) bool {
	// Callers pass the wire provider ("oc") and the canonical id ("opencode")
	// interchangeably; the gate's verdict is the same for the alias.
	switch providers.ResolveAlias(provider) {
	case "opencode", "opencode-zen", "opencode-go":
	default:
		return false
	}
	if ue == nil {
		return false
	}
	// Match the error type, not the prose: the gate's message text has already
	// been reworded once.
	switch ue.StatusCode {
	case http.StatusForbidden:
		return bytes.Contains(ue.Body, []byte("FreeTierError"))
	case http.StatusTooManyRequests:
		return bytes.Contains(ue.Body, []byte("FreeUsageLimitError"))
	}
	return false
}

func isModelScopedError(statusCode int, errorText string, model string, bodies ...[]byte) bool {
	if model == "" {
		return false
	}
	lower := strings.ToLower(errorText)
	if isAccountAuthFailure(lower) {
		return false
	}
	// An OpenCode free-tier refusal is an egress verdict, not a model gate:
	// the failover loop answers it by rotating the proxy pool, so it must not
	// be recorded as a model-scoped lock. Matched on the body's error type —
	// the prose is not stable enough to key on, and every other 403 keeps the
	// existing cooldown-only handling (it never rotates a pool). The 429 shape
	// (FreeUsageLimitError) is caught by isOpencodeFreeTierRefusal before this
	// classifier runs; the 403 shape is kept here so a caller that reaches this
	// function directly still never treats the refusal as a model lock.
	if statusCode == http.StatusForbidden {
		for _, body := range bodies {
			if bytes.Contains(body, []byte("FreeTierError")) {
				return false
			}
		}
	}

	// 1. Quota exhaustion markers (Antigravity Claude, etc.) on 429/403/503
	if statusCode == http.StatusTooManyRequests || statusCode == http.StatusForbidden || statusCode == http.StatusServiceUnavailable {
		if isModelQuotaText(errorText) {
			return true
		}
	}

	// 404 / NOT_FOUND: Upstream model not found is always model-scoped with 1 day cooldown
	if statusCode == http.StatusNotFound || strings.Contains(lower, "not found") || strings.Contains(lower, "not_found") || strings.Contains(lower, "requested entity was not found") {
		return true
	}

	// 2. Model-gate verdicts only ever arrive on 400/401/402/403.
	// A 5xx that merely says "not supported" is a node fault, not a model gate.
	switch statusCode {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden:
	default:
		return false
	}

	// 402 Insufficient account funds on providers serving tiered models (e.g. Zen paid models)
	if statusCode == http.StatusPaymentRequired {
		if (strings.Contains(lower, "insufficient account funds") || strings.Contains(lower, "insufficient funds")) &&
			!strings.Contains(lower, "credits are exhausted") && !strings.Contains(lower, "spending limit") {
			return true
		}
	}

	// 400/403 CodeBuddy/Tencent plan-gated model (e.g. personal_free_user) is model-scoped
	if statusCode == http.StatusBadRequest || statusCode == http.StatusForbidden {
		if strings.Contains(lower, "11158") || strings.Contains(lower, "model_not_in_plan") ||
			strings.Contains(lower, "not allowed for user type") || strings.Contains(lower, "当前账号类型暂不支持该模型") {
			return true
		}
	}

	// 401/400/403: Body must name the requested model AND mention that the model is unsupported/disabled
	cleanModel := strings.ToLower(model)
	if idx := strings.LastIndex(cleanModel, "/"); idx != -1 {
		cleanModel = cleanModel[idx+1:]
	}
	if (strings.Contains(lower, cleanModel) || strings.Contains(lower, strings.ToLower(model))) && mentionsGate(lower) {
		return true
	}

	return false
}

func sanitizeOutboundToolSchemas(body []byte, provider string) []byte {
	var bodyMap map[string]any
	if err := json.Unmarshal(body, &bodyMap); err != nil {
		return body
	}
	tools, ok := bodyMap["tools"].([]any)
	if !ok || len(tools) == 0 {
		return body
	}
	normalized, removed := translator.NormalizeToolSchemasForProvider(provider, tools)
	if removed == 0 {
		return body
	}
	bodyMap["tools"] = normalized
	log.Debug("tool_schema", "stripped invalid patterns", "provider", provider, "removed", removed)
	if newBody, err := json.Marshal(bodyMap); err == nil {
		return newBody
	}
	return body
}

// isProxyLocationError reports whether an upstream error is caused by egress IP location restrictions
// (e.g. Google's FAILED_PRECONDITION: "User location is not supported for the API use").
func isProxyLocationError(err error, body []byte) bool {
	if err == nil && len(body) == 0 {
		return false
	}
	text := ""
	if err != nil {
		text = strings.ToLower(err.Error())
	}
	if len(body) > 0 {
		text += " " + strings.ToLower(string(body))
	}
	return strings.Contains(text, "user location is not supported") ||
		(strings.Contains(text, "failed_precondition") && strings.Contains(text, "location")) ||
		strings.Contains(text, "location_not_supported") ||
		strings.Contains(text, "free_tier_region_blocked") ||
		providers.IsTokenHarborEgressIpLimit(text)
}

// isProxyTransportError reports whether an upstream failure appears to be a transport/gateway error
// originating from the proxy relay or proxy connection rather than the model itself.
func isProxyTransportError(err error, statusCode int) bool {
	if statusCode == http.StatusBadGateway || statusCode == http.StatusGatewayTimeout {
		return true
	}
	if err == nil {
		return false
	}
	// HTTP/2 transport failures are classified by their typed error value
	// (AGENTS.md §4.E): a GOAWAY, a stream reset or a dropped h2 connection
	// is the egress leg dying, and the pool that served it has to be
	// penalised. See http2_errors.go for the typed targets and the narrow
	// fallback for the shapes the transports build without a typed value.
	if isH2TransportError(err) {
		return true
	}
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "proxy") ||
		strings.Contains(text, "connect tunnel failed") ||
		strings.Contains(text, "connection refused") ||
		strings.Contains(text, "connection reset") ||
		strings.Contains(text, "i/o timeout") ||
		strings.Contains(text, "context deadline exceeded") ||
		strings.Contains(text, "eof") ||
		// Mid-stream breaks: the upstream connection died after the
		// response had committed, so the attempt returns the body-read
		// error instead of a status. These shapes are the egress leg
		// dying, exactly what pool fitness exists to punish — before
		// they were listed here, a proxy that kept snapping streams
		// (e.g. a 14-in-20s burst through one ISP pool) took no
		// penalty at all and stayed in rotation. Client-side cancels
		// ("context canceled") deliberately stay unmatched: the client
		// leaving says nothing about the pool.
		strings.Contains(text, "response body closed") ||
		strings.Contains(text, "connection closed")
}
