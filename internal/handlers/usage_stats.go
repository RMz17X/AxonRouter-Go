package handlers

import (
	"axonrouter/proxy/internal/db"
	"axonrouter/proxy/internal/detailstore"
	"axonrouter/proxy/internal/handlerutil"
	"axonrouter/proxy/internal/translator"
	"axonrouter/proxy/internal/usagetracker"
	json "encoding/json/v2"
	"errors"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// usagePeriod is the window /api/usage/stats aggregates over.
type usagePeriod struct {
	// daily reports whether the window is aggregated from usageDaily rows. The
	// two sub-day windows instead scan raw usageHistory, because a daily rollup
	// cannot express "since 14:00 yesterday".
	daily bool
	// days is the usageDaily row limit for a daily window.
	days int
	// since is the usageHistory cutoff for a raw-history window.
	since time.Time
	// shape names the window for the aggregate cache. It is decided here because
	// this is where the difference is actually known: `today` starts at midnight
	// and every poll in that day shares one start, while `24h` and `<n>h` are
	// measured back from now and move on every request. Deriving it later from
	// the instant alone cannot tell those apart.
	shape windowShape
	// unbounded marks the `all` window: it has no predecessor, so a
	// comparison against the period before it cannot be built.
	unbounded bool
}

// allUsageDays bounds an unbounded period. usageDaily holds one row per calendar
// day, so this covers every window this build can have written while keeping a
// query parameter from asking for an unbounded scan.
const allUsageDays = 3650

// resolveUsagePeriod maps the ?period parameter onto a window. The named
// shortcuts cover the dashboard presets; the <n>d and <n>h forms let a client ask
// for a window that is not one of them.
//
// A zero day count means "unbounded", which only the explicit `all` shortcut
// produces: a user-supplied 0 would otherwise silently read as the floor.
func resolveUsagePeriod(raw string, now time.Time) usagePeriod {
	if raw == "" {
		raw = "today"
	}

	switch raw {
	case "today":
		day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
		return usagePeriod{since: day, shape: anchoredShape(day)}
	case "24h":
		return usagePeriod{since: now.Add(-24 * time.Hour), shape: slidingShape(24 * time.Hour)}
	case "all":
		return usagePeriod{daily: true, days: allUsageDays, unbounded: true}
	}

	if n, ok := usagePeriodCount(raw, "d"); ok {
		return usagePeriod{daily: true, days: n}
	}
	if n, ok := usagePeriodCount(raw, "h"); ok {
		span := time.Duration(n) * time.Hour
		return usagePeriod{since: now.Add(-span), shape: slidingShape(span)}
	}

	// Unrecognized input falls back to the 7-day window rather than erroring: the
	// dashboard keeps working against an older gateway that does not know a
	// period, which is the common case when the SPA is newer than the server.
	return usagePeriod{daily: true, days: 7}
}

// usagePeriodCount parses the "<n><unit>" shorthand, accepting only a positive
// count with no sign or decimal part.
func usagePeriodCount(raw, unit string) (int, bool) {
	digits, ok := strings.CutSuffix(raw, unit)
	if !ok || digits == "" {
		return 0, false
	}
	n, err := strconv.Atoi(digits)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

type ProviderUsageItem struct {
	Requests         int     `json:"requests"`
	Errors           int     `json:"errors,omitempty"`
	PromptTokens     int64   `json:"promptTokens"`
	CompletionTokens int64   `json:"completionTokens"`
	CachedTokens     int64   `json:"cachedTokens"`
	Cost             float64 `json:"cost"`
	// LastUsed is the newest request timestamp in the bucket. A daily window
	// cannot fill it (a usageDaily row is keyed by date and carries no time),
	// so the dashboard renders it blank there rather than inventing midnight.
	LastUsed string `json:"lastUsed,omitempty"`
}

type ModelUsageItem struct {
	Requests         int     `json:"requests"`
	PromptTokens     int64   `json:"promptTokens"`
	CompletionTokens int64   `json:"completionTokens"`
	CachedTokens     int64   `json:"cachedTokens"`
	Cost             float64 `json:"cost"`
	RawModel         string  `json:"rawModel"`
	Provider         string  `json:"provider"`
	LastUsed         string  `json:"lastUsed"`
}

type AccountUsageItem struct {
	Requests         int     `json:"requests"`
	PromptTokens     int64   `json:"promptTokens"`
	CompletionTokens int64   `json:"completionTokens"`
	CachedTokens     int64   `json:"cachedTokens"`
	Cost             float64 `json:"cost"`
	RawModel         string  `json:"rawModel"`
	Provider         string  `json:"provider"`
	ConnectionID     string  `json:"connectionId"`
	AccountName      string  `json:"accountName"`
	LastUsed         string  `json:"lastUsed"`
}

type ApiKeyUsageItem struct {
	Requests         int     `json:"requests"`
	PromptTokens     int64   `json:"promptTokens"`
	CompletionTokens int64   `json:"completionTokens"`
	CachedTokens     int64   `json:"cachedTokens"`
	Cost             float64 `json:"cost"`
	RawModel         string  `json:"rawModel"`
	Provider         string  `json:"provider"`
	ApiKeyMasked     string  `json:"apiKeyMasked,omitempty"`
	KeyName          string  `json:"keyName"`
	ApiKeyKey        string  `json:"apiKeyKey"`
	LastUsed         string  `json:"lastUsed"`
}

type EndpointUsageItem struct {
	Requests         int     `json:"requests"`
	PromptTokens     int64   `json:"promptTokens"`
	CompletionTokens int64   `json:"completionTokens"`
	CachedTokens     int64   `json:"cachedTokens"`
	Cost             float64 `json:"cost"`
	Endpoint         string  `json:"endpoint"`
	RawModel         string  `json:"rawModel"`
	Provider         string  `json:"provider"`
	LastUsed         string  `json:"lastUsed"`
}

type UsageStatsResponse struct {
	TotalRequests         int                          `json:"totalRequests"`
	TotalErrors           int                          `json:"totalErrors"`
	SuccessRate           *float64                     `json:"successRate"`
	TotalPromptTokens     int64                        `json:"totalPromptTokens"`
	TotalCompletionTokens int64                        `json:"totalCompletionTokens"`
	TotalCachedTokens     int64                        `json:"totalCachedTokens"`
	TotalCost             float64                      `json:"totalCost"`
	ByProvider            map[string]ProviderUsageItem `json:"byProvider"`
	ByModel               map[string]ModelUsageItem    `json:"byModel"`
	ByAccount             map[string]AccountUsageItem  `json:"byAccount"`
	ByApiKey              map[string]ApiKeyUsageItem   `json:"byApiKey"`
	ByEndpoint            map[string]EndpointUsageItem `json:"byEndpoint"`
	ActiveRequests        []usagetracker.ActiveRequest `json:"activeRequests"`
	RecentRequests        []usagetracker.RecentRequest `json:"recentRequests"`
	ErrorProvider         string                       `json:"errorProvider"`
	Pending               usagetracker.PendingState    `json:"pending"`
	// Last10Minutes is the Request Stream series: per-minute request counts
	// over the last 30 minutes, oldest first, always exactly 30 entries. The
	// name is AxonRouter's field name (its stats payload carries the same
	// series); the window does not follow ?period — the card always shows the
	// last 30 minutes (see last30MinuteBuckets). It is deliberately not part
	// of the SSE StreamPayload: the stats poll refreshes it.
	Last10Minutes []MinuteRequestCount `json:"last10Minutes"`
	// Previous is the aggregate of the period immediately before this one:
	// the same totals and the same breakdown maps, so the dashboard can show
	// a delta without a second request. It is present only when the caller
	// asked for it (?compare=previous), and it is absent for the unbounded
	// `all` period, which has no predecessor.
	Previous *UsagePeriodComparison `json:"previous,omitempty"`
}

// wantsComparison reports whether the caller asked for the previous period's
// aggregate. Only the explicit `previous` value asks for one: an unknown value
// is ignored, so a typo costs the comparison rather than the response.
func wantsComparison(raw string) bool {
	return strings.TrimSpace(raw) == "previous"
}

// MinuteRequestCount is one per-minute bucket of the Request Stream series.
// Timestamp is RFC3339 and minute-aligned (seconds always :00, UTC).
type MinuteRequestCount struct {
	Timestamp string `json:"timestamp"`
	Requests  int    `json:"requests"`
}

// readDailyAccounts reads a daily blob's byAccount map into the response's
// account buckets.
//
// Two key shapes live in the same map. A day folded by the current build keys
// on connection + model + provider (the grain the raw path uses), so an
// account that served two models keeps both buckets. A day folded by an older
// build keys on the connection id alone, and its model and provider are read
// from the entry's own fields — those days are not re-attributed, they keep
// reading as they were written.
func readDailyAccounts(ba map[string]any, connMap, nodeNameMap map[string]string) map[string]AccountUsageItem {
	out := make(map[string]AccountUsageItem)
	for bucketKey, aVal := range ba {
		am, ok := aVal.(map[string]any)
		if !ok {
			continue
		}
		connID, keyModel, keyProvider := db.SplitDailyAccountKey(bucketKey)
		rawModel, _ := am["rawModel"].(string)
		prov, _ := am["provider"].(string)
		if rawModel == "" {
			rawModel = keyModel
		}
		if prov == "" {
			prov = keyProvider
		}
		if stored, ok := am["connectionId"].(string); ok && stored != "" {
			connID = stored
		}
		accName := connMap[connID]
		if accName == "" {
			if len(connID) > 8 {
				accName = "Account " + connID[:8] + "..."
			} else {
				accName = "Account " + connID
			}
		}
		accountKey := rawModel + " (" + prov + " - " + accName + ")"
		displayName := prov
		if dn, ok := nodeNameMap[prov]; ok && dn != "" {
			displayName = dn
		}

		cur := out[accountKey]
		cur.RawModel = rawModel
		cur.Provider = displayName
		cur.ConnectionID = connID
		cur.AccountName = accName
		cur.Requests += getMapInt(am, "requests")
		cur.PromptTokens += getMapInt64(am, "promptTokens")
		cur.CompletionTokens += getMapInt64(am, "completionTokens")
		cur.CachedTokens += getMapInt64(am, "cachedTokens")
		cur.Cost += getMapFloat(am, "cost")
		out[accountKey] = cur
	}
	return out
}

// applyDailyRows folds daily rollup rows into a response.
//
// It is the daily half of the usage aggregation, shared by the current window
// and by the comparison window, so both report the same numbers one period
// apart. Only the breakdowns the caller asked for are materialised (see
// usageStatsViews); byProvider is always folded because the totals are summed
// from it.
func applyDailyRows(
	resp *UsageStatsResponse,
	rows []string,
	views usageStatsViews,
	nodeNameMap, connMap, keyNames map[string]string,
	resolveConnMap func([]string),
) {
	for _, rowJSON := range rows {
		var dayData map[string]any
		if err := json.Unmarshal([]byte(rowJSON), &dayData); err != nil {
			continue
		}

		// The day's own error total. Sub-day windows overlay the
		// ledger's error count instead; a daily window's start is
		// zero, so that overlay never runs here and every daily
		// window used to report totalErrors 0 (and a 100% success
		// rate) no matter how many errors the rollup recorded.
		resp.TotalErrors += getMapInt(dayData, "errors")

		// byProvider
		if bp, ok := dayData["byProvider"].(map[string]any); ok {
			for prov, pVal := range bp {
				if pm, ok := pVal.(map[string]any); ok {
					cur := resp.ByProvider[prov]
					// The rollup's per-provider "requests" counts
					// success AND error folds (mergeDailyUsageError
					// increments it too); normalize to successes so
					// the shared totals stay successes + errors on
					// both the raw and daily paths.
					cur.Requests += getMapInt(pm, "requests") - getMapInt(pm, "errors")
					cur.Errors += getMapInt(pm, "errors")
					cur.PromptTokens += getMapInt64(pm, "promptTokens")
					cur.CompletionTokens += getMapInt64(pm, "completionTokens")
					cur.CachedTokens += getMapInt64(pm, "cachedTokens")
					cur.Cost += getMapFloat(pm, "cost")
					resp.ByProvider[prov] = cur
				}
			}
		}

		// byModel
		if bm, ok := dayData["byModel"].(map[string]any); ok && views.model {
			for mk, mVal := range bm {
				if mm, ok := mVal.(map[string]any); ok {
					rawModel, _ := mm["rawModel"].(string)
					prov, _ := mm["provider"].(string)
					if rawModel == "" {
						parts := strings.Split(mk, "|")
						rawModel = parts[0]
						if len(parts) > 1 && prov == "" {
							prov = parts[1]
						}
					}
					statsKey := rawModel
					if prov != "" {
						statsKey = rawModel + " (" + prov + ")"
					}
					displayName := prov
					if dn, ok := nodeNameMap[prov]; ok && dn != "" {
						displayName = dn
					}

					cur := resp.ByModel[statsKey]
					cur.RawModel = rawModel
					cur.Provider = displayName
					cur.Requests += getMapInt(mm, "requests") - getMapInt(mm, "errors")
					cur.PromptTokens += getMapInt64(mm, "promptTokens")
					cur.CompletionTokens += getMapInt64(mm, "completionTokens")
					cur.CachedTokens += getMapInt64(mm, "cachedTokens")
					cur.Cost += getMapFloat(mm, "cost")
					resp.ByModel[statsKey] = cur
				}
			}
		}

		// byAccount. The bucket key carries the connection id and, for
		// days folded by the current build, the model and provider
		// the account served them on — the same grain the raw path
		// uses, so an account that serves two models keeps both
		// instead of the first one winning the whole day. A day
		// folded by an older build keys on the connection id alone;
		// its model and provider are read from the entry itself.
		if ba, ok := dayData["byAccount"].(map[string]any); ok && views.account {
			var acctIDs []string
			for bucketKey, aVal := range ba {
				if am, ok := aVal.(map[string]any); ok {
					connID, _, _ := db.SplitDailyAccountKey(bucketKey)
					if stored, ok := am["connectionId"].(string); ok && stored != "" {
						connID = stored
					}
					if connID != "" {
						acctIDs = append(acctIDs, connID)
					}
				}
			}
			resolveConnMap(acctIDs)
			for key, item := range readDailyAccounts(ba, connMap, nodeNameMap) {
				resp.ByAccount[key] = item
			}
		}

		// byApiKey. The daily payload carries no per-request timestamp
		// (the date is the row key), so LastUsed stays empty here — same
		// as the other daily branches. The stored key is the CALLER's
		// AxonRouter key: days folded by an older build carry the
		// upstream credential there and cannot be re-attributed, and
		// they keep reading as they were written.
		if bak, ok := dayData["byApiKey"].(map[string]any); ok && views.apiKey {
			for _, kVal := range bak {
				km, ok := kVal.(map[string]any)
				if !ok {
					continue
				}
				rawModel, _ := km["rawModel"].(string)
				prov, _ := km["provider"].(string)
				apiKey, _ := km["apiKey"].(string)
				displayName := prov
				if dn, ok := nodeNameMap[prov]; ok && dn != "" {
					displayName = dn
				}
				foldAPIKeyUsage(
					resp, keyNames,
					apiKey, rawModel, prov, displayName, "",
					getMapInt(km, "requests"),
					getMapInt64(km, "promptTokens"),
					getMapInt64(km, "completionTokens"),
					getMapInt64(km, "cachedTokens"),
					getMapFloat(km, "cost"),
				)
			}
		}

		// byEndpoint
		if be, ok := dayData["byEndpoint"].(map[string]any); ok && views.endpoint {
			for epKey, eVal := range be {
				if em, ok := eVal.(map[string]any); ok {
					endpoint, _ := em["endpoint"].(string)
					rawModel, _ := em["rawModel"].(string)
					prov, _ := em["provider"].(string)
					if endpoint == "" {
						parts := strings.Split(epKey, "|")
						endpoint = parts[0]
						if len(parts) > 1 && rawModel == "" {
							rawModel = parts[1]
						}
						if len(parts) > 2 && prov == "" {
							prov = parts[2]
						}
					}
					displayName := prov
					if dn, ok := nodeNameMap[prov]; ok && dn != "" {
						displayName = dn
					}

					cur := resp.ByEndpoint[epKey]
					cur.Endpoint = endpoint
					cur.RawModel = rawModel
					cur.Provider = displayName
					cur.Requests += getMapInt(em, "requests")
					cur.PromptTokens += getMapInt64(em, "promptTokens")
					cur.CompletionTokens += getMapInt64(em, "completionTokens")
					cur.CachedTokens += getMapInt64(em, "cachedTokens")
					cur.Cost += getMapFloat(em, "cost")
					resp.ByEndpoint[epKey] = cur
				}
			}
		}
	}
}

// foldAPIKeyUsage folds one request into the byApiKey bucket. The bucket is
// keyed by the stored key value, not by a freshly derived display mask: every
// key an instance mints shares the same prefix, so a re-derived mask collapsed
// a whole team key set into a single row and attributed one key's usage to
// another (upstream v0.5.91, same class of fix).
func foldAPIKeyUsage(
	target *UsageStatsResponse,
	keyNames map[string]string,
	apiKey, rawModel, provider, providerDisplay, timestamp string,
	requests int, promptTok, complTok, cachedTok int64, cost float64,
) {
	trimmed := strings.TrimSpace(apiKey)
	if trimmed == "" || trimmed == "***" {
		apiKey = "local-no-key"
		trimmed = "local-no-key"
	}
	bucketKey := apiKey + "|" + rawModel + "|" + provider
	cur := target.ByApiKey[bucketKey]
	cur.RawModel = rawModel
	cur.Provider = providerDisplay
	masked := maskAPIKeyForStats(apiKey)
	if masked == "" {
		masked = "local-no-key"
	}
	cur.ApiKeyMasked = masked
	cur.ApiKeyKey = masked
	switch {
	case keyNames[trimmed] != "":
		cur.KeyName = keyNames[trimmed]
	case keyNames[apiKey] != "":
		cur.KeyName = keyNames[apiKey]
	case trimmed == "local-no-key":
		cur.KeyName = "Local (No Key)"
	default:
		if masked != "local-no-key" {
			cur.KeyName = masked
		} else {
			cur.KeyName = "Local (No Key)"
		}
	}
	cur.Requests += requests
	cur.PromptTokens += promptTok
	cur.CompletionTokens += complTok
	cur.CachedTokens += cachedTok
	cur.Cost += cost
	if timestamp > cur.LastUsed {
		cur.LastUsed = timestamp
	}
	target.ByApiKey[bucketKey] = cur
}

// finalizeTotals derives the headline totals from the provider buckets.
//
// Bucket Requests are successes on both paths: usageHistory holds no failure
// rows at all, and the daily fold normalizes the rollup's success+error
// "requests" down by its errors. The headline total is therefore successes +
// errors, with TotalErrors counting failed REQUESTS.
func finalizeTotals(resp *UsageStatsResponse) {
	successfulRequests := 0
	for _, p := range resp.ByProvider {
		successfulRequests += p.Requests
		resp.TotalPromptTokens += p.PromptTokens
		resp.TotalCompletionTokens += p.CompletionTokens
		resp.TotalCachedTokens += p.CachedTokens
		resp.TotalCost += p.Cost
	}
	resp.TotalRequests = successfulRequests + resp.TotalErrors
	if resp.TotalRequests > 0 {
		rate := math.Round(float64(successfulRequests)/float64(resp.TotalRequests)*1000) / 10
		resp.SuccessRate = &rate
	}
}

// HandleUsageStats aggregates usage over the window named by ?period. Besides the
// dashboard presets ("today", "24h", "7d", "30d", "60d", "all") it accepts any
// <n>d or <n>h window, so the selector is not limited to a fixed set.
// maskAPIKeyForStats masks an API key for usage stats display and grouping.
// Keys <= 12 characters mask to firstChar + "***" to prevent leaking the raw
// key in apiKeyMasked, keyName, and apiKeyKey (upstream usageRepo.js parity).
func maskAPIKeyForStats(key string) string {
	trimmed := strings.TrimSpace(key)
	if trimmed == "" || trimmed == "local-no-key" || trimmed == "***" {
		return ""
	}
	if handlerutil.RuneCount(trimmed) <= 12 {
		return handlerutil.RunePrefix(trimmed, 1) + "***"
	}
	return handlerutil.MaskAPIKey(trimmed)
}

// usageStatsViews names the breakdowns a caller wants built. The Overview's
// breakdown table renders exactly one at a time (model, provider, account, API
// key or endpoint), but the handler used to build all five on every read: on a
// ledger with 411 models the payload measured 415 KB, and the dashboard polls
// it every five seconds — 29 MB a minute of mostly-unrendered JSON.
//
// A caller that omits ?views= still gets every breakdown, so nothing that
// exists today changes shape. The dashboard asks for the one it draws plus
// byProvider, which the totals are summed from.
type usageStatsViews struct {
	provider bool
	model    bool
	account  bool
	apiKey   bool
	endpoint bool
}

// allUsageStatsViews is the default: no ?views= parameter means "everything".
var allUsageStatsViews = usageStatsViews{provider: true, model: true, account: true, apiKey: true, endpoint: true}

// parseUsageStatsViews reads the comma-separated ?views= list. An empty value
// keeps the default. Unknown names are ignored rather than rejected: the
// endpoint is a display feed, and a typo should cost a missing table, not a
// failed read. byProvider is always built because the totals are summed from
// it, so asking for it is redundant but harmless.
func parseUsageStatsViews(raw string) usageStatsViews {
	if strings.TrimSpace(raw) == "" {
		return allUsageStatsViews
	}
	var v usageStatsViews
	v.provider = true
	for _, name := range strings.Split(raw, ",") {
		switch strings.TrimSpace(name) {
		case "none":
			// Totals only. The dashboard's five-second poll uses this: the
			// KPI row and the live pulse read totals, activeRequests and
			// recentRequests, and none of the four per-model maps — which are
			// 98% of a 415 KB payload at 411 models. The breakdown table is
			// refreshed on its own, slower schedule.
			return usageStatsViews{provider: true}
		case "model":
			v.model = true
		case "account":
			v.account = true
		case "apiKey":
			v.apiKey = true
		case "endpoint":
			v.endpoint = true
		}
	}
	return v
}

// writeDashboardError writes Axon's flat dashboard error shape
// ({error: message}); the nested engine envelope that
// handlerutil.WriteJSONError emits is the /v1 shape (batch 9, G1).
func writeDashboardError(w http.ResponseWriter, status int, message string) {
	handlerutil.WriteJSON(w, status, map[string]any{"error": message})
}

func HandleUsageStats(repo *db.Repo) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		now := time.Now()
		window := resolveUsagePeriod(r.URL.Query().Get("period"), now)
		views := parseUsageStatsViews(r.URL.Query().Get("views"))

		tracker := usagetracker.GetTracker()
		activeState := tracker.GetActiveState(repo)

		resp := UsageStatsResponse{
			ByProvider:     make(map[string]ProviderUsageItem),
			ByModel:        make(map[string]ModelUsageItem),
			ByAccount:      make(map[string]AccountUsageItem),
			ByApiKey:       make(map[string]ApiKeyUsageItem),
			ByEndpoint:     make(map[string]EndpointUsageItem),
			ActiveRequests: activeState.ActiveRequests,
			Pending:        activeState.Pending,
			ErrorProvider:  activeState.ErrorProvider,
		}

		// Connection names are resolved on-demand for accounts present in the result,
		// avoiding loading 170k rows on every stats request.
		connMap := make(map[string]string)
		resolveConnMap := func(ids []string) {
			if len(ids) == 0 || repo == nil {
				return
			}
			var missing []string
			for _, id := range ids {
				if id != "" && connMap[id] == "" {
					missing = append(missing, id)
				}
			}
			if len(missing) > 0 {
				if m, err := repo.GetConnectionNames(r.Context(), missing); err == nil {
					for k, v := range m {
						connMap[k] = v
					}
				}
			}
		}

		// Load provider nodes for custom reverse-proxy display names
		nodeNameMap := make(map[string]string)
		if nodes, err := repo.GetProviderNodes(); err == nil {
			for _, n := range nodes {
				if n.ID != "" && n.Name != nil && *n.Name != "" {
					nodeNameMap[n.ID] = *n.Name
				}
			}
		}

		// Friendly names for the API-key breakdown. The stored value is not
		// uniform across the shared database: rows this build writes keep only
		// the masked key, while rows the Next.js dashboard wrote keep the full
		// one. Index both forms so a stored row resolves either way.
		//
		// The breakdown groups on the CALLER's key (usageHistory.clientKey),
		// so the names resolved here are the gateway's own keys — the ones the
		// dashboard lists under its API keys page.
		//
		// The ledger stores the caller key in handlerutil.MaskAPIKey's form
		// (8-char head, "***", 4-char tail), while maskAPIKeyForStats derives a
		// slightly different mask for short keys. Both spellings are indexed,
		// so a stored row resolves to its key's name either way.
		keyNames := make(map[string]string)
		if keys, err := repo.GetApiKeys(); err == nil {
			for _, k := range keys {
				if k.Name == nil || *k.Name == "" {
					continue
				}
				trimmed := strings.TrimSpace(k.Key)
				if trimmed != "" {
					keyNames[trimmed] = *k.Name
					if m := maskAPIKeyForStats(trimmed); m != "" {
						keyNames[m] = *k.Name
					}
					if m := handlerutil.MaskAPIKey(trimmed); m != "" {
						keyNames[m] = *k.Name
					}
				}
				keyNames[k.Key] = *k.Name
				if m := maskAPIKeyForStats(k.Key); m != "" {
					keyNames[m] = *k.Name
				}
				if m := handlerutil.MaskAPIKey(k.Key); m != "" {
					keyNames[m] = *k.Name
				}
			}
		}

		// addAPIKeyUsage folds one request into the byApiKey bucket. The bucket is
		// keyed by the stored key value, not by a freshly derived display mask:
		// every key an instance mints shares the same prefix, so a re-derived
		// mask collapsed a whole team key set into a single row and attributed
		// one key's usage to another (upstream v0.5.91, same class of fix).
		if window.daily {
			dailyRows, err := repo.GetUsageDailyRecent(window.days)
			if err != nil {
				writeDashboardError(w, http.StatusInternalServerError, "Failed to fetch usage stats")
				return
			}
			applyDailyRows(&resp, dailyRows, views, nodeNameMap, connMap, keyNames, resolveConnMap)
		} else {
			// Sub-day windows read raw history: a daily rollup cannot express
			// "since 14:00 yesterday".
			//
			// The fold is served from usageWindowCache, which builds a window's
			// aggregate once and then advances it from a delta. The first read
			// costs what the handler always cost; every poll after it reads only
			// the rows written since the previous poll.
			agg, err := rawWindows.getRawWindow(repo, window)
			if err != nil {
				writeDashboardError(w, http.StatusInternalServerError, "Failed to fetch usage stats")
				return
			}
			if views.account && agg != nil {
				var acctIDs []string
				for _, meta := range agg.accountMeta {
					acctIDs = append(acctIDs, meta.connectionID)
				}
				resolveConnMap(acctIDs)
			}
			applyRawAggregate(&resp, agg, nodeNameMap, connMap, keyNames, views)
			if !window.since.IsZero() {
				cutoff := window.since.UTC().Format("2006-01-02T15:04:05.000Z")
				if errCount, err := detailstore.ErrorCountSince(cutoff); err == nil {
					resp.TotalErrors = errCount
				}
				// Per-provider errors at the same request grain, merged
				// into buckets the window already has: without them the
				// breakdown showed every provider at a fake 100% in
				// sub-day windows while the headline rate said otherwise.
				if byProv, err := detailstore.ErrorCountByProviderSince(cutoff); err == nil {
					for prov, n := range byProv {
						if cur, ok := resp.ByProvider[prov]; ok {
							cur.Errors += n
							resp.ByProvider[prov] = cur
						}
					}
				}
			}
		}

		// Topology presence reads ByProvider.LastUsed, but no period window
		// can be trusted to carry it: daily windows aggregate usageDaily
		// rows, which hold no per-request time, so their LastUsed stays
		// empty, and "today" starts at midnight. Overlay the newest request
		// inside the topology retention window (10 minutes — the presence
		// rule in AnalyticsView) from raw history, so a provider active
		// moments ago reports that activity whatever period is selected.
		// Only providers the selected window already aggregated are raised;
		// an entry is never created here, so period totals and breakdown
		// rows are unchanged.
		{
			retentionCutoff := now.Add(-10 * time.Minute).UTC().Format("2006-01-02T15:04:05.000Z")
			if recent, err := repo.GetUsageGroupByProviderSince(retentionCutoff); err == nil {
				for _, row := range recent {
					cur, ok := resp.ByProvider[row.Provider]
					if ok && row.LastUsed > cur.LastUsed {
						cur.LastUsed = row.LastUsed
						resp.ByProvider[row.Provider] = cur
					}
				}
			}
		}

		// Calculate total aggregates from byProvider. Bucket Requests are
		// successes on both paths: usageHistory holds no failure rows at
		// all, and the daily fold above normalizes the rollup's
		// success+error "requests" down by its errors. The headline
		// total is therefore successes + errors, with TotalErrors
		// counting failed REQUESTS (see GetRequestDetailsErrorCountSince
		// for the raw path and the daily fold for rollups).
		finalizeTotals(&resp)

		// ?compare=previous adds the aggregate of the period immediately
		// before this one. The payload gains one optional object; a caller
		// that does not ask for it gets exactly the response it always got.
		if wantsComparison(r.URL.Query().Get("compare")) {
			previous, err := buildComparison(repo, window, now, views, nodeNameMap, connMap, keyNames, resolveConnMap)
			if err != nil {
				writeDashboardError(w, http.StatusInternalServerError, "Failed to fetch usage stats")
				return
			}
			resp.Previous = previous
		}

		// Build recent requests list (20 deduped from usageHistory)
		recentHistory, err := repo.GetRecentUsageHistory(60)
		if err != nil {
			writeDashboardError(w, http.StatusInternalServerError, "Failed to fetch usage stats")
			return
		}
		var dedupedRecent []usagetracker.RecentRequest
		seen := make(map[string]bool)
		for _, rh := range recentHistory {
			promptTok, complTok := translator.ResolveTokensCounts([]byte(rh.Tokens), rh.PromptTokens, rh.CompletionTokens)
			status := "ok"
			if rh.Status != "success" && rh.Status != "ok" && rh.Status != "" {
				status = rh.Status
			}
			if promptTok == 0 && complTok == 0 && status == "ok" {
				continue
			}
			min := ""
			if len(rh.Timestamp) >= 16 {
				min = rh.Timestamp[:16]
			}
			k := rh.Model + "|" + rh.Provider + "|" + strconv.FormatInt(promptTok, 10) + "|" + strconv.FormatInt(complTok, 10) + "|" + status + "|" + min
			if seen[k] {
				continue
			}
			seen[k] = true

			cachedTok := int(translator.CachedTokensFromJSON([]byte(rh.Tokens)))

			// Account mirrors newDetailListItem's resolution for the same
			// request: a history row carries no stored account label, so the
			// chain lands on the connection id, or "Default" for a direct
			// request. APIKey passes through the same mask the byApiKey
			// breakdown derives, so a row the Next.js dashboard stored with a
			// full key never reaches the wire unmasked.
			account := rh.ConnectionID
			if account == "" {
				account = "Default"
			}
			dedupedRecent = append(dedupedRecent, usagetracker.RecentRequest{
				Timestamp:        rh.Timestamp,
				Model:            rh.Model,
				Provider:         rh.Provider,
				PromptTokens:     int(promptTok),
				CompletionTokens: int(complTok),
				Tokens:           int(promptTok + complTok),
				CachedTokens:     cachedTok,
				Status:           status,
				Endpoint:         rh.Endpoint,
				APIKey:           maskAPIKeyForStats(rh.APIKey),
				Account:          account,
			})
			if len(dedupedRecent) >= 20 {
				break
			}
		}
		resp.RecentRequests = dedupedRecent

		last10, err := last30MinuteBuckets(repo, now)
		if err != nil {
			writeDashboardError(w, http.StatusInternalServerError, "Failed to fetch usage stats")
			return
		}
		resp.Last10Minutes = last10

		handlerutil.WriteJSON(w, http.StatusOK, resp)
	}
}

