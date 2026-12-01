package chat

import (
	"axonrouter/proxy/internal/log"
	"axonrouter/proxy/internal/observ"
	"axonrouter/proxy/internal/providers"
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"time"
)

var (
	tokenharborHedgeCursor atomic.Uint64
	dahlHedgeCursor        atomic.Uint64
	gonka24HedgeCursor     atomic.Uint64
	freepiHedgeCursor      atomic.Uint64
)

// HedgeAdmissionTimeout returns how long a hedged request may wait for a
// first candidate to commit before the gateway gives the client a
// retryable verdict instead of silence. Zero disables the budget (the
// standing behaviour for providers without a queue-bound pool).
//
// TokenHarbor's free tier is one global GPU queue per model: candidates
// are admitted slowly and silently, so the budget is a stall budget on
// the admission phase only — 90s without a winner means this draw is
// dead and the client retries with fresh tickets. It never applies after
// a winner commits; a flowing stream runs to completion.
//
// Gonka nodes (dahl, gonka24) answer 429s instantly, so total silence is
// a stall, not a queue. The 30s budget mirrors the volatile combo stall
// policy (combo_timeout.go) and closes the same hole on the direct path,
// which has no combo stall gate to fall back on. It also switches the
// race to commit-on-first-write (hedgedResponseWriter): response headers
// alone no longer win, so a candidate that answers headers and then
// stalls cannot hold the client while another account is already
// producing tokens — the first-token semantics the hedge exists for.
//
// A provider strategy overrides all of it (HedgeAdmissionMs): a positive
// value replaces the derived budget, a negative one turns the budget off
// entirely — the operator's instant revert if a live provider misbehaves
// under first-commit racing, no redeploy needed.
func (h *ChatHandler) HedgeAdmissionTimeout(provider string) time.Duration {
	if h.Repo != nil {
		if settings, err := h.Repo.GetSettings(); err == nil && settings != nil {
			if strat, ok := settings.ProviderStrategies[provider]; ok && strat.HedgeAdmissionMs != nil {
				switch ms := *strat.HedgeAdmissionMs; {
				case ms > 0:
					return time.Duration(ms) * time.Millisecond
				case ms < 0:
					return 0 // negative: budget explicitly off
				}
				// zero: not an override — fall through to the derived default
			}
		}
	}
	if providers.ResolveAlias(provider) == "tokenharbor" {
		return 90 * time.Second
	}
	if providers.IsGonkaNode(provider) {
		return 30 * time.Second
	}
	return 0
}

// shouldHedgeProvider returns whether speculative multi-account hedging should be
// used for the given provider, along with the delay between candidates and attempt cap.
func (h *ChatHandler) shouldHedgeProvider(provider string) (enabled bool, delay time.Duration, maxAttempts int) {
	delay = 120 * time.Millisecond
	maxAttempts = 2

	// Gonka nodes (dahl, gonka24) run fleets of small accounts behind rapidly
	// fluctuating per-model GPU queues. Speculative hedging enables hitting a
	// freed concurrency slot without stalling the client.
	if providers.IsGonkaNode(provider) {
		enabled = true
		delay = 80 * time.Millisecond
	}

	// free-pi serves from a large harvested account fleet (1.4k+ connections
	// on the production gateway). Like TokenHarbor, racing a fresh slice of
	// the pool beats waiting behind one account — many of those accounts are
	// harvested and expire independently, so the first pick is often dead.
	// The rotating cursor keeps concurrent requests off the same heads.
	if providers.ResolveAlias(provider) == "free-pi" {
		enabled = true
		delay = 75 * time.Millisecond
		maxAttempts = 8
	}

	// TokenHarbor free models sit behind one global GPU queue per model: a
	// single ticket waits silently for tens of seconds and often never lands,
	// while a ladder of tickets across keys puts one of them near the front
	// sooner. Short retry windows (5-15s) mean a fresh ticket can land while
	// older ones are cooling down, so the pool is walked aggressively: 32
	// candidates staggered 75ms apart, 6s waves, 90s total. Owner directive:
	// backend 429s are free collateral; one 200 wins the whole request.
	if providers.ResolveAlias(provider) == "tokenharbor" {
		enabled = true
		delay = 75 * time.Millisecond
		maxAttempts = 32
	}

	if h.Repo != nil {
		if settings, err := h.Repo.GetSettings(); err == nil && settings != nil {
			if strat, ok := settings.ProviderStrategies[provider]; ok {
				if strat.HedgeEnabled != nil {
					enabled = *strat.HedgeEnabled
				}
				if strat.HedgeDelayMs > 0 {
					delay = time.Duration(strat.HedgeDelayMs) * time.Millisecond
				}
				if strat.HedgeMaxAttempts > 0 {
					maxAttempts = strat.HedgeMaxAttempts
				}
			}
		}
	}
	return enabled, delay, maxAttempts
}

