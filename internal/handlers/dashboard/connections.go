package dashboard

import (
	"axonrouter/proxy/internal/db"
	"axonrouter/proxy/internal/handlerutil"
	"axonrouter/proxy/internal/models"
	"axonrouter/proxy/internal/providers"
	"axonrouter/proxy/internal/proxy/executor"
	"axonrouter/proxy/internal/updater"
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/samber/lo"
)

// HandleGetConnections handles GET /api/connections.
// Returns a JSON list of all connections with secrets stripped: connection
// `data` blobs carry apiKey/accessToken/refreshToken/authToken, and this
// endpoint is reachable with a low-privilege client API key — full rows must
// never leave the server (same sanitizer as the paged providers endpoint).
func (h *DashboardHandler) HandleGetConnections(w http.ResponseWriter, r *http.Request) {
	providerFilter := r.URL.Query().Get("provider")
	// An unfiltered call returns every connection (sanitized below). A
	// previous guard returned an empty list when no provider filter was
	// given, to avoid dumping a very large table — but it broke the
	// endpoint's contract silently: the dashboard's own unfiltered
	// callers (App boot, the add-from-link modal) and the upstream API
	// shape both expect the full list, and they received [] with a 200.
	// The aggregate views that motivated the guard read
	// /api/providers/stats instead; this endpoint stays the list of
	// record.
	// The stale-while-revalidate read: a writer invalidating the snapshot
	// (a syncer inserting a connection every few seconds) no longer makes
	// every list call pay a full re-read and re-hydrate of the provider's
	// whole table. The strict fresh-or-reload contract stays on
	// GetProviderConnections for selection and locking.
	//
	// An explicit SEARCH does not ride the snapshot at all: it goes straight
	// to PostgreSQL, so a connection the syncer inserted a second ago is
	// found immediately — a stale snapshot generation hid brand-new accounts
	// from the very search that was looking for them. The SQL path also
	// paginates and counts in the statement, so the total is the search's
	// own and X-Total-Count keeps its meaning for the pager.
	// A STATUS filter rides the same SQL path as a search: it is a
	// whole-table predicate (an account the operator wants to re-enable
	// may sit on page 40), so the snapshot's page slice cannot answer it
	// and the pager's total has to be the filtered count, not the
	// provider's roster size.
	if search := strings.TrimSpace(r.URL.Query().Get("search")); search != "" || connectionStatusFilterParam(r) != "" {
		pageQ := parsePositiveIntQuery(r.URL.Query().Get("page"), 1)
		pageSizeQ := parsePositiveIntQuery(r.URL.Query().Get("pageSize"), 25)
		rows, total, err := h.Repo.GetProviderConnectionsPage(db.ProviderConnectionsPageFilter{
			Provider: providerFilter,
			Search:   search,
			Status:   connectionStatusFilterParam(r),
			Limit:    pageSizeQ,
			Offset:   (pageQ - 1) * pageSizeQ,
		})
		if err != nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeSanitizedConnections(w, rows, total)
		return
	}

	conns, err := h.Repo.GetProviderConnectionsStaleWhileRevalidate(providerFilter, false)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	h.autoDisableFatalConnections(conns)

	total := len(conns)
	page := parsePositiveIntQuery(r.URL.Query().Get("page"), 0)
	pageSize := parsePositiveIntQuery(r.URL.Query().Get("pageSize"), 0)

	var paged []*models.ProviderConnection
	if page > 0 && pageSize > 0 {
		offset := (page - 1) * pageSize
		if offset < total {
			end := offset + pageSize
			if end > total {
				end = total
			}
			paged = conns[offset:end]
		}
	} else {
		paged = conns
	}

	writeSanitizedConnections(w, paged, total)
}

// connectionStatusFilterParam normalizes the `status` query parameter of the
// connections list to the vocabulary ProviderConnectionsPageFilter
// understands, returning "" for "no status filter". The dashboard's quota
// tracker already speaks active/inactive, so the roster accepts those names
// and the ready/disabled spelling a caller may reach for.
func connectionStatusFilterParam(r *http.Request) string {
	switch strings.ToLower(strings.TrimSpace(r.URL.Query().Get("status"))) {
	case "active", "enabled", "ready":
		return "active"
	case "inactive", "disabled":
		return "inactive"
	}
	return ""
}

// writeSanitizedConnections emits one connection page with the total the
// pager needs. Both the SQL path (filtered) and the snapshot path (whole
// roster or a slice of it) go through here so the header set and the secret
// stripping cannot drift apart.
func writeSanitizedConnections(w http.ResponseWriter, rows []*models.ProviderConnection, total int) {
	w.Header().Set("X-Total-Count", strconv.Itoa(total))
	w.Header().Set("Access-Control-Expose-Headers", "X-Total-Count")
	sanitized := make([]map[string]any, 0, len(rows))
	for _, c := range rows {
		if c == nil {
			continue
		}
		sanitized = append(sanitized, sanitizeProviderConnection(c))
	}
	handlerutil.WriteJSON(w, http.StatusOK, sanitized)
}

// HandleGetProvidersClient handles GET /api/providers and GET /api/providers/client.
// Mirrors upstream 9router providers/client route: usage-eligible connections
// only, with provider/accountStatus filters, priority|provider sort, and
// page/pageSize pagination plus providerOptions and totals.
func (h *DashboardHandler) HandleGetProvidersClient(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	providerFilter := q.Get("provider")
	if providerFilter == "" {
		providerFilter = "all"
	}
	accountStatus := q.Get("accountStatus")
	if accountStatus == "" {
		accountStatus = "all"
	}
	// Upstream runs the codebuddy-intl identity backfill from this pair
	// of list routes (fragment 977); it is run-once per process and a
	// no-op once the family's rows carry their identity.
	h.backfillCodebuddyIntlIdentity()

	page := parsePositiveIntQuery(q.Get("page"), 1)
	pageSize := parsePositiveIntQuery(q.Get("pageSize"), defaultProvidersPageSize)
	if pageSize > maxProvidersPageSize {
		pageSize = maxProvidersPageSize
	}

	// The fatal-disable sweep used to ride on this endpoint's full-table
	// load. The candidate query returns only the rows its signatures can
	// match, and the sweep re-checks each with the exact Go predicate —
	// same reach, no full-table pass. Best-effort: a failed candidate
	// query must not take the list down with it. It still runs before
	// the page query, so a connection it disables is counted inactive
	// in this same response, as before.
	if candidates, err := h.Repo.GetFatalDisableCandidates(r.Context()); err == nil {
		h.autoDisableFatalConnections(candidates)
	}

	// Every filter — eligibility, provider, account status, search —
	// runs in SQL together with the counts, so a search covers the
	// whole table (not just a loaded slice) and only the requested
	// page is read back. The SQL ordering replicates
	// sortProviderConnections.
	// The sort query parameter used to be inert: the list order was always
	// the provider/priority order. It now carries the modes that change
	// the order:
	//
	//   - credit-desc ranks the MiniMax Code accounts by their stored
	//     credits balance so the solvent accounts lead the page instead of
	//     sitting on page 40. The mode is honoured only for the two MiniMax
	//     Code providers; for every other provider the order is exactly
	//     what it was.
	//   - remaining-desc and remaining-asc rank every provider by the
	//     binding quota window stored for each account, before the page
	//     is cut, so the order is global rather than per page.
	sortMode := strings.TrimSpace(q.Get("sort"))
	switch sortMode {
	case db.SortCreditDesc, db.SortRemainingDesc, db.SortRemainingAsc:
	default:
		sortMode = ""
	}
	provider := providerFilter
	if provider == "all" {
		provider = ""
	}
	if sortMode == db.SortCreditDesc && !db.CreditSortProvider(provider) {
		sortMode = ""
	}
	result, err := h.Repo.GetClientUsagePage(r.Context(), db.ClientUsagePageFilter{
		Provider:      provider,
		AccountStatus: accountStatus,
		Search:        q.Get("search"),
		Supported:     usageSupportedProviders,
		APIKey:        usageApikeyProviders,
		Sort:          sortMode,
		Page:          page,
		PageSize:      pageSize,
	})
	if err != nil {
		writePlainError(w, http.StatusInternalServerError, "Failed to fetch providers")
		return
	}
	providerOptions := result.ProviderOptions
	if provider != "" {
		providerOptions = h.getUsageProviderOptions(r.Context())
	}
	sanitized := make([]map[string]any, 0, len(result.Connections))
	for _, c := range result.Connections {
		sanitized = append(sanitized, sanitizeProviderConnection(c))
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"connections":     sanitized,
		"providerOptions": providerOptions,
		"pagination": map[string]any{
			"page": result.Page, "pageSize": pageSize, "total": result.Total, "totalPages": result.TotalPages,
		},
		"totals": map[string]any{
			"eligibleConnections": result.EligibleTotal, "providerFilteredConnections": result.ProviderFilteredTotal,
		},
	})
}