// requestStreamBuckets is the number of per-minute buckets in the Request
// Stream series: the last 30 minutes, one bucket per minute.
const requestStreamBuckets = 30

// last30MinuteBuckets folds usageHistory timestamps into exactly
// requestStreamBuckets per-minute counts ending at the current minute,
// oldest first, zero-filling minutes with no requests. The window is fixed —
// it does not follow the stats ?period, matching AxonRouter, whose Request
// Stream card always reads the last 30 minutes. Bucketing parses each stored
// timestamp (the usage_chart.go pattern) rather than slicing the string, so
// rows written with a UTC offset still land in their UTC minute.
func last30MinuteBuckets(repo *db.Repo, now time.Time) ([]MinuteRequestCount, error) {
	end := now.UTC().Truncate(time.Minute)
	start := end.Add(-(requestStreamBuckets - 1) * time.Minute)

	buckets := make([]MinuteRequestCount, requestStreamBuckets)
	for i := range buckets {
		buckets[i].Timestamp = start.Add(time.Duration(i) * time.Minute).Format(time.RFC3339)
	}

	stamps, err := repo.GetUsageHistoryTimestampsSince(start.Format("2006-01-02T15:04:05.000Z"))
	if err != nil {
		return nil, err
	}
	for _, raw := range stamps {
		ts, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			continue
		}
		idx := int(ts.UTC().Truncate(time.Minute).Sub(start) / time.Minute)
		if idx >= 0 && idx < requestStreamBuckets {
			buckets[idx].Requests++
		}
	}
	return buckets, nil
}

