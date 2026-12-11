package dashboard

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"axonrouter/proxy/internal/lebrel"
	"axonrouter/proxy/internal/log"
	"axonrouter/proxy/internal/models"
	json "encoding/json/v2"
)

// The native Lebrel catalogue.
//
// A native connection has no bridge to ask: the gateway talks to lebrel.ai
// itself, and the upstream publishes the model list on its own endpoint.
// The upstream states per model whether the free encrypted endpoint carries
// it, so the provider page shows what the free allowance actually buys
// today instead of a static list.
//
// The catalogue is cached like the bridge's: lebrel.ai's free windows open
// and close on its own schedule, and the dashboard renders this list on
// every page view. A failed fetch keeps the previous answer rather than
// blanking the page.
const (
	lebrelNativeCacheTTL        = 5 * time.Minute
	lebrelNativeNegativeTTL     = 60 * time.Second
	lebrelNativeDiscoverTimeout = 5 * time.Second
)

// lebrelNativeCatalogue is the cached upstream catalogue.
type lebrelNativeCatalogue struct {
	// models are the selectable model ids.
	models []string
	// fetchedAt is the last successful fetch.
	fetchedAt time.Time
	// failedAt is the last failed fetch; zero when the last fetch
	// succeeded.
	failedAt time.Time
}

var (
	// lebrelNativeMu guards the native catalogue cache.
	lebrelNativeMu sync.Mutex
	// lebrelNativeCache holds the cached upstream catalogue.
	lebrelNativeCache lebrelNativeCatalogue
	// lebrelNativeFlight collapses concurrent misses into one fetch.
	lebrelNativeFlight singleflight.Group
	// lebrelNativeClient is the one shared discovery client. The upstream
	// is a fixed public host, so a plain client is safe here — unlike the
	// bridge discovery, where the URL is operator input.
	lebrelNativeClient = &http.Client{Timeout: lebrelNativeDiscoverTimeout}
)

// lebrelConnIsNative reports whether a connection holds session accounts
// rather than a bridge URL.
func lebrelConnIsNative(conn *models.ProviderConnection) bool {
	if conn == nil || conn.Data == "" {
		return false
	}
	var data struct {
		ProviderSpecificData struct {
			LebrelAccounts []any `json:"lebrelAccounts"`
		} `json:"providerSpecificData"`
	}
	if err := json.Unmarshal([]byte(conn.Data), &data); err != nil {
		return false
	}
	return len(data.ProviderSpecificData.LebrelAccounts) > 0
}

// lebrelNativeModels answers with the upstream's selectable models.
//
// It is cache-first: a fresh entry is served without a fetch, a recent
// failure is served without a fetch, and a stale entry is served while the
// upstream is re-read.
func (h *DashboardHandler) lebrelNativeModels(ctx context.Context) []string {
	now := time.Now()
	lebrelNativeMu.Lock()
	entry := lebrelNativeCache
	if !entry.failedAt.IsZero() && now.Sub(entry.failedAt) < lebrelNativeNegativeTTL {
		models := entry.models
		lebrelNativeMu.Unlock()
		return models
	}
	if entry.failedAt.IsZero() && !entry.fetchedAt.IsZero() && now.Sub(entry.fetchedAt) < lebrelNativeCacheTTL {
		models := entry.models
		lebrelNativeMu.Unlock()
		return models
	}
	stale := entry.models
	lebrelNativeMu.Unlock()

	// The leader's fetch serves every waiter.
	v, err, _ := lebrelNativeFlight.Do("lebrel-upstream", func() (any, error) {
		fetchCtx, cancel := context.WithTimeout(ctx, lebrelNativeDiscoverTimeout)
		defer cancel()
		client := lebrel.NewClient(lebrel.WithHTTPClient(lebrelNativeClient))
		catalogue, err := client.FetchCatalogue(fetchCtx)
		if err != nil {
			return nil, err
		}
		return lebrel.SelectableCatalogue(catalogue), nil
	})
	if err != nil {
		log.Warn("lebrel", "the native catalogue could not be read", "error", err)
		// A failed read keeps the previous answer, and a previous answer
		// that does not exist falls back to the free-tier models: the
		// upstream is down, and offering nothing is worse than offering a
		// model the upstream may have paused.
		fallback := stale
		if len(fallback) == 0 {
			fallback = lebrelNativeModelIDs()
		}
		lebrelNativeMu.Lock()
		lebrelNativeCache = lebrelNativeCatalogue{models: fallback, fetchedAt: entry.fetchedAt, failedAt: now}
		lebrelNativeMu.Unlock()
		return fallback
	}
	models, _ := v.([]string)
	lebrelNativeMu.Lock()
	lebrelNativeCache = lebrelNativeCatalogue{models: models, fetchedAt: now}
	lebrelNativeMu.Unlock()
	return models
}

// pruneLebrelNativeCatalogue drops the cached upstream catalogue.
//
// It is wired to the connection write path: a connection that changed may
// have changed what the free endpoint serves.
func pruneLebrelNativeCatalogue() {
	lebrelNativeMu.Lock()
	lebrelNativeCache = lebrelNativeCatalogue{}
	lebrelNativeMu.Unlock()
}

// lebrelNativeModelIDs lists the free-tier models the gateway publishes.
//
// It is the fallback for a native connection whose catalogue could not be
// read: the three free models are what the allowance buys, and offering the
// ones that are paused upstream is better than offering nothing.
func lebrelNativeModelIDs() []string {
	out := make([]string, 0, len(lebrel.CatalogueModels))
	for _, model := range lebrel.CatalogueModels {
		out = append(out, strings.TrimSpace(model))
	}
	return out
}