// pickHedgeCandidates filters active, non-locked connections for hedging.
// TokenHarbor's free tier is one global GPU queue per model across tens of
// thousands of accounts. Picking the first eight active rows every time
// hammers the same tickets while the rest of the fleet sits idle; sweep the
// active list with a rotating offset so each wave draws a fresh slice.
// The pool is walked once per call, so the cost stays O(len(allConns)).
func (h *ChatHandler) pickHedgeCandidates(allConns []*ProviderConnection, provider, model string, max int) []*ProviderConnection {
	var candidates []*ProviderConnection
	lockKey := canonicalLockModel(provider, model)
	start := 0
	if len(allConns) > max {
		// A process-local cursor spreads concurrent requests over the pool
		// without a shared map or a lock on the hot path.
		switch providers.ResolveAlias(provider) {
		case "tokenharbor":
			start = int(tokenharborHedgeCursor.Add(1) % uint64(len(allConns)))
		case "dahl":
			start = int(dahlHedgeCursor.Add(1) % uint64(len(allConns)))
		case "gonka24":
			start = int(gonka24HedgeCursor.Add(1) % uint64(len(allConns)))
		case "free-pi":
			start = int(freepiHedgeCursor.Add(1) % uint64(len(allConns)))
		}
	}
	for i := 0; i < len(allConns) && len(candidates) < max; i++ {
		c := allConns[(start+i)%len(allConns)]
		if c == nil || c.IsActive != 1 {
			continue
		}
		if h.Repo != nil {
			locked, _ := h.Repo.IsConnectionModelLocked(c.ID, lockKey)
			if !locked && lockKey != model {
				locked, _ = h.Repo.IsConnectionModelLocked(c.ID, model)
			}
			if locked {
				continue
			}
		}
		candidates = append(candidates, c)
		if len(candidates) >= max {
			break
		}
	}
	return candidates
}

