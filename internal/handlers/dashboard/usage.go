package dashboard

import (
	"context"
	json "encoding/json/v2"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"axonrouter/proxy/internal/db"
	"axonrouter/proxy/internal/fetchgate"
	"axonrouter/proxy/internal/handlerutil"
	"axonrouter/proxy/internal/log"
	"axonrouter/proxy/internal/models"
	"axonrouter/proxy/internal/providers"
	"axonrouter/proxy/internal/proxy"
)

// quotaFetchGate paces every live quota read this handler makes (issue #30).
//
// The quota tracker refreshes every visible connection in one tick, so a user
// with ten accounts behind one office IP fired ten quota reads within a few
// milliseconds. Google answered 429, and the chat path reads a 429 as real
// quota exhaustion — locking accounts whose tokens were still live, and taking
// the paid combos down with them. Upstream decolua/9router has no throttle here
// either, so this is a deliberate gap and not a parity regression.
//
// The floor is 250ms with up to 120ms of jitter on top: enough that a burst
// stops looking like a fleet sharing one egress IP, cheap enough that ten
// accounts still refresh inside a couple of seconds. Only the start of a
// request is paced, so a single account's manual refresh is never delayed.
var quotaFetchGate = fetchgate.New(250*time.Millisecond, 120*time.Millisecond)

// usageResponseTTL mirrors upstream's USAGE_RESPONSE_TTL_S (55s): the quota
// tracker polls every 60s per open tab, so one upstream read per connection
// per poll cycle is the ceiling however many tabs are open. Before this
// cache, every poll from every tab hit the provider live for every account —
// a standing burst of loadCodeAssist/fetchAvailableModels calls that made
// dashboard browsing itself look like automation to the upstream.
const usageResponseTTL = 55 * time.Second

// usageCacheMax bounds the response cache; entries are keyed by connection
// id, so the ceiling only needs to cover a large operator's connection list.
const usageCacheMax = 1024

type usageCacheEntry struct {
	body    []byte
	expires time.Time
}

var (
	usageCacheMu sync.Mutex
	usageCache   = make(map[string]usageCacheEntry)
)

func cachedUsageResponse(connID string) ([]byte, bool) {
	usageCacheMu.Lock()
	defer usageCacheMu.Unlock()
	entry, ok := usageCache[connID]
	if !ok {
		return nil, false
	}
	if time.Now().After(entry.expires) {
		delete(usageCache, connID)
		return nil, false
	}
	return entry.body, true
}

// InvalidateUsageCache evicts the cached usage response for connID, or all
// entries if connID is empty.
func InvalidateUsageCache(connID string) {
	usageCacheMu.Lock()
	defer usageCacheMu.Unlock()
	if connID == "" {
		usageCache = make(map[string]usageCacheEntry)
	} else {
		delete(usageCache, connID)
	}
}

func storeUsageResponse(connID string, body []byte) {
	usageCacheMu.Lock()
	defer usageCacheMu.Unlock()
	if len(usageCache) >= usageCacheMax {
		now := time.Now()
		for id, entry := range usageCache {
			if now.After(entry.expires) {
				delete(usageCache, id)
			}
		}
	}
	usageCache[connID] = usageCacheEntry{body: body, expires: time.Now().Add(usageResponseTTL)}
}

