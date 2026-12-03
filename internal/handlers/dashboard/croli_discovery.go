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

	"axonrouter/proxy/internal/log"
	"axonrouter/proxy/internal/models"
	"axonrouter/proxy/internal/providers"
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
// turn that view into a pile of three-second hangs. The cache is bounded —
// entries past the TTL are dropped on write, so a fleet of retired bridges
// cannot grow it without limit.

const (
	croliDiscoverTimeout = 3 * time.Second
	croliCacheTTL        = 5 * time.Minute
	croliCacheMax        = 64
)

type croliDiscovered struct {
	models    []string
	fetchedAt time.Time
}

var (
	croliDiscoveryMu    sync.Mutex
	croliDiscoveryCache = map[string]croliDiscovered{} // key: bridge origin
)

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

	seen := map[string]bool{}
	models := make([]string, 0, len(creds)*4)
	for _, c := range creds {
		for _, id := range h.croliModelsForOrigin(ctx, c) {
			if !seen[id] {
				seen[id] = true
				models = append(models, id)
			}
		}
	}
	return models
}

// croliModelsForOrigin answers from the cache when fresh, otherwise fetches
// once and caches. A failed fetch keeps the previous answer until its TTL
// expires rather than blanking the catalogue mid-outage.
func (h *DashboardHandler) croliModelsForOrigin(ctx context.Context, c croliConnCreds) []string {
	croliDiscoveryMu.Lock()
	if entry, ok := croliDiscoveryCache[c.origin]; ok && time.Since(entry.fetchedAt) < croliCacheTTL {
		croliDiscoveryMu.Unlock()
		return entry.models
	}
	croliDiscoveryMu.Unlock()

	models, err := fetchCroliModels(ctx, c)
	if err != nil {
		log.Warn("croli", "model discovery failed", "origin", c.origin, "error", err)
		return nil
	}

	croliDiscoveryMu.Lock()
	// Bounded: drop stale entries before inserting, so retired bridges and
	// rotated hosts cannot grow the map without limit.
	now := time.Now()
	for origin, entry := range croliDiscoveryCache {
		if now.Sub(entry.fetchedAt) >= croliCacheTTL {
			delete(croliDiscoveryCache, origin)
		}
	}
	if len(croliDiscoveryCache) >= croliCacheMax {
		// Drop the oldest entry to make room; the next read re-fetches it.
		var oldestKey string
		var oldest time.Time
		for origin, entry := range croliDiscoveryCache {
			if oldestKey == "" || entry.fetchedAt.Before(oldest) {
				oldestKey, oldest = origin, entry.fetchedAt
			}
		}
		delete(croliDiscoveryCache, oldestKey)
	}
	croliDiscoveryCache[c.origin] = croliDiscovered{models: models, fetchedAt: now}
	croliDiscoveryMu.Unlock()
	return models
}

// fetchCroliModels reads one bridge's catalogue. The bridge speaks OpenAI
// (`{"data":[{"id":...}]}`); the plain `{"models":[...]}` shape is accepted too
// so a future bridge revision does not silently blank the page.
func fetchCroliModels(ctx context.Context, c croliConnCreds) ([]string, error) {
	fetchCtx, cancel := context.WithTimeout(ctx, croliDiscoverTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, c.origin+providers.CroliModelsPath, nil)
	if err != nil {
		return nil, fmt.Errorf("create croli discovery request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Accept", "application/json")

	client := &http.Client{Timeout: croliDiscoverTimeout}
	resp, err := client.Do(req)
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
// write path so an edited bridge URL does not serve the old host's catalogue
// for five minutes.
func pruneCroliDiscoveryCache() {
	croliDiscoveryMu.Lock()
	croliDiscoveryCache = map[string]croliDiscovered{}
	croliDiscoveryMu.Unlock()
}
