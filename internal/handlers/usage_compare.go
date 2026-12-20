package handlers

import (
	"sync"
	"time"

	"axonrouter/proxy/internal/db"
	"axonrouter/proxy/internal/detailstore"
)

// UsagePeriodComparison is the aggregate of the period immediately before the
// one the response describes: the same totals and the same breakdown maps, so
// the dashboard can show a delta without a second request.
//
// It is present only when the caller asked for it (?compare=previous). Every
// other caller gets the response it always got.
type UsagePeriodComparison struct {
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
}

// comparisonWindow is the window a comparison aggregates over: the current
// window's length, immediately before it.
type comparisonWindow struct {
	// daily reports the window is folded from usageDaily rows rather than
	// from raw history.
	daily bool
	// days is the number of daily rows the window covers.
	days int
	// since and until bound a raw-history window. The window owns
	// [since, until): its first instant belongs to it and its last does not.
	// The current window uses the same convention — its own start is
	// inclusive — so the two periods tile the timeline without sharing an
	// instant, and a delta is a difference between two disjoint spans.
	since time.Time
	until time.Time
	// key names the window in the comparison cache.
	key string
}

// ledgerBounds renders a half-open window as the (since, until] bounds the
// ledger's range read takes.
//
// The ledger's timestamps have a one-second resolution, so a window that owns
// [A, B) is exactly the rows with A <= timestamp < B. The range read is
// (since, until], so the bounds move one second down: (A-1s, B-1s] holds
// the same rows, and no row is counted twice or dropped at either edge.
func ledgerBounds(since, until time.Time) (string, string) {
	return since.Add(-time.Second).UTC().Format(time.RFC3339),
		until.Add(-time.Second).UTC().Format(time.RFC3339)
}

// comparisonWindowFor derives the comparison window from the current one.
//
// `today` compares against yesterday's same elapsed span (midnight-to-now
// shifted back a day), a sliding <n>h window against the <n>h before it, and
// an <n>d window against the <n> daily rows before the current ones. The
// unbounded `all` window has no predecessor, so it returns false and the
// response carries no comparison.
func comparisonWindowFor(window usagePeriod, now time.Time) (comparisonWindow, bool) {
	if window.daily {
		if window.unbounded || window.days <= 0 || window.days >= allUsageDays {
			return comparisonWindow{}, false
		}
		return comparisonWindow{daily: true, days: window.days}, true
	}
	if window.since.IsZero() {
		return comparisonWindow{}, false
	}

	if window.shape.anchoredStart != "" {
		// `today`: the same elapsed span, one day earlier. The current
		// window owns [midnight, now), so the comparison owns
		// [yesterday midnight, now-24h) — the same elapsed span of the day
		// before, and a span that ends before the current one begins.
		start := window.since.Add(-24 * time.Hour)
		return comparisonWindow{
			since: start,
			until: now.Add(-24 * time.Hour),
			key:   "previous-anchored:" + start.UTC().Format(time.RFC3339),
		}, true
	}

	width := window.shape.width
	if width <= 0 {
		return comparisonWindow{}, false
	}
	// A sliding window owns [now-width, now), so the comparison owns
	// [now-2*width, now-width): the equally long span right before it.
	return comparisonWindow{
		since: now.Add(-2 * width),
		until: now.Add(-width),
		key:   "previous-sliding:" + width.String(),
	}, true
}

// comparisonWindowCache caches the fold of a window bounded at BOTH ends.
//
// The sliding cache (usageWindowCache) folds [cutoff, now) and advances it
// from a delta. A comparison window is bounded on the right as well, so its
// rows enter at the back as the window slides forward and leave at the front.
// The same two primitives do the work: foldRow for the rows that entered and
// subtractOutOfWindow for the rows that aged out.
//
// The cache is keyed by the window's shape, not by its bounds, so a poll that
// arrives seconds later advances the entry instead of re-reading the window.
// A window that no longer overlaps the cached one (a long gap between polls)
// or that moved backwards (a clock change) is rebuilt rather than advanced.
type comparisonWindowCache struct {
	mu      sync.Mutex
	entries map[string]*comparisonWindowEntry
}

// comparisonWindowEntry is one cached comparison window.
type comparisonWindowEntry struct {
	agg *rawAggregate
	// start and until are the window's bounds at the time of the last fold:
	// the window owns [start, until).
	start time.Time
	until time.Time
	// watermark is the newest timestamp in usageHistory at the time of the
	// last fold. It is the same backwards-movement signal the sliding cache
	// watches: a watermark that moved backwards means the history was
	// truncated, restored or replaced, so the cached totals may describe rows
	// that no longer exist.
	watermark string
	fetchedAt time.Time
}

var comparisonWindows comparisonWindowCache