func writeRawUsageResponse(w http.ResponseWriter, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// writeUsageResponse writes one live usage read and stores it in the short
// response cache for the next poll inside the TTL.
func (h *DashboardHandler) writeUsageResponse(w http.ResponseWriter, connID string, payload any) {
	body, err := json.Marshal(payload)
	if err != nil {
		handlerutil.WriteJSON(w, http.StatusOK, payload)
		return
	}
	storeUsageResponse(connID, body)
	writeRawUsageResponse(w, body)
}

// providerStrategyProxyClient resolves the provider-level pool binding (the
// settings strategy the chat pipeline's ResolveProviderProxyPoolID reads)
// into a client for dashboard reads. probeHTTPClient covers per-connection
// pools and legacy proxy fields; this covers the binding an operator sets
// once per provider. Group/type/rotation targets stay chat-pipeline
// concerns — a plain pool id is the only shape honoured here, and a relay
// pool is not dialed as an HTTP proxy.
func (h *DashboardHandler) providerStrategyProxyClient(provider string) *http.Client {
	if h.Repo == nil {
		return nil
	}
	settings, err := h.Repo.GetSettings()
	if err != nil || settings == nil || settings.ProviderStrategies == nil {
		return nil
	}
	var poolID string
	for _, key := range []string{provider, providers.ResolveAlias(provider)} {
		if strat, ok := settings.ProviderStrategies[key]; ok && strat.ProxyPoolID != "" && strat.ProxyPoolID != "__none__" {
			poolID = strat.ProxyPoolID
			break
		}
	}
	if poolID == "" || strings.Contains(poolID, ":") {
		return nil
	}
	pool, err := h.Repo.GetProxyPool(poolID)
	if err != nil || pool == nil || !pool.IsActive || pool.IsEdgeRelay() {
		return nil
	}
	proxyURLStr := pool.NextURL()
	if proxyURLStr == "" {
		return nil
	}
	parsed, err := url.Parse(proxyURLStr)
	if err != nil {
		return nil
	}
	tr := proxy.NewSafeTransport()
	tr.Proxy = http.ProxyURL(parsed)
	return &http.Client{Transport: proxy.NewFallbackTransport(tr), Timeout: usageHTTPTimeout}
}

// acquireQuotaSlot blocks until this request may talk to the provider. It
// returns false when the client gave up while queued — usually a dashboard
// that navigated away mid-refresh — in which case the caller abandons the
// fetch instead of spending an upstream request on a response nobody reads.
func acquireQuotaSlot(w http.ResponseWriter, r *http.Request) bool {
	if err := quotaFetchGate.Acquire(r.Context()); err != nil {
		if r.Context().Err() == nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		}
		return false
	}
	return true
}