// detailListItem is one collapsed Details-tab row.
type detailListItem struct {
	ID            string           `json:"id"`
	Timestamp     string           `json:"timestamp"`
	Provider      string           `json:"provider"`
	Model         string           `json:"model"`
	ConnectionID  string           `json:"connectionId,omitempty"`
	Status        string           `json:"status"`
	Latency       map[string]int64 `json:"latency"`
	Tokens        map[string]any   `json:"tokens"`
	Account       string           `json:"account,omitempty"`
	Cost          float64          `json:"cost,omitempty"`
	Combo         string           `json:"combo,omitempty"`
	Protocol      string           `json:"protocol,omitempty"`
	LoopWarning   string           `json:"loopWarning,omitempty"`
	Proxy         string           `json:"proxy"`
	IsStream      bool             `json:"isStream"`
	APIKeyName    string           `json:"apiKeyName,omitempty"`
	ClientAPIKey  string           `json:"clientApiKey,omitempty"`
	ClientIP      string           `json:"clientIp,omitempty"`
	SmartDecision any              `json:"smartDecision,omitempty"`
}

// HandleRequestDetails returns paged request detail objects for the Details tab.
//
// Only the values the table renders travel in the list. The request messages and
// response body stay in the database until /api/usage/request-detail/{id} is
// called for the row a user opens, which turns a 400 KB page into a 4 KB one.
func HandleRequestDetails(repo *db.Repo) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		limit := 50
		offset := 0
		if lStr := r.URL.Query().Get("limit"); lStr != "" {
			if parsed, err := strconv.Atoi(lStr); err == nil && parsed > 0 && parsed <= 100 {
				limit = parsed
			}
		}
		if oStr := r.URL.Query().Get("offset"); oStr != "" {
			if parsed, err := strconv.Atoi(oStr); err == nil && parsed >= 0 {
				offset = parsed
			}
		}

		rows, total, err := detailstore.Page(limit, offset, detailsSince(r.URL.Query().Get("period"), time.Now()))
		if err != nil {
			writeDashboardError(w, http.StatusInternalServerError, "Failed to fetch request details")
			return
		}

		details := make([]detailListItem, 0, len(rows))
		for _, row := range rows {
			details = append(details, newDetailListItem(row))
		}

		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"details": details,
			"total":   total,
			"limit":   limit,
			"offset":  offset,
		})
	}
}