// get returns a snapshot of the fold for the window [since, until).
func (c *comparisonWindowCache) get(repo *db.Repo, key string, window comparisonWindow, now time.Time) (*rawAggregate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.entries == nil {
		c.entries = make(map[string]*comparisonWindowEntry)
	}
	// The cache is bounded like the sliding one: a bespoke client may ask
	// for many window widths, and the working set is tiny, so the entries
	// are dropped wholesale at the cap rather than evicted one by one.
	if len(c.entries) >= usageCacheMaxEntries {
		c.entries = make(map[string]*comparisonWindowEntry)
	}

	entry, ok := c.entries[key]
	if !ok || now.Sub(entry.fetchedAt) > usageCacheTTL || !comparableWindow(entry, window.since, window.until) {
		return c.rebuild(repo, key, window.since, window.until, now)
	}

	// The newest row in the whole table moved backwards, which no append-only
	// writer produces: the history was truncated, restored or replaced, so the
	// cached fold may describe rows that no longer exist. The same signal the
	// sliding cache watches, watched here for the same reason.
	watermark, err := repo.GetUsageHistoryWatermark()
	if err != nil {
		return nil, err
	}
	if watermark < entry.watermark {
		return c.rebuild(repo, key, window.since, window.until, now)
	}

	// The window slid forward: the rows that aged out of the front leave, and
	// the rows that entered at the back arrive.
	if window.since.After(entry.start) {
		from, to := ledgerBounds(entry.start, window.since)
		if err := entry.agg.subtractOutOfWindow(repo, from, to); err != nil {
			return nil, err
		}
	}
	if window.until.After(entry.until) {
		from, to := ledgerBounds(entry.until, window.until)
		rows, err := repo.GetUsageHistoryBetween(from, to)
		if err != nil {
			return nil, err
		}
		// GetUsageHistoryBetween returns oldest-first, which is the fold order.
		for _, row := range rows {
			entry.agg.foldRow(row)
		}
	}
	entry.start = window.since
	entry.until = window.until
	entry.watermark = watermark
	entry.fetchedAt = now
	return snapshotOf(entry.agg), nil
}

// rebuild folds the whole window and installs it as the entry. The caller must
// hold c.mu.
func (c *comparisonWindowCache) rebuild(repo *db.Repo, key string, since, until time.Time, now time.Time) (*rawAggregate, error) {
	// The watermark is read before the rows, for the same reason the sliding
	// cache reads it first: a row written between the two reads is newer than
	// the watermark, so the next delta re-reads it and nothing is silently
	// dropped.
	watermark, err := repo.GetUsageHistoryWatermark()
	if err != nil {
		return nil, err
	}
	from, to := ledgerBounds(since, until)
	rows, err := repo.GetUsageHistoryBetween(from, to)
	if err != nil {
		return nil, err
	}
	agg := newRawAggregate()
	// GetUsageHistoryBetween returns oldest-first, which is the fold order.
	for _, row := range rows {
		agg.foldRow(row)
	}
	c.entries[key] = &comparisonWindowEntry{
		agg:       agg,
		start:     since,
		until:     until,
		watermark: watermark,
		fetchedAt: now,
	}
	return snapshotOf(agg), nil
}

// comparableWindow reports whether the cached fold can be advanced into the
// new window. A window that does not overlap the cached one, or that moved
// backwards, is rebuilt rather than advanced: the delta arithmetic only holds
// for a window that slid forward over the same rows.
func comparableWindow(entry *comparisonWindowEntry, since, until time.Time) bool {
	if since.After(entry.until) || until.Before(entry.start) {
		return false
	}
	if since.Before(entry.start) || until.Before(entry.until) {
		return false
	}
	return true
}

// resetComparisonWindowCache drops every cached comparison window. Tests use
// it to observe a cold cache; production never calls it.
func resetComparisonWindowCache() {
	comparisonWindows.mu.Lock()
	comparisonWindows.entries = nil
	comparisonWindows.mu.Unlock()
}

