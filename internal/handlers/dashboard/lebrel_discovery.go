package dashboard

import (
	"context"
	json "encoding/json/v2"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"axonrouter/proxy/internal/log"
	"axonrouter/proxy/internal/models"
	"axonrouter/proxy/internal/providers"
	"axonrouter/proxy/internal/proxy"
)

// Lebrel model discovery.
//
// The Lebrel bridge publishes the models its free tier currently serves, and
// that set changes with lebrel.ai's own free windows (the upstream marks a
// model `selectable` only while its window is open). So the catalogue is read
// from the bridge's `/v1/models` instead of a static list.
//
// One bridge can hold a pool of accounts, so the discovery is per connection:
// two connections on two bridges can legitimately serve different models, and
// the union is what the provider page offers.
//
// Reads are cached per bridge origin for five minutes: the dashboard renders
// this list on every provider page view, and a bridge that is down must not
// turn that view into a pile of three-second hangs. A failed fetch is cached
// briefly too (negative entry), and a stale catalogue is served while the
// bridge is down rather than blanking the page mid-outage. The cache is
// bounded — entries that carry nothing and are past both windows are dropped
// on write, and the oldest entry goes when the map is full, so a fleet of
// retired bridges cannot grow it without limit.

const (
	lebrelDiscoverTimeout = 3 * time.Second
	lebrelCacheTTL        = 5 * time.Minute
	// lebrelNegativeTTL bounds how long a failed bridge is left alone before
	// the next page view retries it. Short enough that a recovered bridge
	// reappears within a minute, long enough that a dead one is not dialled
	// on every page view.
	lebrelNegativeTTL = 60 * time.Second
	lebrelCacheMax    = 64
	// lebrelDiscoveryParallel bounds the fan-out when several bridges are
	// discovered for one page view (§4.G: bound every goroutine).
	lebrelDiscoveryParallel = 4
)

type lebrelDiscovered struct {
	models    []string
	fetchedAt time.Time // last successful fetch
	failedAt  time.Time // last failed fetch; zero when the last fetch succeeded
}

var (
	lebrelDiscoveryMu    sync.Mutex
	lebrelDiscoveryCache = map[string]lebrelDiscovered{} // key: bridge origin
	// lebrelDiscoveryFlight collapses concurrent misses for one origin into a
	// single upstream fetch (§4.B singleflight).
	lebrelDiscoveryFlight singleflight.Group
	// lebrelDiscoveryClient is the one shared discovery client. It rides the
	// SSRF-guarded transport, exactly like the chat lane: a bridge URL is
	// operator input, and a bare &http.Client{} would dial metadata/LAN
	// targets with the bridge key attached. Shared, never built per
	// fetch (§4.A: reuse pooled clients).
	lebrelDiscoveryClient = &http.Client{
		Transport: proxy.NewSafeTransport(),
		Timeout:   lebrelDiscoverTimeout,
	}
)

// lebrelDiscoveryExpired reports whether an entry is past both its success
// TTL and its negative window — nothing in it is servable any more.
func lebrelDiscoveryExpired(e lebrelDiscovered, now time.Time) bool {
	if e.failedAt.IsZero() {
		return now.Sub(e.fetchedAt) >= lebrelCacheTTL
	}
	return now.Sub(e.failedAt) >= lebrelNegativeTTL
}

// lebrelConnCreds is what a connection needs to be discoverable.
type lebrelConnCreds struct {
	origin string
	key    string
}

func lebrelConnCredsFrom(conn *models.ProviderConnection) (lebrelConnCreds, bool) {
	if conn == nil || conn.Data == "" {
		return lebrelConnCreds{}, false
	}
	var data struct {
		APIKey               string `json:"apiKey"`
		AccessToken          string `json:"accessToken"`
		BaseURL              string `json:"baseUrl"`
		ProviderSpecificData struct {
			BaseURL string `json:"baseUrl"`
		} `json:"providerSpecificData"`
	}
	if err := json.Unmarshal([]byte(conn.Data), &data); err != nil {
		return lebrelConnCreds{}, false
	}
	origin := strings.TrimSpace(data.BaseURL)
	if origin == "" {
		origin = strings.TrimSpace(data.ProviderSpecificData.BaseURL)
	}
	if origin == "" {
		return lebrelConnCreds{}, false
	}
	key := data.APIKey
	if key == "" {
		key = data.AccessToken
	}
	if key == "" {
		return lebrelConnCreds{}, false
	}
	return lebrelConnCreds{origin: strings.TrimRight(origin, "/"), key: key}, true
}