const (
	defaultProvidersPageSize = 20
	maxProvidersPageSize     = 500
)

// usageSupportedProviders mirrors upstream USAGE_SUPPORTED_PROVIDERS
// (registry features.usage).
var usageSupportedProviders = []string{
	"antigravity", "claude", "codebuddy-cn", "codebuddy-intl", "codex",
	"commandcode", "deepseek", "gemini-cli", "gemini-web", "github", "glm", "glm-cn",
	"grok-cli", "groq", "kimi", "kiro", "minimax", "minimax-cn", "minimax-code",
	"minimax-code-global", "ollama",
	"opencode-go", "opencode-zen", "qoder", "qoder-cn", "trae",
	"vercel-ai-gateway", "xiaomi-mimo", "zed",
	"zcode",
}

// usageApikeyProviders mirrors upstream USAGE_APIKEY_PROVIDERS
// (registry features.usageApikey).
var usageApikeyProviders = []string{
	"codebuddy-cn", "codebuddy-intl", "commandcode", "deepseek", "gemini-web", "glm",
	"glm-cn", "groq", "kimi", "kiro", "minimax", "minimax-cn", "ollama",
	"opencode-go", "opencode-zen", "qoder", "qoder-cn", "vercel-ai-gateway",
	"xiaomi-mimo",
}

func strSliceContains(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

func isUsageEligibleConnection(c *models.ProviderConnection) bool {
	if !strSliceContains(usageSupportedProviders, c.Provider) {
		return false
	}
	// Normalized, not literal: the OAuth grant was stored as "oauth",
	// "access_token" or "refresh_token" depending on the build that wrote
	// the row, and all three are the oauth kind.
	return providers.NormalizeAuthType(c.AuthType) == providers.AuthTypeOAuth ||
		strSliceContains(usageApikeyProviders, c.Provider)
}

var (
	usageProviderOptionsMu      sync.Mutex
	usageProviderOptionsCache   []string
	usageProviderOptionsExpires time.Time
)

func (h *DashboardHandler) getUsageProviderOptions(ctx context.Context) []string {
	usageProviderOptionsMu.Lock()
	if len(usageProviderOptionsCache) > 0 && time.Now().Before(usageProviderOptionsExpires) {
		cached := make([]string, len(usageProviderOptionsCache))
		copy(cached, usageProviderOptionsCache)
		usageProviderOptionsMu.Unlock()
		return cached
	}
	usageProviderOptionsMu.Unlock()

	rows, err := h.Repo.QueryContext(ctx, "SELECT DISTINCT provider FROM providerConnections ORDER BY provider")
	if err != nil {
		return usageSupportedProviders
	}
	defer func() { _ = rows.Close() }()

	var list []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err == nil && strSliceContains(usageSupportedProviders, p) {
			list = append(list, p)
		}
	}
	if len(list) == 0 {
		list = usageSupportedProviders
	}

	usageProviderOptionsMu.Lock()
	usageProviderOptionsCache = list
	usageProviderOptionsExpires = time.Now().Add(60 * time.Second)
	usageProviderOptionsMu.Unlock()

	out := make([]string, len(list))
	copy(out, list)
	return out
}

func sortProviderConnections(conns []*models.ProviderConnection, sortMode string) {
	order := map[string]int{}
	for i, p := range usageSupportedProviders {
		order[p] = i
	}
	priorityOf := func(c *models.ProviderConnection) int {
		if c.Priority != nil {
			return *c.Priority
		}
		return 0
	}
	sort.SliceStable(conns, func(i, j int) bool {
		a, b := conns[i], conns[j]

		// 1. Always group by Provider first so accounts of the same provider stay contiguous
		if a.Provider != b.Provider {
			oa, oka := order[a.Provider]
			if !oka {
				oa = len(order)
			}
			ob, okb := order[b.Provider]
			if !okb {
				ob = len(order)
			}
			if oa != ob {
				return oa < ob
			}
			return a.Provider < b.Provider
		}

		// 2. Within the same provider, sort by priority
		if pa, pb := priorityOf(a), priorityOf(b); pa != pb {
			return pa < pb
		}

		// 3. Tie-breaker by name ascending
		nameA := ""
		if a.Name != nil {
			nameA = *a.Name
		}
		nameB := ""
		if b.Name != nil {
			nameB = *b.Name
		}
		return nameA < nameB
	})
}

func parsePositiveIntQuery(v string, fallback int) int {
	if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
		return n
	}
	return fallback
}

var longTokenPattern = regexp.MustCompile(`[A-Za-z0-9_-]{32,}`)

// maskConnectionName mirrors upstream maskName: long token-like names are truncated.
func maskConnectionName(name string) string {
	if handlerutil.RuneCount(name) > 16 && longTokenPattern.MatchString(name) {
		return handlerutil.RunePrefix(name, 8) + "***"
	}
	return name
}

// maskConnectionSecret renders a stored credential as a non-reversible hint for
// the edit-connection form (issue #154): enough to confirm *which* key is on
// file, never enough to replay it. Same shape as maskClientKey, which the
// dashboard already uses for client API keys.
//
// The mask keeps the credential's exact length. Collapsing the middle to a
// single ellipsis told the reader two things it had no business knowing: that
// the secret was longer than twelve characters, and roughly how much longer. A
// mask whose length tracks the thing it hides is not a mask — it is a length
// oracle.
func maskConnectionSecret(secret string) string {
	n := handlerutil.RuneCount(secret)
	if n <= 12 {
		return "***"
	}
	const prefix = 6
	const suffix = 4
	dots := n - prefix - suffix
	// Cap the dot repetition to avoid exploding JSON payloads on large credentials
	// (e.g. 1.2KB OAuth JWTs across 12k+ accounts blowing up to 16MB of UTF-8 bullets).
	if dots > 24 {
		dots = 24
	}
	return handlerutil.RunePrefix(secret, prefix) +
		strings.Repeat("•", dots) +
		handlerutil.RuneSuffix(secret, suffix)
}

