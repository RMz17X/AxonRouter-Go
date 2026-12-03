package dashboard

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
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

// Croli model discovery.
//
// The bridge's model pool changes with Croli's own pool, so the catalogue is
// read from the bridge's `/v1/models` instead of a static list. One bridge per
// account means the discovery is per connection: two accounts on two bridges can
// legitimately serve different models, and the union is what the provider page
// offers.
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
	croliDiscoverTimeout = 3 * time.Second
	croliCacheTTL        = 5 * time.Minute
	// croliNegativeTTL bounds how long a failed bridge is left alone before
	// the next page view retries it. Short enough that a recovered bridge
	// reappears within a minute, long enough that a dead one is not dialled
	// on every page view.
	croliNegativeTTL = 60 * time.Second
	croliCacheMax    = 64
	// croliDiscoveryParallel bounds the fan-out when several bridges are
	// discovered for one page view (§4.G: bound every goroutine).
	croliDiscoveryParallel = 4
)

type croliDiscovered struct {
	models    []string
	fetchedAt time.Time // last successful fetch
	failedAt  time.Time // last failed fetch; zero when the last fetch succeeded
}

var (
	croliDiscoveryMu    sync.Mutex
	croliDiscoveryCache = map[string]croliDiscovered{} // key: bridge origin
	// croliDiscoveryFlight collapses concurrent misses for one origin into a
	// single upstream fetch (§4.B singleflight).
	croliDiscoveryFlight singleflight.Group
	// croliDiscoveryClient is the one shared discovery client. It rides the
	// SSRF-guarded transport, exactly like the chat lane: a bridge URL is
	// operator input, and a bare &http.Client{} would dial metadata/LAN
	// targets with the bridge key attached (P1). Shared, never built per
	// fetch (§4.A: reuse pooled clients).
	croliDiscoveryClient = &http.Client{
		Transport: proxy.NewSafeTransport(),
		Timeout:   croliDiscoverTimeout,
	}
)

// croliDiscoveryExpired reports whether an entry is past both its success
// TTL and its negative window — nothing in it is servable any more.
func croliDiscoveryExpired(e croliDiscovered, now time.Time) bool {
	if e.failedAt.IsZero() {
		return now.Sub(e.fetchedAt) >= croliCacheTTL
	}
	return now.Sub(e.failedAt) >= croliNegativeTTL
}

// croliConnCreds is what a connection needs to be discoverable.
type croliConnCreds struct {
	origin string
	key    string
}

func croliConnCredsFrom(conn *models.ProviderConnection) (croliConnCreds, bool) {
	if conn == nil || conn.Data == "" {
		return croliConnCreds{}, false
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
		return croliConnCreds{}, false
	}
	origin := strings.TrimSpace(data.BaseURL)
	if origin == "" {
		origin = strings.TrimSpace(data.ProviderSpecificData.BaseURL)
	}
	if origin == "" {
		return croliConnCreds{}, false
	}
	key := data.APIKey
	if key == "" {
		key = data.AccessToken
	}
	if key == "" {
		return croliConnCreds{}, false
	}
	return croliConnCreds{origin: strings.TrimRight(origin, "/"), key: key}, true
}

// discoverCroliModels returns the union of models across the provider's active
// connections, cache-first. A connection whose bridge fails to answer is
// skipped — one down bridge must not blank the page when another is serving.
// Origins are fetched in parallel (bounded), so one slow bridge does not
// serialize behind the others.
func (h *DashboardHandler) discoverCroliModels(ctx context.Context) []string {
	if h.Repo == nil {
		return nil
	}
	conns, err := h.Repo.GetProviderConnections(providers.CroliID, true)
	if err != nil || len(conns) == 0 {
		return nil
	}

	creds := make([]croliConnCreds, 0, len(conns))
	for _, conn := range conns {
		if c, ok := croliConnCredsFrom(conn); ok {
			creds = append(creds, c)
		}
	}
	if len(creds) == 0 {
		return nil
	}

	results := make([][]string, len(creds))
	var wg sync.WaitGroup
	sem := make(chan struct{}, croliDiscoveryParallel)
	for i, c := range creds {
		wg.Add(1)
		go func(i int, c croliConnCreds) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[i] = h.croliModelsForOrigin(ctx, c)
		}(i, c)
	}
	wg.Wait()

	seen := map[string]bool{}
	models := make([]string, 0, len(creds)*4)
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