// HandleGetConnectionUsage handles GET /api/usage/{connectionId}
//
// Upstream parity (src/app/api/usage/[connectionId]/route.js): an OAuth
// connection inside its expiry window is refreshed before the read, and a
// provider that reports an auth failure as a message rather than a status is
// force-refreshed and read once more. Both halves are what keep a stale token
// from surfacing as "quota API rejected the current token. Chat may still
// work." while chat traffic — refreshing on its own path — keeps working
// (#78 item 4).
func (h *DashboardHandler) HandleGetConnectionUsage(w http.ResponseWriter, r *http.Request) {
	connID := getURLParam(r, "connectionId")
	if connID == "" {
		connID = getURLParam(r, "id")
	}
	if connID == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing connectionId")
		return
	}

	conn, err := h.Repo.GetProviderConnectionByID(connID)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if conn == nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "connection not found")
		return
	}

	var data map[string]any
	if conn.Data != "" {
		_ = json.Unmarshal([]byte(conn.Data), &data)
	}

	// Disabled accounts must never trigger OAuth token refresh or upstream quota
	// reads; return the stored error/reason directly. The one exception is a
	// validation flag: it is not a terminal verdict (the operator clears it by
	// verifying the account upstream), and this read is where the quota
	// tracker asks for the account's state — so a flagged account is
	// re-checked here against a real generate (recheckValidationFlag), the
	// only verdict that cannot lie about whether the account can serve. A
	// pass clears the flag and reactivates the account, and the read then
	// falls through to live quotas; a failure re-parks it with the freshest
	// verdict and keeps the stored message. Terminal disables
	// (ToS, dead auth) are never dialed.
	if conn.IsActive == 0 {
		if status, _ := data["status"].(string); strings.EqualFold(status, "validation_required") {
			h.recheckValidationFlag(r.Context(), conn, data)
			if fresh, ferr := h.Repo.GetProviderConnectionByID(connID); ferr == nil && fresh != nil {
				conn = fresh
				data = nil
				if fresh.Data != "" {
					_ = json.Unmarshal([]byte(fresh.Data), &data)
				}
			}
		}
		if conn.IsActive == 0 {
			msg := lastErrorText(data)
			if msg == "" {
				msg = "Account is disabled."
			}
			msg = enrichAppealMessage(msg)
			handlerutil.WriteJSON(w, http.StatusOK, usageResult{
				plan:    conn.Provider,
				message: msg,
			}.toResponse())
			return
		}
	}

	// Short response cache (upstream route.js): served before proxy
	// resolution and token refresh, so a hit costs no upstream call at all.
	// ?force=1 is the caller's explicit re-read, evicts the cache, and skips the lookup.
	if r.URL.Query().Get("force") == "1" {
		InvalidateUsageCache(connID)
	} else if body, ok := cachedUsageResponse(connID); ok {
		writeRawUsageResponse(w, body)
		return
	}

	// Live provider quota fetchers (ports of open-sse/services/usage/*.js).
	// Antigravity keeps its existing dedicated path below.
	if !acquireQuotaSlot(w, r) {
		return
	}

	// This connection's reads and refreshes leave through its own proxy when
	// it has one — per-connection assignment first (probeHTTPClient, the
	// same resolution the connection test uses), then the provider-level
	// pool binding. The fallback wrap mirrors upstream's strictProxy=false
	// for quota reads: a dead proxy degrades to direct instead of failing
	// the read. Relay pools are not dialed here (probeHTTPClient reports
	// them with an empty proxy URL) and keep the shared client.
	// The fetch runs detached from the dashboard request's cancellation: a
	// quota read is a server-side, per-connection probe whose result is
	// cached for the next read, but the tracker supersedes its own passes
	// with an AbortController — one page refresh or page change aborted the
	// browser request and killed in-flight upstream probes mid-call, which
	// surfaced as raw "context canceled" errors on quota cards. Values on
	// the request context (the per-connection proxy client added below)
	// still carry over; usageDo bounds every upstream call with its own
	// timeout, so a detached probe cannot outlive its budget.
	fetchCtx := context.WithoutCancel(r.Context())
	if client, proxyURL := h.probeHTTPClient(parseConnectionProbeData(data), data); client != nil && proxyURL != "" {
		wrapped := *client
		wrapped.Transport = proxy.NewFallbackTransport(client.Transport)
		fetchCtx = withUsageHTTPClient(fetchCtx, &wrapped)
	} else if client := h.providerStrategyProxyClient(conn.Provider); client != nil {
		fetchCtx = withUsageHTTPClient(fetchCtx, client)
	}

	creds := usageCredentials{raw: data, provider: conn.Provider}
	// A pre-read refresh only makes sense when the token is inside its expiry
	// window. When it is not, the single retry below is the one attempt: a
	// second call would repeat a request whose outcome is already known.
	preRead := usageRefreshOutcome{}
	if creds.needsRefresh() {
		preRead = h.runUsageRefresh(fetchCtx, conn, creds)
		if preRead.err != nil {
			log.Warn("usage", "credential refresh failed", "provider", conn.Provider, "conn", connID, "error", preRead.err)
		}
	}

	res, ok := fetchProviderUsage(fetchCtx, conn.Provider, data)
	// Upstream force-refreshes and retries exactly once here
	// (src/app/api/usage/[connectionId]/route.js): a stored access token can age
	// out while the refresh token is still good. That retry is only worth a call
	// when this request has not already had one and it failed — repeating a
	// rejected exchange just spent the call twice and logged the same failure
	// twice, which is what the double warning per account came from.
	if ok && !preRead.attempted && isAuthExpiredUsageMessage(res) {
		retry := h.runUsageRefresh(fetchCtx, conn, creds)
		if retry.err != nil {
			log.Warn("usage", "forced credential refresh failed", "provider", conn.Provider, "conn", connID, "error", retry.err)
		} else if retry.refreshed {
			if retried, retryOK := fetchProviderUsage(fetchCtx, conn.Provider, data); retryOK {
				if (conn.Provider == "minimax-code" || conn.Provider == "minimax-code-global") && h.Repo != nil {
					rememberMiniMaxBalance(h.Repo, conn, retried)
					applyMiniMaxClaimedCreditsFallback(h.Repo, conn.ID, retried.quotas)
				}
				persistQuotaSnapshots(fetchCtx, h.Repo, conn, retried)
				h.maybeAutoReleaseQuotaLocks(fetchCtx, connID, retried.quotas)
				h.writeUsageResponse(w, connID, retried.toResponse())
				return
			}
		}
	}
	if ok {
		if (conn.Provider == "minimax-code" || conn.Provider == "minimax-code-global") && h.Repo != nil {
			rememberMiniMaxBalance(h.Repo, conn, res)
			applyMiniMaxClaimedCreditsFallback(h.Repo, conn.ID, res.quotas)
		}
		persistQuotaSnapshots(fetchCtx, h.Repo, conn, res)
		h.maybeAutoReleaseQuotaLocks(fetchCtx, connID, res.quotas)
		h.writeUsageResponse(w, connID, res.toResponse())
		return
	}

	// Antigravity quota resolution (dashboard presentation with tier check +
	// weekly overlay — parity with open-sse/services/usage/google.js).
	if conn.Provider == "antigravity" && data != nil {
		accessToken, _ := data["accessToken"].(string)
		projectID, _ := data["projectId"].(string)
		if accessToken != "" {
			// The slot above is already held; taking a second one made every
			// Antigravity account queue for two consecutive 250ms gaps even
			// though it issues one burst of upstream reads.

			// The gate is paced on the request context, not this deadline, so a
			// long queue cannot expire a fetch that has not started yet; the
			// 30s budget covers the upstream call itself.
			ctx, cancel := context.WithTimeout(fetchCtx, 30*time.Second)
			defer cancel()

			res := fetchAntigravityDashboardUsage(ctx, accessToken, projectID, h.resolveAntigravityIdentity(conn))
			if res.message != "" {
				lowerMsg := strings.ToLower(res.message)
				if strings.Contains(lowerMsg, "disabled in this account") ||
					strings.Contains(lowerMsg, "terms of service") ||
					strings.Contains(lowerMsg, "tos_violation") ||
					strings.Contains(lowerMsg, "account disabled") {
					res.message = enrichAppealMessage(res.message)
					_ = h.Repo.DisableConnectionWithReason(conn.ID, http.StatusForbidden, res.message)
				} else if strings.Contains(lowerMsg, "validation_required") ||
					strings.Contains(lowerMsg, "verify your account") {
					// Flag only (fragment 1061): the verification URL
					// the error carried is never stored — it is minted
					// per refusal and only resolves inside a live
					// sign-in session, so the operator's Verify action
					// re-mints it with a fresh test at click time.
					_ = h.Repo.SetConnectionVerificationRequired(conn.ID, res.message)
				}
			}
			if res.message == "" {
				h.maybeAutoReleaseQuotaLocks(fetchCtx, connID, res.quotas)
			}
			persistQuotaSnapshots(fetchCtx, h.Repo, conn, res)
			h.writeUsageResponse(w, connID, res.toResponse())
			return
		}
	}

	// Fallback for connections with rate limit or locks in data
	respQuotas := make(map[string]any)
	if data != nil {
		if rateLimitedUntil, ok := data["rateLimitedUntil"].(string); ok && rateLimitedUntil != "" {
			respQuotas["default"] = map[string]any{
				"remainingPercentage": 0,
				"resetAt":             rateLimitedUntil,
				"displayName":         conn.Provider,
			}
		}
		for k, v := range data {
			if len(k) > 10 && k[:10] == "modelLock_" {
				model := k[10:]
				if lockStr, ok := v.(string); ok && lockStr != "" {
					respQuotas[model] = map[string]any{
						"remainingPercentage": 0,
						"resetAt":             lockStr,
						"displayName":         model,
					}
				}
			}
		}
	}

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"plan":   conn.Provider,
		"quotas": respQuotas,
	})
}