// discoverLebrelModels returns the union of models across the provider's
// active connections, cache-first. A connection whose bridge fails to answer
// is skipped — one down bridge must not blank the page when another is
// serving. Origins are fetched in parallel (bounded), so one slow bridge does
// not serialize behind the others.
func (h *DashboardHandler) discoverLebrelModels(ctx context.Context) []string {
	if h.Repo == nil {
		return nil
	}
	conns, err := h.Repo.GetProviderConnections(providers.LebrelID, true)
	if err != nil || len(conns) == 0 {
		return nil
	}

	creds := make([]lebrelConnCreds, 0, len(conns))
	native := false
	for _, conn := range conns {
		if lebrelConnIsNative(conn) {
			// A native connection reads the upstream catalogue, not a
			// bridge's own list. Every native connection reads the same
			// catalogue, so one fetch answers for all of them.
			native = true
			continue
		}
		if c, ok := lebrelConnCredsFrom(conn); ok {
			creds = append(creds, c)
		}
	}
	if len(creds) == 0 && !native {
		return nil
	}

	results := make([][]string, len(creds))
	var wg sync.WaitGroup
	sem := make(chan struct{}, lebrelDiscoveryParallel)
	for i, c := range creds {
		wg.Add(1)
		go func(i int, c lebrelConnCreds) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[i] = h.lebrelModelsForOrigin(ctx, c)
		}(i, c)
	}
	wg.Wait()

	seen := map[string]bool{}
	models := make([]string, 0, len(creds)*4)
	if native {
		// A native connection reads lebrel.ai's own catalogue: the
		// upstream states per model whether the free endpoint carries
		// it, and that list is what the provider page must show.
		for _, id := range h.lebrelNativeModels(ctx) {
			if !seen[id] {
				seen[id] = true
				models = append(models, id)
			}
		}
	}
	for _, ids := range results {
		for _, id := range ids {
			if !seen[id] {
				seen[id] = true
				models = append(models, id)
			}
		}
	}
	return models
}

// lebrelModelsForOrigin answers from the cache when fresh, otherwise fetches
// once and caches. A failed fetch keeps the previous answer (stale-while-
// revalidate) and is not retried until the negative window passes, rather
// than blanking the catalogue mid-outage or hammering a dead bridge on
// every page view.
func (h *DashboardHandler) lebrelModelsForOrigin(ctx context.Context, c lebrelConnCreds) []string {
	now := time.Now()
	lebrelDiscoveryMu.Lock()
	entry, ok := lebrelDiscoveryCache[c.origin]
	if ok {
		if entry.failedAt.IsZero() && now.Sub(entry.fetchedAt) < lebrelCacheTTL {
			models := entry.models
			lebrelDiscoveryMu.Unlock()
			return models
		}
		// A recent failure is a negative entry: serve whatever we have
		// (stale models, or nothing) without re-dialling the bridge.
		if !entry.failedAt.IsZero() && now.Sub(entry.failedAt) < lebrelNegativeTTL {
			models := entry.models
			lebrelDiscoveryMu.Unlock()
			return models
		}
	}
	stale := entry.models // nil when the origin was never fetched successfully
	lebrelDiscoveryMu.Unlock()

	// Concurrent misses for one origin collapse into a single upstream
	// fetch; the leader's result serves every waiter.
	v, err, _ := lebrelDiscoveryFlight.Do(c.origin, func() (any, error) {
		return fetchLebrelModels(ctx, c)
	})
	if err != nil {
		log.Warn("lebrel", "model discovery failed", "origin", c.origin, "error", err)
		lebrelDiscoveryMu.Lock()
		lebrelDiscoveryCache[c.origin] = lebrelDiscovered{models: stale, fetchedAt: entry.fetchedAt, failedAt: time.Now()}
		lebrelDiscoveryMu.Unlock()
		return stale
	}
	models, _ := v.([]string)

	lebrelDiscoveryMu.Lock()
	// Bounded: drop entries that carry nothing and are past both windows, so
	// retired bridges cannot grow the map without limit. Entries that still
	// carry models are kept as stale fallback until the size bound evicts
	// them — dropping them here would blank the catalogue on the next
	// outage for no reason.
	for origin, e := range lebrelDiscoveryCache {
		if len(e.models) == 0 && lebrelDiscoveryExpired(e, now) {
			delete(lebrelDiscoveryCache, origin)
		}
	}
	if len(lebrelDiscoveryCache) >= lebrelCacheMax {
		// Drop the oldest entry to make room; the next read re-fetches it.
		var oldestKey string
		var oldest time.Time
		for origin, e := range lebrelDiscoveryCache {
			if oldestKey == "" || e.fetchedAt.Before(oldest) {
				oldestKey, oldest = origin, e.fetchedAt
			}
		}
		delete(lebrelDiscoveryCache, oldestKey)
	}
	lebrelDiscoveryCache[c.origin] = lebrelDiscovered{models: models, fetchedAt: time.Now()}
	lebrelDiscoveryMu.Unlock()
	return models
}