// detailsSince turns ?period into the timestamp floor for the request-details
// table. An empty result means unbounded: an absent parameter and `all` read the
// whole table, while `today`, `24h`, `<n>h` and `<n>d` each start where
// resolveUsagePeriod says — the same resolver /api/usage/stats uses, so the two
// sections cannot disagree about what "last 7 days" means.
func detailsSince(raw string, now time.Time) string {
	if raw == "" || raw == "all" {
		return ""
	}
	window := resolveUsagePeriod(raw, now)
	if !window.since.IsZero() {
		return window.since.UTC().Format(time.RFC3339)
	}
	if window.days > 0 {
		return now.AddDate(0, 0, -window.days).UTC().Format(time.RFC3339)
	}
	return ""
}

// newDetailListItem maps a collapsed row onto the wire shape, running the same
// cached_tokens normalization the full-payload path applied, so a row reads the
// same before and after the collapse.
func newDetailListItem(row db.RequestDetailListRow) detailListItem {
	tokens := map[string]any{}
	if row.TokensJSON != "" {
		if err := json.Unmarshal([]byte(row.TokensJSON), &tokens); err != nil {
			tokens = map[string]any{}
		}
	}
	if rawTokens, err := json.Marshal(tokens); err == nil {
		tokens["cached_tokens"] = float64(translator.CachedTokensFromJSON(rawTokens))
	}
	var smartDecision any
	if row.SmartDecisionJSON != "" {
		var parsed map[string]any
		if err := json.Unmarshal([]byte(row.SmartDecisionJSON), &parsed); err == nil {
			smartDecision = parsed
		}
	}
	account := row.Account
	if account == "" {
		if row.ConnectionID != "" {
			account = row.ConnectionID
		} else {
			account = "Default"
		}
	}
	protocol := row.Protocol
	if protocol == "" {
		protocol = "OpenAI-Chat"
	}
	proxy := row.Proxy
	if proxy == "" {
		proxy = "direct"
	}
	return detailListItem{
		ID:            row.ID,
		Timestamp:     row.Timestamp,
		Provider:      row.Provider,
		Model:         row.Model,
		ConnectionID:  row.ConnectionID,
		Status:        row.Status,
		Latency:       map[string]int64{"ttft": row.LatencyTTFT, "total": row.LatencyTotal},
		Tokens:        tokens,
		Account:       account,
		Cost:          row.Cost,
		Combo:         row.Combo,
		Protocol:      protocol,
		LoopWarning:   row.LoopWarning,
		Proxy:         proxy,
		IsStream:      row.IsStream,
		APIKeyName:    row.APIKeyName,
		ClientAPIKey:  row.ClientAPIKey,
		ClientIP:      row.ClientIP,
		SmartDecision: smartDecision,
	}
}