// connectionSecretHint returns the credential a connection actually
// authenticates with, in the precedence the runtime uses: the OAuth access
// token first (falling back to the mirrored apiKey), then the plain apiKey.
func connectionSecretHint(data map[string]any) string {
	for _, field := range []string{"accessToken", "apiKey"} {
		if v, ok := data[field].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

// sanitizeProviderConnection mirrors upstream sanitize(): only safe fields,
// secrets in data JSON never leave the server.
func sanitizeProviderConnection(c *models.ProviderConnection) map[string]any {
	safe := map[string]any{
		"id": c.ID, "provider": c.Provider, "authType": c.AuthType,
		"isActive": c.IsActive, "createdAt": c.CreatedAt, "updatedAt": c.UpdatedAt,
	}
	if c.Name != nil {
		safe["name"] = maskConnectionName(*c.Name)
	}
	if c.Email != nil {
		safe["email"] = *c.Email
	}
	if c.Priority != nil {
		safe["priority"] = *c.Priority
	}
	if strings.TrimSpace(c.Data) == "" {
		decorateEffectiveStatus(safe, c, "")
		return safe
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(c.Data), &data); err != nil || data == nil {
		decorateEffectiveStatus(safe, c, "")
		return safe
	}

	// Issue #154: the edit-connection form needs to show which credential is on
	// file so a blank field can mean "keep the current one". accessToken wins
	// where present, because that is the credential an OAuth connection
	// actually sends and usage_credentials.go falls back only the other way.
	// Only the mask leaves the server — the raw secret stays dropped.
	if secret := connectionSecretHint(data); secret != "" {
		safe["apiKeyMasked"] = maskConnectionSecret(secret)
	}
	for _, f := range []string{
		"displayName", "defaultModel", "testStatus", "lastError", "lastErrorAt",
		"errorCode", "expiresAt", "lastUsedAt", "consecutiveUseCount",
		"globalPriority", "plan", "message",
		"disabledReason", "disabledAt", "status",
		"oauthLockedUntil", "oauthFailureCount",
		// Operational (non-secret) state the dashboard renders: cooldown
		// badges (⏱), quota/rate-limit panels, model assignment. Secret
		// keys (apiKey/accessToken/refreshToken/authToken/...) stay dropped.
		"backoffLevel", "rateLimitedUntil", "rateLimit", "rateLimitsByModel",
		"freebuffModel", "assignedModel", "freebucks", "proxyPoolId",
	} {
		if v, ok := data[f]; ok && v != nil {
			if f == "lastError" {
				if m, isMap := v.(map[string]any); isMap {
					if msg, ok := m["message"].(string); ok && msg != "" {
						safe[f] = msg
					} else if errText, ok := m["error"].(string); ok && errText != "" {
						safe[f] = errText
					} else if b, err := json.Marshal(m); err == nil {
						safe[f] = string(b)
					} else {
						safe[f] = fmt.Sprintf("%v", v)
					}
					if mdl, ok := m["model"].(string); ok && mdl != "" {
						safe["lastErrorModel"] = mdl
					}
					if src, ok := m["source"].(string); ok && src != "" {
						safe["lastErrorSource"] = src
					}
				} else if s, isStr := v.(string); isStr {
					safe[f] = s
				} else {
					safe[f] = fmt.Sprintf("%v", v)
				}
			} else {
				safe[f] = v
			}
		}
	}
	for k, v := range data {
		if strings.HasPrefix(k, "modelLock_") && v != nil {
			safe[k] = v
		}
	}
	if psd, ok := data["providerSpecificData"].(map[string]any); ok {
		out := map[string]any{}
		for _, f := range []string{
			"baseUrl", "azureEndpoint", "deployment", "apiVersion", "accountId",
			"region", "projectId", "resourceUrl", "proxyPoolId",
			"connectionProxyEnabled", "connectionProxyUrl", "connectionNoProxy",
			"githubLogin", "githubName", "githubEmail", "githubUserId",
			"username", "firstName", "lastName", "authMethod", "authKind",
			"profileArn", "accessKeyId", "profile",
		} {
			if v, ok := psd[f]; ok && v != nil {
				out[f] = v
			}
		}
		// A lebrel session account row carries the account's non-secret
		// facts under its own key: how much of today's allowance is spent,
		// when the session was issued, whether the account is dead, and
		// when the allowance comes back.
		//
		// The summary is rendered from the account, so the credential fields
		// (the session cookie, the password, the inference key) are never
		// read into it. The allow-list below names the summary's own fields
		// one by one rather than copying the account map, so a future field
		// on the account cannot leak by being added to the map.
		if summary, ok := lebrelRowSummary(psd); ok {
			for field, value := range summary {
				out[field] = value
			}
		}
		if len(out) > 0 {
			safe["providerSpecificData"] = out
		}
	}
	// Effective status: the toggle being on is not evidence the account
	// works. Derived from testStatus + live cooldown + stored lastError with
	// the same vocabulary the request path uses, so the dashboard stops
	// counting a credit-exhausted account as connected.
	lastError, _ := safe["lastError"].(string)
	if lastError != "" {
		lastError = enrichAppealMessage(lastError)
		safe["lastError"] = lastError
	}
	if isFatalAccountDisableError(lastError) {
		c.IsActive = 0
		safe["isActive"] = 0
		safe["testStatus"] = "disabled"
		safe["status"] = "disabled"
	} else if c.IsActive == 0 {
		safe["testStatus"] = "disabled"
	}
	decorateEffectiveStatus(safe, c, lastError)
	return safe
}

// decorateEffectiveStatus stores the connection's computed status fields on
// its sanitized payload: effectiveStatus, isEffectivelyActive, statusVariant.
//
// testStatus must be read as a string. The sanitized map only carries the key
// when the stored blob recorded a verdict (or the fatal-disable path above
// forced one), so formatting a missing key with %v produced the literal
// status "<nil>" for never-probed connections — an active API key then
// reported effectiveStatus "<nil>" and isEffectivelyActive false, because
// "<nil>" is not one of the healthy statuses. A missing verdict is the
// never-probed case and must reach the status engine as "".
func decorateEffectiveStatus(safe map[string]any, c *models.ProviderConnection, lastError string) {
	testStatus, _ := safe["testStatus"].(string)
	effective := providers.EffectiveStatusWithError(c.IsActive, testStatus, providers.HasActiveCooldown(c.Data), lastError)
	// A lebrel session account carries its own verdict: an account that
	// spent its daily allowance is out of turns until the 00:00 UTC reset,
	// and an account the upstream refused is dead until a sync brings a
	// fresher session. Neither is written to the row's testStatus, so the
	// status engine cannot see them — without this the dashboard reported a
	// spent account as "active" and counted it as connected.
	//
	// The verdict comes from the ACCOUNT, and it is expressed in the
	// canonical vocabulary (quota_exhausted / unavailable), so the badge and
	// the health strip read it like every other connection's verdict.
	if effective == providers.StatusActive {
		if verdict, ok := lebrelAccountStatus(c); ok {
			effective = verdict
		}
	}
	safe["effectiveStatus"] = effective
	safe["isEffectivelyActive"] = providers.IsEffectivelyActiveWithError(c.IsActive, testStatus, providers.HasActiveCooldown(c.Data), lastError)
	// The lebrel account verdict is a verdict about the ACCOUNT, so it also
	// decides whether the row counts as usable. Without this the row would
	// report effectiveStatus "quota_exhausted" and isEffectivelyActive true
	// at the same time — the two fields would contradict each other, and the
	// "N of M active" counter would count a spent account as active.
	if effective == providers.StatusActive || effective == providers.StatusQuotaExhausted || effective == providers.StatusUnavailable {
		if verdict, ok := lebrelAccountStatus(c); ok && verdict != providers.StatusActive {
			safe["isEffectivelyActive"] = false
		}
	}
	safe["statusVariant"] = providers.StatusVariant(c.IsActive, effective)
}

// lebrelAccountStatus resolves the effective status of a lebrel session
// account row.
//
// It reports false for every row that is not a native lebrel account row, so
// no other provider's verdict is touched.
//
// The verdict is in the canonical vocabulary:
//
//   - an account that spent its daily chat allowance: quota_exhausted. The
//     allowance resets at 00:00 UTC, so a lapsed timer does not refill it —
//     the same reasoning the status engine applies to a spent credit.
//   - a DEAD account: unavailable. The session was refused and could not be
//     renewed, so the account cannot serve until a human or a sync brings
//     a working session.
func lebrelAccountStatus(c *models.ProviderConnection) (string, bool) {
	account, ok := lebrelRowAccount(c)
	if !ok {
		return "", false
	}
	if account.IsDead() {
		return providers.StatusUnavailable, true
	}
	if account.Exhausted(time.Now()) {
		return providers.StatusQuotaExhausted, true
	}
	return providers.StatusActive, true
}

func isFatalAccountDisableError(msg string) bool {
	if msg == "" {
		return false
	}
	lower := strings.ToLower(msg)
	for _, sig := range db.FatalDisableErrorSignatures {
		if strings.Contains(lower, sig) {
			return true
		}
	}
	return false
}

// fnv64 fingerprints a connection's data blob for the fatal-sweep cache.
func fnv64(s string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(s))
	return h.Sum64()
}

func (h *DashboardHandler) autoDisableFatalConnections(conns []*models.ProviderConnection) {
	if h == nil || h.Repo == nil {
		return
	}
	for _, c := range conns {
		if c == nil || c.IsActive == 0 || strings.TrimSpace(c.Data) == "" {
			continue
		}
		// The sweep's verdict only changes when the blob changes, and during a
		// syncer storm this list is served every few seconds over tens of
		// thousands of rows. Fingerprint the blob first: an already-judged
		// row costs one hash instead of a JSON unmarshal.
		fp := fnv64(c.Data)
		h.fatalScanMu.Lock()
		seen, scanned := h.fatalScanSeen[c.ID]
		if scanned && seen == fp {
			h.fatalScanMu.Unlock()
			continue
		}
		h.fatalScanMu.Unlock()

		var data map[string]any
		if err := json.Unmarshal([]byte(c.Data), &data); err != nil || data == nil {
			continue
		}
		errMsg := lastErrorText(data)
		if !isFatalAccountDisableError(errMsg) {
			h.fatalScanMu.Lock()
			if h.fatalScanSeen == nil {
				h.fatalScanSeen = make(map[string]uint64)
			}
			h.fatalScanSeen[c.ID] = fp
			if len(h.fatalScanSeen) > 128000 {
				// Bounded: drop the oldest half rather than grow without
				// limit on a small box. Exact lru order is not worth the
				// bookkeeping — a pruned id is rescanned once.
				for id := range h.fatalScanSeen {
					delete(h.fatalScanSeen, id)
					if len(h.fatalScanSeen) <= 64000 {
						break
					}
				}
			}
			h.fatalScanMu.Unlock()
			continue
		}
		c.IsActive = 0
		lower := strings.ToLower(errMsg)
		switch {
		case providers.IsTokenHarborEmailVerificationRequired(lower):
			// Terminal, not re-checkable: only a human clicking the
			// vendor's confirmation link clears it, so the account is
			// disabled outright rather than flagged for verification.
			_ = h.Repo.DisableConnectionWithReason(c.ID, http.StatusForbidden, enrichAppealMessage(errMsg))
		case strings.Contains(lower, "validation_required") || strings.Contains(lower, "verify your account"):
			_ = h.Repo.SetConnectionVerificationRequired(c.ID, errMsg)
		default:
			_ = h.Repo.DisableConnectionWithReason(c.ID, http.StatusForbidden, enrichAppealMessage(errMsg))
		}
	}
}

// createConnectionRequest is the POST /api/connections body. Beyond the legacy
// id/provider/authType/name/apiKey/data fields it accepts what the dashboard
// add-key modal sends, mirroring upstream POST /api/providers: priority,
// providerSpecificData, testStatus and proxyPoolId.
type createConnectionRequest struct {
	ID                   string         `json:"id"`
	Provider             string         `json:"provider"`
	AuthType             string         `json:"authType"`
	Name                 string         `json:"name"`
	DisplayName          string         `json:"displayName"`
	Email                string         `json:"email"`
	APIKey               string         `json:"apiKey"`
	AccessToken          string         `json:"accessToken"`
	RefreshToken         string         `json:"refreshToken"`
	TokenType            string         `json:"tokenType"`
	ExpiresAt            string         `json:"expiresAt"`
	ExpiresIn            int            `json:"expiresIn"`
	TestStatus           string         `json:"testStatus"`
	ProxyPoolID          string         `json:"proxyPoolId"`
	Priority             *int           `json:"priority"`
	DefaultModel         string         `json:"defaultModel"`
	ProviderSpecificData map[string]any `json:"providerSpecificData"`
	Data                 any            `json:"data"`
	// AllowOverwrite (or its legacy `overwrite` spelling) states that a
	// name collision is intended. A request carrying an id is already an
	// explicit edit and never needs the flag.
	AllowOverwrite bool `json:"allowOverwrite"`
	Overwrite      bool `json:"overwrite"`
	// Replace states that a duplicate-account collision is intended: the
	// existing connection is refreshed in place instead of a second row being
	// inserted for the same account.
	Replace bool `json:"replace"`
}

// isCompatibleNodeProviderID reports whether providerID names a custom
// provider node rather than a registry provider.
func isCompatibleNodeProviderID(providerID string) bool {
	return strings.HasPrefix(providerID, "openai-compatible-") ||
		strings.HasPrefix(providerID, "anthropic-compatible-") ||
		strings.HasPrefix(providerID, "custom-embedding-")
}

// foldTopLevelOAuthFields copies top-level OAuth token fields into dataMap
// when they were not already nested under data, preserving backward
// compatibility with collectors that post flat connection payloads.
func foldTopLevelOAuthFields(dataMap map[string]any, req *createConnectionRequest) {
	if dataMap == nil || req == nil {
		return
	}
	setIfAbsent := func(key, val string) {
		if val == "" {
			return
		}
		if existing, ok := dataMap[key]; !ok || existing == nil || existing == "" {
			dataMap[key] = val
		}
	}
	setIfAbsent("accessToken", req.AccessToken)
	if req.AccessToken != "" {
		setIfAbsent("apiKey", req.AccessToken)
	}
	setIfAbsent("refreshToken", req.RefreshToken)
	setIfAbsent("tokenType", req.TokenType)
	setIfAbsent("email", req.Email)
	if req.ExpiresIn > 0 {
		if existing, ok := dataMap["expiresIn"]; !ok || existing == nil || existing == 0 {
			dataMap["expiresIn"] = req.ExpiresIn
		}
	}
	setIfAbsent("expiresAt", req.ExpiresAt)
}

// HandleCreateConnection handles POST /api/connections.
// Builds the connection data payload (apiKey + providerSpecificData +
// testStatus + proxyPoolId) and inserts the row with an explicit priority.
func (h *DashboardHandler) HandleCreateConnection(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	defer r.Body.Close()

	var req createConnectionRequest
	if len(body) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
	}

	if req.Provider == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing provider")
		return
	}
	// An id in the body means the caller is editing a known connection; its
	// absence is what makes this a create, and a create must not quietly
	// replace an existing one.
	explicitID := req.ID != ""
	if !explicitID {
		req.ID = uuid.New().String()
	}
	if req.AuthType == "" {
		// A create that names no auth type stores the taxonomy's apikey
		// kind: the credential it carries is a pasted key. The READ side
		// maps an empty stored value to "free", because that is what a
		// row written before this default existed actually carries — the
		// no-auth providers.
		req.AuthType = providers.AuthTypeAPIKey
	}
	name := req.Name
	if name == "" {
		name = req.DisplayName
	}
	dataMap, rawData := decodeConnectionData(req.Data)
	if dataMap == nil {
		dataMap = make(map[string]any)
	}

	apiKey := req.APIKey
	if apiKey == "" {
		if k, ok := dataMap["apiKey"].(string); ok {
			apiKey = k
		}
	}
	// free-pi has two doors — the sign-in flow and a pasted session token — and
	// both label the row from the account handle: the sign-in flow carries the
	// handle over from /me, and the paste door resolves it live from the pasted
	// token (the same /me call the CLI makes). A dead token or a failed lookup
	// falls back to the free-pi, free-pi 2, … series so the row is never
	// nameless.
	if name == "" && apiKey != "" && strings.EqualFold(providers.ResolveAlias(req.Provider), "free-pi") {
		if handle := providers.FreePiAccountHandle(apiKey); handle != "" {
			name = handle
		}
	}
	if name == "" && strings.EqualFold(providers.ResolveAlias(req.Provider), "free-pi") {
		name = h.Repo.FreePiConnectionName("")
	}
	if apiKey != "" {
		dataMap["apiKey"] = apiKey
	}
	foldTopLevelOAuthFields(dataMap, &req)
	if len(req.ProviderSpecificData) > 0 {
		dataMap["providerSpecificData"] = req.ProviderSpecificData
	}
	if req.TestStatus != "" {
		dataMap["testStatus"] = req.TestStatus
	}
	if req.ProxyPoolID != "" {
		dataMap["proxyPoolId"] = req.ProxyPoolID
	}
	// Upstream POST /api/providers stores the compatible node's default model
	// alongside the key (AddApiKeyModal sends defaultModel for compatible nodes).
	if req.DefaultModel != "" {
		dataMap["defaultModel"] = req.DefaultModel
	}

	// Upstream POST /api/providers rebuilds providerSpecificData from the node
	// row for compatible providers: the node owns the public prefix, endpoint
	// and name. If a connection is stored without them, /v1/models falls back
	// to the internal "openai-compatible-chat-<uuid>" id, which is not a model
	// alias any client can use. Keep unrelated keys the modal sent (for example
	// assignedModel) while replacing the node-owned ones.
	if isCompatibleNodeProviderID(req.Provider) {
		node, nodeData, err := h.Repo.GetProviderNodeByID(req.Provider)
		if err != nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if node == nil {
			handlerutil.WriteJSONError(w, http.StatusNotFound, "Provider node not found")
			return
		}
		if nodeData == nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, "Provider node data is invalid")
			return
		}
		psd, _ := dataMap["providerSpecificData"].(map[string]any)
		if psd == nil {
			psd = make(map[string]any)
		}
		psd["prefix"] = nodeData.Prefix
		nodeType := ""
		if node.Type != nil {
			nodeType = *node.Type
		}
		if nodeType == "openai-compatible" {
			psd["apiType"] = nodeData.APIType
		} else {
			delete(psd, "apiType")
		}
		psd["baseUrl"] = nodeData.BaseURL
		if node.Name != nil {
			psd["nodeName"] = *node.Name
		}
		dataMap["providerSpecificData"] = psd
	}

	dataStr := rawData
	if len(dataMap) > 0 {
		encoded, err := json.Marshal(dataMap)
		if err != nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to encode connection data")
			return
		}
		dataStr = string(encoded)
	}

	// A create that reuses a name that is already in use used to replace the
	// stored key without a word: a script naming rows "Key 1", "Key 2", … kept
	// the existing pool entries and handed back a success. A caller that means
	// "change the key behind this name" passes an id or an explicit overwrite;
	// everyone else gets a typed 409 naming the row that would have been
	// replaced. #4311
	if !explicitID && req.AuthType == providers.AuthTypeAPIKey && name != "" {
		existing, err := h.Repo.GetProviderConnectionByName(req.Provider, req.AuthType, name)
		if err != nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if existing != nil {
			if !req.AllowOverwrite && !req.Overwrite {
				handlerutil.WriteJSON(w, http.StatusConflict, map[string]any{
					"error": "A connection named \"" + name + "\" already exists for provider \"" +
						req.Provider + "\". Pass allowOverwrite: true to replace it.",
					"code":         "PROVIDER_NAME_CONFLICT",
					"existingId":   existing.ID,
					"existingName": existing.Name,
				})
				return
			}
			// Overwriting rewrites the row in place, keeping its id and its
			// place in the rotation; adding a second row with the same name would
			// leave the account picker with two candidates it cannot tell apart.
			if err := h.Repo.ReplaceProviderConnectionPayload(existing.ID, name, dataStr); err != nil {
				handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
				return
			}
			handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
				"status":   "ok",
				"id":       existing.ID,
				"replaced": existing.ID,
			})
			return
		}
	}

	// Re-running an OAuth flow for an account that is already connected used to
	// insert a second row. That is not cosmetic: the account fallback logic
	// walks connections in order and locks the failing one per model, so a
	// duplicate makes the router "fall back" to the same account's quota and
	// lock it twice.
	//
	// The default is to refuse with a 409 naming the row that already holds
	// this account, so the UI can offer "update that account instead" rather
	// than dead-ending. `replace: true` refreshes the existing connection in
	// place, keeping its id and priority and clearing the model locks that
	// described the old token.
	if !explicitID {
		if dup, dupData := h.findDuplicateConnection(req.Provider, dataMap, name); dup != nil {
			if !req.Replace {
				handlerutil.WriteJSON(w, http.StatusConflict, map[string]any{
					"error": "This account is already connected.",
					"code":  "duplicate",
					"duplicate": map[string]any{
						"existingId":   dup.ID,
						"existingName": connectionDisplayName(dup),
						"identityKind": IdentityOf(req.Provider, dupData, connectionDisplayName(dup)).Kind,
					},
				})
				return
			}
			// Replace in place: the old failure state described the old token,
			// so keeping it would leave a healthy account cooling down.
			if err := h.Repo.ClearConnectionModelLocks(r.Context(), dup.ID); err != nil {
				handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
				return
			}
			if err := h.Repo.ReplaceProviderConnectionPayload(dup.ID, connectionDisplayName(dup), dataStr); err != nil {
				handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
				return
			}
			handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
				"status":   "ok",
				"id":       dup.ID,
				"replaced": true,
				// The row as it is NOW. `dup` was read before the write, so echoing
				// it described the credential that was just replaced: a caller that
				// checked the response saw "disabled", lastError and all, for an
				// account the replace had made active one line earlier.
				"connection": sanitizeProviderConnection(replacedConnection(h.Repo, dup)),
			})
			return
		}
	}

	if err := h.Repo.CreateProviderConnectionFull(req.ID, req.Provider, req.AuthType, name, req.Priority, dataStr); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	// A new croli connection brings a new bridge origin; the aggregate must not
	// keep serving a stale union.
	if req.Provider == providers.CroliID {
		pruneCroliDiscoveryCache()
	}
	// The same for a new lebrel connection.
	if req.Provider == providers.LebrelID {
		pruneLebrelDiscoveryCache()
		pruneLebrelNativeCatalogue()
	}

	InvalidateProviderStatsCache()
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"id":     req.ID,
	})
}