// executeHedged dispatches speculative candidates with staggered starts.
// If candidate 0 finishes quickly with 200 OK, candidate 1 is never launched.
// If candidate 0 fails early (e.g. 429), candidate 1 launches immediately.
// If candidate 0 lags beyond hedgeDelay, candidate 1 launches in parallel.
func (h *ChatHandler) executeHedged(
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
	candidates []*ProviderConnection,
	hedgeDelay time.Duration,
	maxAttempts int,
	admissionTimeout time.Duration,
	authTrips *hedgeAuthFailFast,
) error {
	if len(candidates) == 0 {
		return fmt.Errorf("no active connections for hedged provider: %s", provider)
	}
	if len(candidates) > maxAttempts {
		candidates = candidates[:maxAttempts]
	}

	numCandidates := len(candidates)
	resultsChan := make(chan hedgeCandidateResult, numCandidates)
	// An admission budget implies a queue-bound provider whose headers
	// precede output by a wide, useless margin: commit on first write.
	coord := newHedgeCoordinatorMode(numCandidates, admissionTimeout > 0)

	rootCtx, rootCancel := context.WithCancel(ctx)
	defer rootCancel()

	launch := func(idx int) {
		conn := candidates[idx]
		candCtx, candCancel := context.WithCancel(rootCtx)
		coord.setCancel(idx, candCancel)

		hw := newHedgedResponseWriter(w, coord, idx)

		go func() {
			start := time.Now()
			connObj, connData, err := h.getBestConnectionWithContext(candCtx, provider, conn.ID, nil, model)
			if err != nil || connObj == nil {
				resultsChan <- hedgeCandidateResult{
					idx:      idx,
					connID:   conn.ID,
					connName: connObjName(conn),
					err:      err,
					duration: time.Since(start),
				}
				return
			}

			fwdErr := h.tryForwardWithConnection(forwardRequestParams{
				Ctx:               candCtx,
				W:                 hw,
				Provider:          provider,
				Model:             model,
				RequestedModel:    requestedModel,
				ComboName:         comboName,
				Attempts:          idx + 1,
				ConnectionID:      connObj.ID,
				ConnName:          connObjName(connObj),
				ConnEmail:         connObjEmail(connObj),
				ConnData:          connData,
				Body:              body,
				IsStream:          isStream,
				TranslateResponse: translateResponse,
				Endpoint:          endpoint,
			})

			resultsChan <- hedgeCandidateResult{
				idx:      idx,
				connID:   connObj.ID,
				connName: connObjName(connObj),
				err:      fwdErr,
				duration: time.Since(start),
			}
		}()
	}

	// Launch primary candidate
	launch(0)
	nextToLaunch := 1
	activeRunning := 1

	timer := time.NewTimer(hedgeDelay)
	defer timer.Stop()

	// Admission budget: while no candidate has committed, total silence
	// is a stall. When the budget dies the whole hedge is cancelled and
	// the client gets a retryable verdict (see admissionTimeoutError)
	// instead of an open-ended hang. The budget disarms the moment a
	// winner commits — a flowing stream is never cut by it.
	var admissionTimer *time.Timer
	var admissionC <-chan time.Time
	if admissionTimeout > 0 {
		admissionTimer = time.NewTimer(admissionTimeout)
		admissionC = admissionTimer.C
		defer admissionTimer.Stop()
	}

	var lastErr error
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()

		case <-coord.wonChan:
			// A candidate won the race and committed HTTP 200.
			// Drain results until the winning candidate finishes streaming.
			for res := range resultsChan {
				if res.idx == coord.getWinner() {
					if res.err == nil {
						RecordAttemptFromContext(ctx, res.connID, res.connName, provider, model, 200, nil, res.duration.Milliseconds())
						observ.RecordHedgeCandidate(provider, model, "won")
						return nil
					}
					return res.err
				}
			}
			return nil

		case res := <-resultsChan:
			activeRunning--
			if res.err == nil && coord.getWinner() != res.idx {
				// The candidate finished without ever claiming the win: under
				// commit-on-first-write that means it produced headers but no
				// output. Reporting nil here would end the race as "success"
				// with nothing on the wire — treat it as the failure it is.
				res.err = &upstreamError{
					StatusCode: http.StatusBadGateway,
					Body:       []byte(`{"error":{"message":"hedged candidate committed no output","type":"server_error","code":"upstream_unavailable"}}`),
				}
			}
			if res.err == nil && coord.getWinner() == res.idx {
				RecordAttemptFromContext(ctx, res.connID, res.connName, provider, model, 200, nil, res.duration.Milliseconds())
				observ.RecordHedgeCandidate(provider, model, "won")
				return nil
			}

			lastErr = res.err
			RecordAttemptFromContext(ctx, res.connID, res.connName, provider, model, 0, res.err, res.duration.Milliseconds())
			observ.RecordHedgeCandidate(provider, model, "lost")
			h.recordHedgeCandidateFailure(ctx, provider, model, res.connID, res.err)

			// If failure is model-scoped (e.g. context overflow, unsupported media/vision,
			// or cluster-wide concurrency cap), all candidates on this provider/model will fail
			// identically. Fast-fail immediately so outer combo advances to next model without delay.
			var ue *upstreamError
			hasUE := errors.As(res.err, &ue)
			if hasUE && (providers.IsModelFitError(ue.StatusCode, ue.Body) ||
				providers.IsUnsupportedMediaError(ue.StatusCode, ue.Body) ||
				providers.IsModelConcurrencyError(ue.StatusCode, ue.Body)) {
				rootCancel()
				return res.err
			}
			// Identical credential errors from enough candidates describe a
			// global upstream condition, not per-account faults — abort the
			// race and let the caller's classifier take the last error.
			if hasUE && authTrips.record(ue) {
				log.WarnCtx(ctx, "hedging", "identical credential errors across candidates, aborting hedge race",
					"provider", provider, "model", model, "threshold", hedgeAuthFailFastThreshold)
				observ.RecordHedgeCandidate(provider, model, "aborted")
				rootCancel()
				return res.err
			}

			// If no winner yet, launch next candidate immediately instead of waiting for timer
			if coord.getWinner() == -1 && nextToLaunch < numCandidates {
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(hedgeDelay)
				launch(nextToLaunch)
				nextToLaunch++
				activeRunning++
			} else if activeRunning == 0 && coord.getWinner() == -1 {
				// All launched candidates exhausted and none won
				return lastErr
			}

		case <-admissionC:
			if coord.getWinner() != -1 {
				// Raced with a win: the budget no longer applies.
				admissionC = nil
				continue
			}
			observ.RecordHedgeCandidate(provider, model, "aborted")
			rootCancel()
			return &admissionTimeoutError{ue: &upstreamError{
				StatusCode: http.StatusTooManyRequests,
				Body:       []byte(`{"error":{"message":"Upstream admission timed out: no candidate produced output within the admission budget, please retry","type":"server_error","code":"upstream_unavailable"}}`),
			}}

		case <-timer.C:
			// Candidate is taking longer than hedgeDelay: fire speculative hedge in parallel
			if coord.getWinner() == -1 && nextToLaunch < numCandidates {
				log.InfoCtx(ctx, "hedging", "speculative candidate launched in parallel",
					"provider", provider, "model", model, "candidate", nextToLaunch)
				launch(nextToLaunch)
				nextToLaunch++
				activeRunning++
				timer.Reset(hedgeDelay)
			}
		}
	}
}