// fetchLebrelModels reads one bridge's catalogue through the shared parser
// in providers.FetchLebrelModels — one parser for the dashboard and the live
// catalog, so the two cannot drift. The transport stays the dashboard's
// SSRF-guarded client: a bridge URL is operator input, and a bare
// &http.Client{} would dial metadata/LAN targets with the bridge key
// attached. Lebrel is local-by-design, so the loopback allowance travels on
// the request context exactly as the chat lane sets it, and the fetch keeps
// its own 3-second bound.
func fetchLebrelModels(ctx context.Context, c lebrelConnCreds) ([]string, error) {
	ctx = proxy.WithAllowLoopback(ctx)
	fetchCtx, cancel := context.WithTimeout(ctx, lebrelDiscoverTimeout)
	defer cancel()
	return providers.FetchLebrelModels(fetchCtx, c.origin, c.key, lebrelDiscoveryClient)
}

// pruneLebrelDiscoveryCache drops every cached entry. Wired to the connection
// write path as the fallback when the touched origins cannot be determined.
func pruneLebrelDiscoveryCache() {
	lebrelDiscoveryMu.Lock()
	lebrelDiscoveryCache = map[string]lebrelDiscovered{}
	lebrelDiscoveryMu.Unlock()
}

// pruneLebrelDiscoveryCacheForOrigin drops the cached catalogue for one
// bridge origin only, leaving the other bridges' entries alone.
func pruneLebrelDiscoveryCacheForOrigin(origin string) {
	if origin == "" {
		return
	}
	lebrelDiscoveryMu.Lock()
	delete(lebrelDiscoveryCache, origin)
	lebrelDiscoveryMu.Unlock()
}

// pruneLebrelDiscoveryCacheForConnection drops the cached catalogue for the
// bridge origins an edited connection touched — the old URL and the new one —
// so neither serves the other host's models. When no origin can be
// determined from either side, the whole cache is dropped rather than risk
// serving a stale catalogue.
func pruneLebrelDiscoveryCacheForConnection(existing *models.ProviderConnection, newData string) {
	origins := map[string]bool{}
	if c, ok := lebrelConnCredsFrom(existing); ok {
		origins[c.origin] = true
	}
	if c, ok := lebrelConnCredsFrom(&models.ProviderConnection{Data: newData}); ok {
		origins[c.origin] = true
	}
	if len(origins) == 0 {
		pruneLebrelDiscoveryCache()
		return
	}
	for origin := range origins {
		pruneLebrelDiscoveryCacheForOrigin(origin)
	}
}