// decodeConnectionData normalises the legacy `data` field into a mutable map
// plus the raw string form for payloads that are not a JSON object (those are
// stored verbatim, as before).
func decodeConnectionData(data any) (map[string]any, string) {
	switch d := data.(type) {
	case nil:
		return nil, ""
	case string:
		var m map[string]any
		if err := json.Unmarshal([]byte(d), &m); err == nil {
			return m, ""
		}
		return nil, d
	case map[string]any:
		return d, ""
	default:
		encoded, err := json.Marshal(d)
		if err != nil {
			return nil, ""
		}
		var m map[string]any
		if err := json.Unmarshal(encoded, &m); err == nil {
			return m, ""
		}
		return nil, string(encoded)
	}
}

// HandleUpdateConnection handles PUT /api/connections/{id}.
// Parses name, priority, isActive, data and calls UpdateProviderConnection or SetConnectionStatus.
func (h *DashboardHandler) HandleUpdateConnection(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing connection id")
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	defer r.Body.Close()

	var rawBody map[string]any
	if err := json.Unmarshal(body, &rawBody); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}

	existing, err := h.Repo.GetProviderConnectionByID(id)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if existing == nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "connection not found")
		return
	}

	_, hasName := rawBody["name"]
	_, hasPriority := rawBody["priority"]
	_, hasData := rawBody["data"]
	_, hasPSD := rawBody["providerSpecificData"]
	_, hasAssignedModel := rawBody["assignedModel"]
	_, hasProxyPool := rawBody["proxyPoolId"]
	// Issue #154: rotating the credential from the edit modal. Blank (or
	// whitespace-only) means "keep the stored key" — the modal shows it as a
	// mask and sends nothing when the user did not type one.
	newAPIKey := ""
	if s, ok := rawBody["apiKey"].(string); ok {
		newAPIKey = strings.TrimSpace(s)
	}
	hasAPIKey := newAPIKey != ""
	a, hasIsActive := false, false
	if rawActive, exists := rawBody["isActive"]; exists && rawActive != nil {
		switch v := rawActive.(type) {
		case bool:
			a, hasIsActive = v, true
		case float64:
			a, hasIsActive = v != 0, true
		case int:
			a, hasIsActive = v != 0, true
		case int64:
			a, hasIsActive = v != 0, true
		case string:
			trimmed := strings.ToLower(strings.TrimSpace(v))
			a, hasIsActive = trimmed == "1" || trimmed == "true", true
		}
	}

	// Upstream normalizeProxyPoolUpdate: null/""/"__none__" unbinds, anything
	// else must reference an existing pool.
	proxyPoolID := ""
	unbindProxyPool := false
	if hasProxyPool {
		switch v := rawBody["proxyPoolId"].(type) {
		case nil:
			unbindProxyPool = true
		case string:
			trimmed := strings.TrimSpace(v)
			if trimmed == "" || trimmed == "__none__" {
				unbindProxyPool = true
			} else {
				proxyPoolID = trimmed
			}
		default:
			unbindProxyPool = true
		}
		if proxyPoolID != "" {
			isTarget := strings.HasPrefix(proxyPoolID, "type:") ||
				strings.HasPrefix(proxyPoolID, "group:")
			if !isTarget {
				pool, perr := h.Repo.GetProxyPool(proxyPoolID)
				if perr != nil || pool == nil {
					candidates := h.Repo.ActivePoolsByTarget(proxyPoolID)
					if len(candidates) == 0 {
						handlerutil.WriteJSONError(w, http.StatusBadRequest, "Proxy pool not found")
						return
					}
				}
			}
		}
	}

	// Fast path: if only updating active status
	if hasIsActive && !hasName && !hasPriority && !hasData && !hasPSD && !hasAssignedModel && !hasProxyPool && !hasAPIKey {
		if err := h.Repo.SetConnectionStatus(id, a); err != nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "id": id, "isActive": a})
		return
	}

	name := ""
	if n, ok := rawBody["name"].(string); ok && n != "" {
		name = n
	} else if existing.Name != nil {
		name = *existing.Name
	}
	// A NULL priority must stay NULL. Defaulting it to 0 would sort this row
	// ahead of every other account (0 beats every positive rank) and silently
	// promote it to the top of the rotation on any unrelated edit — rename,
	// proxy assignment, model assignment.
	priority := existing.Priority
	if p, ok := rawBody["priority"].(float64); ok {
		priority = lo.ToPtr(int(p))
	}
	isActive := existing.IsActive == 1
	if hasIsActive {
		isActive = a
	}

	dataStr := existing.Data
	if hasData || hasPSD || hasAssignedModel || hasProxyPool || hasAPIKey {
		dataMap := make(map[string]any)
		if existing.Data != "" {
			_ = json.Unmarshal([]byte(existing.Data), &dataMap)
		}

		if hasData && rawBody["data"] != nil {
			switch d := rawBody["data"].(type) {
			case string:
				var m map[string]any
				if err := json.Unmarshal([]byte(d), &m); err == nil {
					for k, v := range m {
						if k == "providerSpecificData" {
							if psd, ok := v.(map[string]any); ok {
								mergeMapField(dataMap, "providerSpecificData", psd)
								continue
							}
						}
						dataMap[k] = v
					}
				} else {
					dataStr = d
				}
			case map[string]any:
				for k, v := range d {
					if k == "providerSpecificData" {
						if psd, ok := v.(map[string]any); ok {
							mergeMapField(dataMap, "providerSpecificData", psd)
							continue
						}
					}
					dataMap[k] = v
				}
			}
		}

		// Issue #154: credential rotation. Only the key itself is replaced —
		// testStatus/lastError stay whatever the last probe decided. The modal
		// clears them explicitly once it has validated the new key against the
		// provider, which is the only evidence that justifies marking the row
		// active again (upstream EditConnectionModal sends testStatus).
		if hasAPIKey {
			dataMap["apiKey"] = newAPIKey
		}

		if hasPSD {
			if psd, ok := rawBody["providerSpecificData"].(map[string]any); ok {
				mergeMapField(dataMap, "providerSpecificData", psd)
			}
		}

		if hasAssignedModel {
			if am, ok := rawBody["assignedModel"].(string); ok {
				dataMap["assignedModel"] = am
			} else if rawBody["assignedModel"] == nil {
				delete(dataMap, "assignedModel")
			}
		}

		if hasProxyPool {
			// Write both locations: upstream keeps the binding in
			// providerSpecificData.proxyPoolId, while this backend's chat
			// resolver reads the top-level proxyPoolId.
			if unbindProxyPool {
				delete(dataMap, "proxyPoolId")
				if psd, ok := dataMap["providerSpecificData"].(map[string]any); ok {
					delete(psd, "proxyPoolId")
				}
			} else {
				dataMap["proxyPoolId"] = proxyPoolID
				mergeMapField(dataMap, "providerSpecificData", map[string]any{"proxyPoolId": proxyPoolID})
			}
		}

		if b, err := json.Marshal(dataMap); err == nil {
			dataStr = string(b)
		}
	}

	if err := h.Repo.UpdateProviderConnection(id, name, priority, isActive, dataStr); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	// A croli connection carries the bridge URL its catalogue was discovered
	// from; an edit must not leave the old bridge's models on the page for the
	// cache TTL. Prune per origin — the old URL and the new one — instead of
	// wiping every bridge's catalogue for a rename.
	if existing.Provider == providers.CroliID {
		pruneCroliDiscoveryCacheForConnection(existing, dataStr)
	}
	// A lebrel connection carries its bridge URL the same way.
	if existing.Provider == providers.LebrelID {
		pruneLebrelDiscoveryCacheForConnection(existing, dataStr)
		pruneLebrelNativeCatalogue()
	}

	if existing.Provider == "gemini-web" && hasAPIKey {
		var oldRaw map[string]any
		if existing.Data != "" && json.Unmarshal([]byte(existing.Data), &oldRaw) == nil {
			if oldKey, _ := oldRaw["apiKey"].(string); oldKey != "" && oldKey != newAPIKey {
				executor.GeminiWebEvictSession(oldKey)
			}
		}
	}

	InvalidateProviderStatsCache()
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "id": id})
}