// HandleGetUsageProviders handles GET /api/usage/providers
func (h *DashboardHandler) HandleGetUsageProviders(w http.ResponseWriter, r *http.Request) {
	provList, err := h.Repo.GetActiveProviders(r.Context())
	if err != nil {
		writePlainError(w, http.StatusInternalServerError, "Failed to fetch providers")
		return
	}

	seen := make(map[string]bool)
	type ProviderItem struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	var list []ProviderItem
	for _, prov := range provList {
		if prov != "" && !seen[prov] {
			canonical := providers.ResolveAlias(prov)
			if cfg, ok := providers.KnownProviders[canonical]; ok && cfg.Hidden {
				continue
			}
			seen[prov] = true
			list = append(list, ProviderItem{
				ID:   prov,
				Name: prov,
			})
		}
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"providers": list,
	})
}

// applyMiniMaxClaimedCreditsFallback checks if an account's live balance is 0 or missing,
// and if so, populates Credits from the recorded points in the minimax claim state table.
func applyMiniMaxClaimedCreditsFallback(repo *db.Repo, connID string, quotas map[string]any) {
	if repo == nil || quotas == nil {
		return
	}
	cq, hasCredits := quotas["Credits"].(map[string]any)
	needsFallback := false
	if hasCredits {
		total := usageNum(cq["total"], 0)
		if total <= 0 {
			needsFallback = true
		}
	} else if len(quotas) == 0 || (len(quotas) == 1 && quotas["Plan"] != nil) {
		needsFallback = true
	}

	if needsFallback {
		if pts := repo.GetMinimaxClaimPoints(connID); pts > 0 {
			quotas["Credits"] = creditsQuota(strconv.Itoa(pts))
			delete(quotas, "Plan")
		}
	}
}