// HandleRequestDetail serves the full stored payload for one request: the
// request messages and the response body the list deliberately omits.
func HandleRequestDetail(repo *db.Repo) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// chi keys a request id by the raw path segment, so a model id that
		// contains a "/" arrives still percent-encoded ("<millis>-<model>" is
		// the requestDetails primary key, and slashed custom model ids are
		// valid since #584). Unescape before the repository read, or the
		// lookup misses a row that exists and the payload modal breaks for
		// every such request.
		id, err := url.PathUnescape(r.PathValue("id"))
		if err != nil {
			writeDashboardError(w, http.StatusBadRequest, "invalid request id")
			return
		}
		raw, err := detailstore.ByID(id)
		if err != nil {
			// A detail that was never recorded, or has since been pruned by
			// retention, is a 404 rather than a server fault.
			if errors.Is(err, detailstore.ErrNotFound) {
				writeDashboardError(w, http.StatusNotFound, "Request detail not found")
				return
			}
			writeDashboardError(w, http.StatusInternalServerError, "Failed to fetch request details")
			return
		}

		var item map[string]any
		if err := json.Unmarshal([]byte(raw), &item); err != nil {
			writeDashboardError(w, http.StatusInternalServerError, "stored request detail is unreadable")
			return
		}
		if tokens, ok := item["tokens"].(map[string]any); ok {
			if rawTokens, marshalErr := json.Marshal(tokens); marshalErr == nil {
				tokens["cached_tokens"] = float64(translator.CachedTokensFromJSON(rawTokens))
			}
		}

		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"detail": item})
	}
}

// Helper functions for map extraction
func getMapInt(m map[string]any, key string) int {
	if v, ok := m[key]; ok {
		switch n := v.(type) {
		case float64:
			return int(n)
		case int:
			return n
		}
	}
	return 0
}

func getMapInt64(m map[string]any, key string) int64 {
	if v, ok := m[key]; ok {
		switch n := v.(type) {
		case float64:
			return int64(n)
		case int64:
			return n
		case int:
			return int64(n)
		}
	}
	return 0
}

func getMapFloat(m map[string]any, key string) float64 {
	if v, ok := m[key]; ok {
		switch n := v.(type) {
		case float64:
			return n
		case int:
			return float64(n)
		}
	}
	return 0
}