// croliModelsForOrigin answers from the cache when fresh, otherwise fetches
// once and caches. A failed fetch keeps the previous answer (stale-while-
// revalidate) and is not retried until the negative window passes, rather
// than blanking the catalogue mid-outage or hammering a dead bridge on
// every page view.
func (h *DashboardHandler) croliModelsForOrigin(ctx context.Context, c croliConnCreds) []string {
	now := time.Now()
	croliDiscoveryMu.Lock()
	entry, ok := croliDiscoveryCache[c.origin]
	if ok {
		if entry.failedAt.IsZero() && now.Sub(entry.fetchedAt) < croliCacheTTL {
			models := entry.models
			croliDiscoveryMu.Unlock()
			return models
		}
		// A recent failure is a negative entry: serve whatever we have
		// (stale models, or nothing) without re-dialling the bridge.
		if !entry.failedAt.IsZero() && now.Sub(entry.failedAt) < croliNegativeTTL {
			models := entry.models
			croliDiscoveryMu.Unlock()
			return models
		}
	}
	stale := entry.models // nil when the origin was never fetched successfully
	croliDiscoveryMu.Unlock()

	// Concurrent misses for one origin collapse into a single upstream
	// fetch; the leader's result serves every waiter.
	v, err, _ := croliDiscoveryFlight.Do(c.origin, func() (any, error) {
		return fetchCroliModels(ctx, c)
	})
	if err != nil {
		log.Warn("croli", "model discovery failed", "origin", c.origin, "error", err)
		croliDiscoveryMu.Lock()
		croliDiscoveryCache[c.origin] = croliDiscovered{models: stale, fetchedAt: entry.fetchedAt, failedAt: time.Now()}
		croliDiscoveryMu.Unlock()
		return stale
	}
	models, _ := v.([]string)

	croliDiscoveryMu.Lock()
	// Bounded: drop entries that carry nothing and are past both windows, so
	// retired bridges cannot grow the map without limit. Entries that still
	// carry models are kept as stale fallback until the size bound evicts
	// them — dropping them here would blank the catalogue on the next
	// outage for no reason.
	for origin, e := range croliDiscoveryCache {
		if len(e.models) == 0 && croliDiscoveryExpired(e, now) {
			delete(croliDiscoveryCache, origin)
		}
	}
	if len(croliDiscoveryCache) >= croliCacheMax {
		// Drop the oldest entry to make room; the next read re-fetches it.
		var oldestKey string
		var oldest time.Time
		for origin, e := range croliDiscoveryCache {
			if oldestKey == "" || e.fetchedAt.Before(oldest) {
				oldestKey, oldest = origin, e.fetchedAt
			}
		}
		delete(croliDiscoveryCache, oldestKey)
	}
	croliDiscoveryCache[c.origin] = croliDiscovered{models: models, fetchedAt: time.Now()}
	croliDiscoveryMu.Unlock()
	return models
}

// fetchCroliModels reads one bridge's catalogue. The bridge speaks OpenAI
// (`{"data":[{"id":...}]}`); the plain `{"models":[...]}` shape is accepted too
// so a future bridge revision does not silently blank the page.
func fetchCroliModels(ctx context.Context, c croliConnCreds) ([]string, error) {
	// Croli is local-by-design, so loopback bridges are legitimate targets:
	// the loopback allowance travels on the request context exactly as the
	// chat lane sets it. Private/reserved targets stay blocked by the
	// transport's SSRF guard.
	ctx = proxy.WithAllowLoopback(ctx)
	fetchCtx, cancel := context.WithTimeout(ctx, croliDiscoverTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, c.origin+providers.CroliModelsPath, nil)
	if err != nil {
		return nil, fmt.Errorf("create croli discovery request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Accept", "application/json")

	resp, err := croliDiscoveryClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("croli discovery request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read croli discovery response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("croli discovery status %d: %.200s", resp.StatusCode, string(body))
	}

	var openai struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &openai); err == nil && len(openai.Data) > 0 {
		out := make([]string, 0, len(openai.Data))
		for _, m := range openai.Data {
			if id := strings.TrimSpace(m.ID); id != "" {
				out = append(out, id)
			}
		}
		return out, nil
	}

	var plain struct {
		Models []string `json:"models"`
	}
	if err := json.Unmarshal(body, &plain); err == nil && len(plain.Models) > 0 {
		return plain.Models, nil
	}
	return nil, fmt.Errorf("croli discovery returned no models")
}

// pruneCroliDiscoveryCache drops every cached entry. Wired to the connection
// write path as the fallback when the touched origins cannot be determined.
func pruneCroliDiscoveryCache() {
	croliDiscoveryMu.Lock()
	croliDiscoveryCache = map[string]croliDiscovered{}
	croliDiscoveryMu.Unlock()
}

// pruneCroliDiscoveryCacheForOrigin drops the cached catalogue for one bridge
// origin only, leaving the other bridges' entries alone.
func pruneCroliDiscoveryCacheForOrigin(origin string) {
	if origin == "" {
		return
	}
	croliDiscoveryMu.Lock()
	delete(croliDiscoveryCache, origin)
	croliDiscoveryMu.Unlock()
}

// pruneCroliDiscoveryCacheForConnection drops the cached catalogue for the
// bridge origins an edited connection touched — the old URL and the new one —
// so neither serves the other host's models. When no origin can be
// determined from either side, the whole cache is dropped rather than risk
// serving a stale catalogue.
func pruneCroliDiscoveryCacheForConnection(existing *models.ProviderConnection, newData string) {
	origins := map[string]bool{}
	if c, ok := croliConnCredsFrom(existing); ok {
		origins[c.origin] = true
	}
	if c, ok := croliConnCredsFrom(&models.ProviderConnection{Data: newData}); ok {
		origins[c.origin] = true
	}
	if len(origins) == 0 {
		pruneCroliDiscoveryCache()
		return
	}
	for origin := range origins {
		pruneCroliDiscoveryCacheForOrigin(origin)
	}
}