// rememberMiniMaxBalance writes the credits row the quota read just produced
// into the snapshot table the video lane ranks by, and into the claim-state
// ledger the quota page's richest-first order reads. Best-effort: a failed
// write leaves the previous value in place and never fails the dashboard
// read that already has its answer.
//
// The two stores are written from the same read on purpose. The sweep
// refreshes every active MiniMax account's balance, but it only reached the
// snapshot table — so the quota page's order, which read the ledger, ranked
// almost every account as unknown even though the sweep knew the balance.
// Writing both here makes the sweep's knowledge reach the quota page.
//
// The ledger write goes through RecordMiniMaxCreditBalance, which touches
// only the balance columns: the check-in ledger's claim date, streak day and
// points stay exactly as they were.
func rememberMiniMaxBalance(repo *db.Repo, conn *models.ProviderConnection, res usageResult) {
	if repo == nil || conn == nil {
		return
	}
	if conn.Provider != "minimax-code" && conn.Provider != "minimax-code-global" {
		return
	}
	credits, ok := res.quotas["Credits"].(map[string]any)
	if !ok {
		return
	}
	balance := int64(usageNum(credits["total"], 0))
	if err := repo.UpdateMiniMaxBalance(conn.ID, conn.Provider, balance, res.plan); err != nil {
		log.Warn("usage", "minimax balance snapshot not stored", "conn", conn.ID, "error", err)
	}
	// The ledger holds the amount the quota page displays, not the raw
	// read. An account whose live balance reads zero but which earned
	// check-in points displays those points, so the ledger must hold the
	// points too: writing the raw zero would store a zero where the page
	// shows the claimed points, and the ranking would call a solvent
	// account broke.
	//
	// This is the same contract recordMiniMaxCreditBalance applies on
	// the dashboard read path, so the two writers cannot disagree about
	// what an account's balance is.
	shown := balance
	if shown <= 0 {
		if pts := repo.GetMinimaxClaimPoints(conn.ID); pts > 0 {
			shown = int64(pts)
		}
	}
	if err := repo.RecordMiniMaxCreditBalance(conn.ID, float64(shown)); err != nil {
		log.Warn("usage", "minimax credit balance not stored", "conn", conn.ID, "error", err)
	}
}

// persistQuotaSnapshots stores the quota rows the read just produced, for
// every provider.
//
// Until now only the MiniMax credits balance was stored, so the quota page
// could order the MiniMax accounts globally but had no way to rank any other
// provider. The snapshot table holds one row per quota window, and the
// remaining sort reads the binding window (the smallest remaining
// percentage across an account's rows) out of it.
//
// Best-effort: a failed write leaves the previous rows in place and never
// fails the dashboard read that already has its answer. A failed or empty
// read writes nothing — there is no quota state to store.
func persistQuotaSnapshots(ctx context.Context, repo *db.Repo, conn *models.ProviderConnection, res usageResult) {
	if repo == nil || conn == nil || len(res.quotas) == 0 {
		return
	}
	rows := make([]db.QuotaSnapshotRow, 0, len(res.quotas))
	for name, raw := range res.quotas {
		quota, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		// The "Plan" row is a plan label, not a window: it carries no
		// amounts and would rank as an unknown window on its own.
		if name == "Plan" {
			continue
		}
		row := db.QuotaSnapshotRow{
			QuotaName: name,
			Used:      usageNum(quota["used"], 0),
			Total:     usageNum(quota["total"], 0),
			ResetAt:   usageResetTime(quota["resetAt"]),
		}
		// The remaining amount is the row's own amount when the provider
		// reports one, and otherwise the reported percentage of the
		// total — a provider that reports "90% left" of a 5000-unit
		// balance means 4500 units left.
		remaining, remainingKnown := usageNumOK(quota["remaining"])
		if !remainingKnown {
			if pct, ok := usageNumOK(quota["remainingPercentage"]); ok && row.Total > 0 {
				remaining = pct / 100 * row.Total
				remainingKnown = true
			}
		}
		if remainingKnown {
			row.Remaining = &remaining
			// The percentage of the window that is left is computed only
			// when the total is known and the amount is known. A zero
			// total has no percentage to compute, and a zero percentage
			// would read as "nothing left" — a different statement from
			// "not known".
			if row.Total > 0 {
				pct := remaining / row.Total * 100
				pct = math.Max(0, math.Min(100, pct))
				row.RemainingPct = &pct
			}
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return
	}
	if err := repo.UpsertQuotaSnapshots(ctx, conn.ID, conn.Provider, res.plan, rows); err != nil {
		log.Warn("usage", "quota snapshot not stored", "provider", conn.Provider, "conn", conn.ID, "error", err)
	}
}