// HandleReorderConnection handles POST /api/connections/{id}/reorder.
// Body: {"direction": "up"|"down"}.
//
// The whole swap plus the 1..N renumbering happens in one transaction,
// so the pool can never end up with two rows sharing a priority. See
// Repo.ReorderProviderConnections for why the previous two-PUT client swap was
// not safe.
func (h *DashboardHandler) HandleReorderConnection(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing connection id")
		return
	}

	raw, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	var body struct {
		Direction string `json:"direction"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}

	direction := 0
	switch strings.ToLower(strings.TrimSpace(body.Direction)) {
	case "up":
		direction = -1
	case "down":
		direction = 1
	default:
		handlerutil.WriteJSONError(w, http.StatusBadRequest, `direction must be "up" or "down"`)
		return
	}

	conn, err := h.Repo.GetProviderConnectionByID(id)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if conn == nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "connection not found")
		return
	}

	if err := h.Repo.ReorderProviderConnections(conn.Provider, id, direction); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	conns, err := h.Repo.GetProviderConnections(conn.Provider, false)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "id": id, "connections": conns})
}

func mergeMapField(target map[string]any, key string, source map[string]any) {
	existing, _ := target[key].(map[string]any)
	if existing == nil {
		existing = make(map[string]any)
	}
	for k, v := range source {
		existing[k] = v
	}
	target[key] = existing
}

// HandleExportProviderKeys handles GET /api/providers/{id}/export-keys.
// Returns all stored connections for a given provider with unmasked raw credentials.
// Matches upstream decolua/9router#4889 exportProviderKeys contract.
func (h *DashboardHandler) HandleExportProviderKeys(w http.ResponseWriter, r *http.Request) {
	providerID := getURLParam(r, "id")
	if providerID == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "Provider ID required")
		return
	}

	conns, err := h.Repo.GetProviderConnections(providerID, false)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	type exportedKey struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		AuthType string `json:"authType"`
		Key      string `json:"key"`
	}

	exported := make([]exportedKey, 0, len(conns))
	for _, c := range conns {
		if c == nil {
			continue
		}
		var data map[string]any
		if c.Data != "" {
			_ = json.Unmarshal([]byte(c.Data), &data)
		}
		key := ""
		if data != nil {
			if k, ok := data["apiKey"].(string); ok && k != "" {
				key = k
			} else if tok, ok := data["accessToken"].(string); ok && tok != "" {
				key = tok
			}
		}

		name := ""
		if c.Name != nil && *c.Name != "" {
			name = *c.Name
		} else if c.Email != nil && *c.Email != "" {
			name = *c.Email
		} else {
			name = c.ID
		}

		exported = append(exported, exportedKey{
			ID:       c.ID,
			Name:     name,
			AuthType: c.AuthType,
			Key:      key,
		})
	}

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"connections": exported,
	})
}

// HandleDeleteConnection handles DELETE /api/connections/{id}.
// Calls DeleteProviderConnection.
func (h *DashboardHandler) HandleDeleteConnection(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing connection id")
		return
	}

	// Read the row before deleting it: a croli connection's bridge URL is
	// the cache key its catalogue was discovered under. A failed read
	// changes nothing — the delete below still runs as before.
	var deleted *models.ProviderConnection
	if conn, err := h.Repo.GetProviderConnectionByID(id); err == nil {
		deleted = conn
	}

	if err := h.Repo.DeleteProviderConnection(id); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	// A deleted bridge must stop offering its models at once, not for the
	// rest of the cache TTL.
	if deleted != nil && deleted.Provider == providers.CroliID {
		if c, ok := croliConnCredsFrom(deleted); ok {
			pruneCroliDiscoveryCacheForOrigin(c.origin)
		} else {
			pruneCroliDiscoveryCache()
		}
	}
	// The same for a deleted lebrel bridge.
	if deleted != nil && deleted.Provider == providers.LebrelID {
		if c, ok := lebrelConnCredsFrom(deleted); ok {
			pruneLebrelDiscoveryCacheForOrigin(c.origin)
		} else {
			pruneLebrelDiscoveryCache()
		}
		pruneLebrelNativeCatalogue()
		// A deleted connection leaves its account pool behind: the
		// rotation state would outlive the row that described it.
		executor.ForgetLebrelPool(id)
	}

	InvalidateProviderStatsCache()
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "id": id})
}

// HandleGetConnectionModels handles GET /api/providers/{id}/models.
// Mirrors upstream src/app/api/providers/[id]/models/route.js for
// OpenAI/Anthropic-compatible connections: the id is a connection id whose
// provider must be an openai-compatible-*/anthropic-compatible-* node. The
// node baseUrl is probed for GET /models (upstream parity: OpenAI uses
// Bearer, Anthropic strips a /messages suffix and sends x-api-key +
// anthropic-version plus Bearer). Other providers answer 400.
func (h *DashboardHandler) HandleGetConnectionModels(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing connection id")
		return
	}
	h.writeConnectionModels(w, r, id)
}

// writeConnectionModels is HandleGetConnectionModels with the connection id
// already resolved. The split exists because model sync (POST
// /api/models/sync) needs the same discovery for a connection it selected
// itself, and a second copy of this provider-by-provider chain would be free
// to drift from the one the dashboard imports models with (#179).
func (h *DashboardHandler) writeConnectionModels(w http.ResponseWriter, r *http.Request, id string) {
	conn, err := h.Repo.GetProviderConnectionByID(id)
	if err != nil || conn == nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "connection not found")
		return
	}
	var connData struct {
		APIKey               string         `json:"apiKey"`
		AccessToken          string         `json:"accessToken"`
		RefreshToken         string         `json:"refreshToken"`
		ProviderSpecificData map[string]any `json:"providerSpecificData"`
	}
	if conn.Data != "" {
		_ = json.Unmarshal([]byte(conn.Data), &connData)
	}
	// The Zed catalogue branch reads the same fields through a named type.
	zedData := &zedConnectionData{
		APIKey:               connData.APIKey,
		AccessToken:          connData.AccessToken,
		ProviderSpecificData: connData.ProviderSpecificData,
	}

	type modelItem struct {
		ID           string          `json:"id"`
		Name         string          `json:"name"`
		Capabilities map[string]bool `json:"capabilities,omitempty"`
	}

	if conn.Provider == "antigravity" {
		token := connData.AccessToken
		if token == "" {
			token = connData.APIKey
		}
		if token == "" {
			handlerutil.WriteJSONError(w, http.StatusUnauthorized, "no valid token found")
			return
		}
		projectID := "antigravity"
		if connData.ProviderSpecificData != nil {
			if p, ok := connData.ProviderSpecificData["projectId"].(string); ok && p != "" {
				projectID = p
			}
		}
		reqPayload, _ := json.Marshal(map[string]any{"project": projectID})
		headers := map[string]string{
			"Content-Type":  "application/json",
			"Authorization": "Bearer " + token,
			"User-Agent":    h.resolveAntigravityIdentity(conn).UserAgent,
		}
		status, body, err := validateProbeDo(r.Context(), http.MethodPost, "https://daily-cloudcode-pa.googleapis.com/v1internal:fetchAvailableModels", headers, reqPayload)
		if err != nil {
			statusCode, _, errMsg := ClassifyUpstreamNetworkError(err)
			handlerutil.WriteJSONError(w, statusCode, "failed to fetch antigravity models: "+errMsg)
			return
		}
		if status != http.StatusOK {
			handlerutil.WriteJSONError(w, status, fmt.Sprintf("failed to fetch models: %d", status))
			return
		}
		var agResp struct {
			Models map[string]struct {
				DisplayName      string `json:"displayName"`
				SupportsImages   bool   `json:"supportsImages"`
				SupportsThinking bool   `json:"supportsThinking"`
				IsInternal       bool   `json:"isInternal"`
			} `json:"models"`
		}
		if err := json.Unmarshal(body, &agResp); err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadGateway, "invalid JSON from antigravity models")
			return
		}
		var modelsList []modelItem
		for k, m := range agResp.Models {
			// One filter for the picker and the quota panel: the old inline
			// check (IsInternal || chat_/tab_ prefix) let through image, TTS
			// and retired surfaces the backend still advertises, so the
			// picker offered models that answer 400/404.
			if !providers.IsDiscoverableAntigravityModel(k) {
				continue
			}
			displayName := m.DisplayName
			if displayName == "" {
				displayName = k
			}
			modelsList = append(modelsList, modelItem{
				ID:   k,
				Name: displayName,
				Capabilities: map[string]bool{
					"vision":    m.SupportsImages,
					"reasoning": m.SupportsThinking,
				},
			})
		}
		sort.Slice(modelsList, func(i, j int) bool {
			return modelsList[i].ID < modelsList[j].ID
		})
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"provider":     conn.Provider,
			"connectionId": conn.ID,
			"models":       modelsList,
		})
		return
	}

	if conn.Provider == "gemini-cli" {
		token := connData.AccessToken
		if token == "" {
			token = connData.APIKey
		}
		if token == "" {
			handlerutil.WriteJSONError(w, http.StatusUnauthorized, "no valid token found")
			return
		}
		projectID := ""
		if connData.ProviderSpecificData != nil {
			if p, ok := connData.ProviderSpecificData["projectId"].(string); ok && p != "" {
				projectID = p
			}
		}
		reqPayload, _ := json.Marshal(map[string]any{"project": projectID})
		headers := map[string]string{
			"Content-Type":  "application/json",
			"Authorization": "Bearer " + token,
		}
		status, body, err := validateProbeDo(r.Context(), http.MethodPost, "https://cloudcode-pa.googleapis.com/v1internal:fetchAvailableModels", headers, reqPayload)
		if err != nil {
			statusCode, _, errMsg := ClassifyUpstreamNetworkError(err)
			handlerutil.WriteJSONError(w, statusCode, "failed to fetch gemini-cli models: "+errMsg)
			return
		}
		if status != http.StatusOK {
			handlerutil.WriteJSONError(w, status, fmt.Sprintf("failed to fetch models: %d", status))
			return
		}
		var resp struct {
			Models map[string]struct {
				DisplayName      string `json:"displayName"`
				SupportsImages   bool   `json:"supportsImages"`
				SupportsThinking bool   `json:"supportsThinking"`
				IsInternal       bool   `json:"isInternal"`
			} `json:"models"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadGateway, "invalid JSON from gemini-cli models")
			return
		}
		var modelsList []modelItem
		for k, m := range resp.Models {
			if m.IsInternal || strings.HasPrefix(k, "chat_") || strings.HasPrefix(k, "tab_") {
				continue
			}
			displayName := m.DisplayName
			if displayName == "" {
				displayName = k
			}
			modelsList = append(modelsList, modelItem{
				ID:   k,
				Name: displayName,
				Capabilities: map[string]bool{
					"vision":    m.SupportsImages,
					"reasoning": m.SupportsThinking,
				},
			})
		}
		sort.Slice(modelsList, func(i, j int) bool {
			return modelsList[i].ID < modelsList[j].ID
		})
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"provider":     conn.Provider,
			"connectionId": conn.ID,
			"models":       modelsList,
		})
		return
	}

	// Cline / ClinePass. The full catalogue is published at /api/v1/models; the
	// subscription namespace lives only on the recommended feed, so the two are
	// resolved separately and kept disjoint — advertising a cline-pass/* id on the
	// free connection gets a 403 ENTITLEMENT_ERROR. Both take the 9Router identity
	// headers plus the WorkOS bearer for OAuth connections.
	if isClineFamily(conn.Provider) {
		token := connData.AccessToken
		if token == "" {
			token = connData.APIKey
		}
		if token == "" {
			handlerutil.WriteJSONError(w, http.StatusUnauthorized, "no valid token found")
			return
		}
		// OAuth connections present the 9Router identity plus the WorkOS bearer
		// (upstream buildModelListHeaders); API-key connections send only
		// Accept + Authorization.
		var headers map[string]string
		if connData.AccessToken != "" {
			headers = providers.ClineIdentityHeaders(updater.CurrentVersion, map[string]string{"Accept": "application/json"})
		} else {
			headers = map[string]string{"Accept": "application/json"}
		}
		headers["Authorization"] = "Bearer " + clineAuthHeader(token)
		isPass := isClinePassProvider(conn.Provider)
		url := clineModelsURL
		if isPass {
			url = clineRecommendedModelsURL
		}
		status, body, err := validateProbeDo(r.Context(), http.MethodGet, url, headers, nil)
		if err != nil {
			statusCode, _, errMsg := ClassifyUpstreamNetworkError(err)
			handlerutil.WriteJSONError(w, statusCode, "failed to fetch cline models: "+errMsg)
			return
		}
		if status != http.StatusOK {
			handlerutil.WriteJSONError(w, status, fmt.Sprintf("failed to fetch models: %d", status))
			return
		}
		var models []any
		if isPass {
			// The subscription namespace is only published on the recommended feed,
			// under its own key. Reading Data/Models here would find nothing.
			var rec struct {
				ClinePass []any `json:"clinePass"`
			}
			_ = json.Unmarshal(body, &rec)
			models = rec.ClinePass
		} else {
			var cat struct {
				Data   []any `json:"data"`
				Models []any `json:"models"`
			}
			_ = json.Unmarshal(body, &cat)
			models = cat.Data
			if len(models) == 0 {
				models = cat.Models
			}
			models = filterClineNamespace(models, false)
		}
		if !isPass {
			// The free tier is published on a separate feed: the catalogue carries no
			// cline-free/* ids at all. The feed is additive and a dead feed must never
			// take the catalogue down with it, so ids already present win.
			models = mergeClineFreeTier(models, clineFreeTierModels(r.Context()))
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"provider":     conn.Provider,
			"connectionId": conn.ID,
			"models":       models,
		})
		return
	}

	// GitHub Copilot's catalogue is entitlement-shaped: each entry carries a
	// capabilities block and a policy block, and the account's rights are
	// expressed through them rather than through the id. Filtering on the id
	// alone advertises models the account is not entitled to, which then fail
	// upstream with 400.
	if isGitHubProvider(conn.Provider) {
		copilotModels, err := fetchCopilotCatalogModels(r.Context(), conn.Data)
		if err != nil {
			status := http.StatusBadGateway
			var usErr *upstreamStatusError
			if errors.As(err, &usErr) && usErr.Status != 0 {
				status = usErr.Status
			}
			handlerutil.WriteJSONError(w, status, "failed to fetch Copilot models: "+err.Error())
			return
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"provider":     conn.Provider,
			"connectionId": conn.ID,
			"models":       copilotModels,
		})
		return
	}
	// CodeBuddy (both variants) and WorkBuddy expose no /models route at all —
	// probed live, every candidate path answers 404 — so the generic branch
	// reported "does not support models listing" and the dashboard's fetch
	// button was dead. The catalogue lives in the Go registry
	// (providers.ProviderModels), which is the same list the chat router serves,
	// so Import offers exactly what a request can reach.
	//
	// WorkBuddy is a separate service with its own smaller catalogue and must not
	// inherit the CodeBuddy list: ids CodeBuddy still serves are rejected by
	// WorkBuddy, and importing them seeds models that fail on first use.
	if isCodebuddyFamily(conn.Provider) {
		ids := codebuddyCatalogModels(conn.Provider)
		items := make([]map[string]any, 0, len(ids))
		for _, id := range ids {
			items = append(items, map[string]any{"id": id, "name": id})
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"provider":     conn.Provider,
			"connectionId": conn.ID,
			"models":       items,
			"warning":      "CodeBuddy exposes no /models endpoint — using the built-in catalogue.",
		})
		return
	}
	// Cline / ClinePass publish live catalogues on their own host rather than a
	// plain /models URL, and the two namespaces are disjoint, so the branch
	// resolves which connection it is before fetching.
	if isClineFamily(conn.Provider) {
		items, warning, ferr := fetchClineModels(r.Context(), conn.Provider, conn.Data, clineCatalogTimeout)
		if ferr != nil {
			handlerutil.WriteJSONError(w, http.StatusBadGateway, "failed to fetch Cline models: "+ferr.Error())
			return
		}
		payload := map[string]any{
			"provider":     conn.Provider,
			"connectionId": conn.ID,
			"models":       items,
		}
		if warning != "" {
			payload["warning"] = warning
		}
		handlerutil.WriteJSON(w, http.StatusOK, payload)
		return
	}
	// Qoder's catalogue lives behind a COSY-signed gateway endpoint rather than
	// a plain /models URL, so it needs its own branch.
	if conn.Provider == "qoder" || conn.Provider == "qoder-cn" {
		token := connData.APIKey
		if token == "" {
			token = connData.AccessToken
		}
		qoderModels, err := fetchQoderCatalogModels(r.Context(), conn.Provider, token, connData.ProviderSpecificData)
		if err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadGateway, "failed to fetch Qoder models: "+err.Error())
			return
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"provider":     conn.Provider,
			"connectionId": conn.ID,
			"models":       qoderModels,
		})
		return
	}

	// Zed's catalogue is behind a two-layer auth: the account token is traded
	// for a short-lived LLM token first, so it needs its own branch rather
	// than the plain bearer /models fetch.
	if conn.Provider == "zed" {
		zedModels, err := fetchZedCatalogModels(r.Context(), conn, zedData)
		if err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadGateway, "failed to fetch Zed models: "+err.Error())
			return
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"provider":     conn.Provider,
			"connectionId": conn.ID,
			"models":       zedModels,
		})
		return
	}

	// OpenAI-compatible aggregators with a live /v1/models catalogue. The
	// connection's key is the only credential these need.
	if listURL := providers.ModelsListURL(conn.Provider); listURL != "" {
		token := connData.APIKey
		if token == "" {
			token = connData.AccessToken
		}
		if token == "" {
			handlerutil.WriteJSONError(w, http.StatusUnauthorized, "no API key configured")
			return
		}
		headers := map[string]string{"Authorization": "Bearer " + token}
		for k, v := range providers.ModelsListHeaders(conn.Provider) {
			headers[k] = v
		}
		status, body, err := validateProbeDo(r.Context(), http.MethodGet, listURL, headers, nil)
		if err != nil {
			statusCode, _, errMsg := ClassifyUpstreamNetworkError(err)
			handlerutil.WriteJSONError(w, statusCode, "failed to fetch models: "+errMsg)
			return
		}
		if status != http.StatusOK {
			handlerutil.WriteJSONError(w, status, fmt.Sprintf("failed to fetch models: %d", status))
			return
		}
		var listResp struct {
			Data   []any `json:"data"`
			Models []any `json:"models"`
		}
		_ = json.Unmarshal(body, &listResp)
		items := listResp.Data
		if len(items) == 0 {
			items = listResp.Models
		}
		if conn.Provider == "nous" {
			handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
				"provider":     conn.Provider,
				"connectionId": conn.ID,
				"models":       providers.NormalizeRoutedNousModels(items),
			})
			return
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"provider":     conn.Provider,
			"connectionId": conn.ID,
			"models":       items,
		})
		return
	}

	isOpenAI := strings.HasPrefix(conn.Provider, "openai-compatible-")
	isAnthropic := strings.HasPrefix(conn.Provider, "anthropic-compatible-")
	if !isOpenAI && !isAnthropic {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "provider "+conn.Provider+" does not support models listing")
		return
	}
	baseURL := ""
	if connData.ProviderSpecificData != nil {
		if v, ok := connData.ProviderSpecificData["baseUrl"].(string); ok {
			baseURL = strings.TrimSpace(v)
		}
	}
	if baseURL == "" {
		if _, nodeData, nerr := h.Repo.GetProviderNodeByID(conn.Provider); nerr == nil && nodeData != nil {
			baseURL = strings.TrimSpace(nodeData.BaseURL)
		}
	}
	if baseURL == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "no base URL configured for OpenAI compatible provider")
		return
	}
	baseURL = strings.TrimSuffix(baseURL, "/")
	headers := map[string]string{"Content-Type": "application/json"}
	if isAnthropic {
		baseURL = strings.TrimSuffix(baseURL, "/messages")
		headers["x-api-key"] = connData.APIKey
		headers["anthropic-version"] = "2023-06-01"
		headers["Authorization"] = "Bearer " + connData.APIKey
	} else {
		headers["Authorization"] = "Bearer " + connData.APIKey
	}
	status, body, err := validateProbeDo(r.Context(), http.MethodGet, baseURL+"/models", headers, nil)
	if err != nil {
		statusCode, _, errMsg := ClassifyUpstreamNetworkError(err)
		handlerutil.WriteJSONError(w, statusCode, "failed to fetch models: "+errMsg)
		return
	}
	if status != http.StatusOK {
		handlerutil.WriteJSONError(w, status, "failed to fetch models: "+http.StatusText(status))
		return
	}
	var parsed struct {
		Data   []any `json:"data"`
		Models []any `json:"models"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadGateway, "invalid models response")
		return
	}
	models := parsed.Data
	if models == nil {
		models = parsed.Models
	}
	if models == nil {
		models = []any{}
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"provider":     conn.Provider,
		"connectionId": conn.ID,
		"models":       models,
	})
}

// clineFreeTierEndpoint publishes Cline's free tier. The main /api/v1/models
// catalogue carries no `cline-free/*` ids, so the tier has to come from here.
// Upstream: open-sse/services/clinepassModels.js (v0.5.91).
const clineFreeTierEndpoint = "https://api.cline.bot/api/v1/ai/cline/recommended-models"

// clineFreeTierModels returns the recommended-models feed's free[] tier, or nil
// on any failure — the tier is additive, so a dead feed must not break the
// catalogue the caller already has.
func clineFreeTierModels(ctx context.Context) []any {
	status, body, err := validateProbeDo(
		ctx, http.MethodGet, clineFreeTierEndpoint,
		map[string]string{"Accept": "application/json"}, nil,
	)
	if err != nil || status != http.StatusOK {
		return nil
	}
	var feed struct {
		Free []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"free"`
	}
	if err := json.Unmarshal(body, &feed); err != nil {
		return nil
	}
	out := make([]any, 0, len(feed.Free))
	for _, m := range feed.Free {
		if strings.TrimSpace(m.ID) == "" {
			continue
		}
		name := m.Name
		if name == "" {
			name = m.ID
		}
		out = append(out, map[string]any{"id": m.ID, "name": name})
	}
	return out
}

// mergeClineFreeTier appends the free-tier entries the catalogue is missing.
// First writer wins on a shared id, so anything the two sources agree on keeps
// the catalogue's own entry.
func mergeClineFreeTier(catalogue, free []any) []any {
	if len(free) == 0 {
		return catalogue
	}
	present := make(map[string]bool, len(catalogue))
	for _, m := range catalogue {
		if mm, ok := m.(map[string]any); ok {
			if id, ok := mm["id"].(string); ok {
				present[id] = true
			}
		}
	}
	for _, m := range free {
		mm, _ := m.(map[string]any)
		id, _ := mm["id"].(string)
		if !present[id] {
			catalogue = append(catalogue, m)
		}
	}
	return catalogue
}