// buildComparison aggregates the period immediately before the current one.
//
// It reuses the two aggregation paths the response already uses — the raw
// window fold and the daily fold — so the comparison reports exactly what the
// current window reports, one window earlier. A window with no predecessor
// (`all`) returns nil and the response carries no comparison.
func buildComparison(
	repo *db.Repo,
	window usagePeriod,
	now time.Time,
	views usageStatsViews,
	nodeNameMap, connMap, keyNames map[string]string,
	resolveConnMap func([]string),
) (*UsagePeriodComparison, error) {
	cw, ok := comparisonWindowFor(window, now)
	if !ok {
		return nil, nil
	}

	prev := UsageStatsResponse{
		ByProvider: make(map[string]ProviderUsageItem),
		ByModel:    make(map[string]ModelUsageItem),
		ByAccount:  make(map[string]AccountUsageItem),
		ByApiKey:   make(map[string]ApiKeyUsageItem),
		ByEndpoint: make(map[string]EndpointUsageItem),
	}

	if cw.daily {
		// The current window reads the newest `days` daily rows; the
		// comparison reads the `days` rows before them.
		rows, err := repo.GetUsageDailyRange(2 * cw.days)
		if err != nil {
			return nil, err
		}
		// A daily window's length IS its row count, so a predecessor with
		// fewer rows is a shorter period, not an equal one: comparing seven
		// days against the three days that happen to be on record would
		// report a +133% spike that never happened. When the predecessor is
		// not a full window, there is no comparison to report.
		if len(rows) < 2*cw.days {
			return nil, nil
		}
		previousRows := make([]string, 0, cw.days)
		for _, row := range rows[cw.days:] {
			previousRows = append(previousRows, row.Data)
		}
		applyDailyRows(&prev, previousRows, views, nodeNameMap, connMap, keyNames, resolveConnMap)
	} else {
		agg, err := comparisonWindows.get(repo, cw.key, cw, now)
		if err != nil {
			return nil, err
		}
		if views.account && agg != nil {
			var acctIDs []string
			for _, meta := range agg.accountMeta {
				acctIDs = append(acctIDs, meta.connectionID)
			}
			resolveConnMap(acctIDs)
		}
		applyRawAggregate(&prev, agg, nodeNameMap, connMap, keyNames, views)

		// The ledger holds no failure rows, so the error count comes from the
		// detail store — which only counts from a lower bound. The window's
		// count is therefore the difference of two counts: everything since
		// the window opened minus everything since it closed.
		//
		// The bounds carry the millisecond precision the detail store writes
		// its timestamps in, so the two counts compare the same way the
		// current window's own count does.
		errStart := cw.since.UTC().Format(detailTimestampLayout)
		errEnd := cw.until.UTC().Format(detailTimestampLayout)
		prev.TotalErrors = errorCountBetween(errStart, errEnd)
		for prov, n := range errorCountByProviderBetween(errStart, errEnd) {
			if cur, ok := prev.ByProvider[prov]; ok {
				cur.Errors += n
				prev.ByProvider[prov] = cur
			}
		}
	}

	finalizeTotals(&prev)
	return comparisonFromResponse(&prev), nil
}

// detailTimestampLayout is the timestamp format the detail store writes and
// compares: millisecond RFC3339 in UTC, the same one the current window's
// own error count uses.
const detailTimestampLayout = "2006-01-02T15:04:05.000Z"

// errorCountBetween counts the failed requests inside a bounded window.
//
// The detail store counts from a lower bound only, so the window's count is
// the difference of two counts: everything since the window opened minus
// everything since it closed. Both reads see the same snapshot, so the
// difference is exact.
//
// The difference can be negative in one case: a request that failed BEFORE
// the window opened and succeeded inside it is counted in the "since the
// window closed" read but not in the "since the window opened" one. Such a
// request is not this window's failure, so a negative count reads as none.
func errorCountBetween(start, end string) int {
	from, err := detailstore.ErrorCountSince(start)
	if err != nil {
		return 0
	}
	until, err := detailstore.ErrorCountSince(end)
	if err != nil {
		return 0
	}
	if diff := from - until; diff > 0 {
		return diff
	}
	return 0
}

// errorCountByProviderBetween counts the failed requests inside a bounded
// window, per provider. It is the per-provider form of errorCountBetween.
func errorCountByProviderBetween(start, end string) map[string]int {
	from, err := detailstore.ErrorCountByProviderSince(start)
	if err != nil {
		return nil
	}
	until, err := detailstore.ErrorCountByProviderSince(end)
	if err != nil {
		return nil
	}
	out := make(map[string]int, len(from))
	for prov, n := range from {
		if diff := n - until[prov]; diff > 0 {
			out[prov] = diff
		}
	}
	return out
}

// comparisonFromResponse copies the totals and the breakdowns of an
// aggregated response into a comparison payload.
func comparisonFromResponse(resp *UsageStatsResponse) *UsagePeriodComparison {
	return &UsagePeriodComparison{
		TotalRequests:         resp.TotalRequests,
		TotalErrors:           resp.TotalErrors,
		SuccessRate:           resp.SuccessRate,
		TotalPromptTokens:     resp.TotalPromptTokens,
		TotalCompletionTokens: resp.TotalCompletionTokens,
		TotalCachedTokens:     resp.TotalCachedTokens,
		TotalCost:             resp.TotalCost,
		ByProvider:            resp.ByProvider,
		ByModel:               resp.ByModel,
		ByAccount:             resp.ByAccount,
		ByApiKey:              resp.ByApiKey,
		ByEndpoint:            resp.ByEndpoint,
	}
}
