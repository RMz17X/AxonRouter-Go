package dashboard

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"axonrouter/proxy/internal/models"
	"axonrouter/proxy/internal/providers"
	"axonrouter/proxy/internal/proxy"
)

func croliTestHandler() *DashboardHandler {
	// Discovery only needs a nil-safe Repo path: with no store it answers
	// empty, which the aggregate treats as "no models".
	return &DashboardHandler{}
}

func TestFetchCroliModelsOpenAIShape(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			t.Errorf("path = %q, want /v1/models", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer bridge-key" {
			t.Errorf("Authorization = %q", got)
		}
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"glm-5.3-flash"},{"id":"deepseek-v4.1-flash"}]}`))
	}))
	defer ts.Close()

	got, err := providers.FetchCroliModels(proxy.WithAllowLoopback(context.Background()), croliDiscoveryClient, ts.URL, "bridge-key")
	if err != nil {
		t.Fatalf("fetchCroliModels: %v", err)
	}
	if len(got) != 2 || got[0] != "glm-5.3-flash" {
		t.Fatalf("models = %v", got)
	}
}

func TestFetchCroliModelsPlainShape(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"models":["m1","m2"]}`))
	}))
	defer ts.Close()

	got, err := providers.FetchCroliModels(proxy.WithAllowLoopback(context.Background()), croliDiscoveryClient, ts.URL, "k")
	if err != nil {
		t.Fatalf("fetchCroliModels: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("models = %v", got)
	}
}

func TestFetchCroliModelsRefusal(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
	}))
	defer ts.Close()

	if _, err := providers.FetchCroliModels(proxy.WithAllowLoopback(context.Background()), croliDiscoveryClient, ts.URL, "k"); err == nil {
		t.Fatal("expected the refusal to surface as an error")
	}
}

func TestCroliDiscoveryUnionAcrossBridges(t *testing.T) {
	a := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"shared"},{"id":"only-a"}]}`))
	}))
	defer a.Close()
	b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"shared"},{"id":"only-b"}]}`))
	}))
	defer b.Close()

	// Two origins, one catalogue: the union, deduplicated, in first-seen order.
	got := croliDiscoveryUnionForTest(t, a.URL, b.URL)
	if len(got) != 3 {
		t.Fatalf("union = %v, want 3 unique ids", got)
	}
}

func TestCroliDiscoverySurvivesOneDeadBridge(t *testing.T) {
	alive := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"m1"}]}`))
	}))
	defer alive.Close()
	dead := "http://127.0.0.1:1" // nothing listens here

	got := croliDiscoveryUnionForTest(t, dead, alive.URL)
	if len(got) != 1 || got[0] != "m1" {
		t.Fatalf("union = %v, want the live bridge's models", got)
	}
}

func TestCroliDiscoveryCacheHitsOrigin(t *testing.T) {
	var hits int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		_, _ = w.Write([]byte(`{"data":[{"id":"m1"}]}`))
	}))
	defer ts.Close()

	pruneCroliDiscoveryCache()
	creds := croliConnCreds{origin: ts.URL, key: "k"}
	ctx := context.Background()
	h := croliTestHandler()
	first := h.croliModelsForOrigin(ctx, creds)
	second := h.croliModelsForOrigin(ctx, creds)
	if hits != 1 {
		t.Fatalf("upstream hits = %d, want 1 (second read must come from the cache)", hits)
	}
	if len(first) != 1 || len(second) != 1 {
		t.Fatalf("models = %v / %v", first, second)
	}
	pruneCroliDiscoveryCache()
}

func TestCroliConnCredsFromShapes(t *testing.T) {
	tests := []struct {
		name    string
		data    string
		wantOK  bool
		wantOrg string
	}{
		{"top-level baseUrl", `{"apiKey":"k","baseUrl":"http://h:8088/"}`, true, "http://h:8088"},
		{"providerSpecificData baseUrl", `{"accessToken":"k","providerSpecificData":{"baseUrl":"http://h:1"}}`, true, "http://h:1"},
		{"no url", `{"apiKey":"k"}`, false, ""},
		{"no key", `{"baseUrl":"http://h:1"}`, false, ""},
		{"garbage", `not-json`, false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := croliConnCredsFrom(fakeCroliConn(tt.data))
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tt.wantOK)
			}
			if ok && got.origin != tt.wantOrg {
				t.Errorf("origin = %q, want %q", got.origin, tt.wantOrg)
			}
		})
	}
}

func croliDiscoveryUnionForTest(t *testing.T, origins ...string) []string {
	t.Helper()
	pruneCroliDiscoveryCache()
	h := croliTestHandler()
	seen := map[string]bool{}
	out := []string{}
	for _, origin := range origins {
		for _, id := range h.croliModelsForOrigin(context.Background(), croliConnCreds{origin: origin, key: "k"}) {
			if !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	if len(out) == 0 {
		t.Fatal("discovery returned nothing")
	}
	return out
}

func fakeCroliConn(data string) *models.ProviderConnection {
	name := "bridge"
	return &models.ProviderConnection{Data: data, Name: &name}
}

func croliDiscoveryCached(t *testing.T, origin string) ([]string, bool) {
	t.Helper()
	croliDiscoveryMu.Lock()
	defer croliDiscoveryMu.Unlock()
	e, ok := croliDiscoveryCache[origin]
	return e.models, ok
}

func croliDiscoverySeed(t *testing.T, origin string, models []string, fetchedAt time.Time) {
	t.Helper()
	croliDiscoveryMu.Lock()
	defer croliDiscoveryMu.Unlock()
	croliDiscoveryCache[origin] = croliDiscovered{models: models, fetchedAt: fetchedAt}
}

// P1: discovery must refuse a metadata/LAN target through the SSRF guard,
// even though the URL carries a bearer key — the same guard the chat lane
// obeys. The error must surface as proxy.ErrSSRFBlocked, not a dial
// timeout: a blocked dial fails fast, a dialled one would hang or leak.
func TestFetchCroliModelsBlockedForMetadataIP(t *testing.T) {
	t.Setenv("ALLOW_PRIVATE_NETWORKING", "")
	_, err := providers.FetchCroliModels(proxy.WithAllowLoopback(context.Background()), croliDiscoveryClient, "http://169.254.169.254", "bridge-key")
	if err == nil {
		t.Fatal("expected the metadata IP to be refused")
	}
	if !errors.Is(err, proxy.ErrSSRFBlocked) {
		t.Fatalf("error = %v, want it to wrap proxy.ErrSSRFBlocked", err)
	}
}

// P2a: a failed fetch is a negative entry — a dead bridge is dialled once
// per negative window, not on every page view.
func TestCroliDiscoveryNegativeCache(t *testing.T) {
	var hits int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":"down"}`))
	}))
	defer ts.Close()

	pruneCroliDiscoveryCache()
	defer pruneCroliDiscoveryCache()
	h := croliTestHandler()
	creds := croliConnCreds{origin: ts.URL, key: "k"}
	if got := h.croliModelsForOrigin(context.Background(), creds); got != nil {
		t.Fatalf("first read = %v, want nil", got)
	}
	if got := h.croliModelsForOrigin(context.Background(), creds); got != nil {
		t.Fatalf("second read = %v, want nil from the negative entry", got)
	}
	if hits != 1 {
		t.Fatalf("upstream hits = %d, want 1 (second read must not re-dial)", hits)
	}
}

// P3: an expired entry whose bridge is now down still serves its stale
// catalogue instead of blanking the page, and the failure is not retried
// inside the negative window.
func TestCroliDiscoveryStaleWhileRevalidate(t *testing.T) {
	var hits int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":"down"}`))
	}))
	defer ts.Close()

	pruneCroliDiscoveryCache()
	defer pruneCroliDiscoveryCache()
	croliDiscoverySeed(t, ts.URL, []string{"old-model"}, time.Now().Add(-6*time.Minute))

	h := croliTestHandler()
	creds := croliConnCreds{origin: ts.URL, key: "k"}
	if got := h.croliModelsForOrigin(context.Background(), creds); len(got) != 1 || got[0] != "old-model" {
		t.Fatalf("first read = %v, want the stale catalogue", got)
	}
	if got := h.croliModelsForOrigin(context.Background(), creds); len(got) != 1 || got[0] != "old-model" {
		t.Fatalf("second read = %v, want the stale catalogue from the negative entry", got)
	}
	if hits != 1 {
		t.Fatalf("upstream hits = %d, want 1 (one re-attempt, then the negative window holds)", hits)
	}
}

// P2b: concurrent misses for one origin collapse into a single upstream
// fetch (singleflight), so a burst of page loads fans out to one dial.
func TestCroliDiscoverySingleflight(t *testing.T) {
	var hits int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		time.Sleep(150 * time.Millisecond)
		_, _ = w.Write([]byte(`{"data":[{"id":"m1"}]}`))
	}))
	defer ts.Close()

	pruneCroliDiscoveryCache()
	defer pruneCroliDiscoveryCache()
	h := croliTestHandler()
	creds := croliConnCreds{origin: ts.URL, key: "k"}

	const callers = 10
	results := make([][]string, callers)
	var wg sync.WaitGroup
	for i := range callers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = h.croliModelsForOrigin(context.Background(), creds)
		}(i)
	}
	wg.Wait()
	for i, got := range results {
		if len(got) != 1 || got[0] != "m1" {
			t.Fatalf("caller %d got %v, want [m1]", i, got)
		}
	}
	if hits != 1 {
		t.Fatalf("upstream hits = %d, want 1 (singleflight collapse)", hits)
	}
}

// P2e: the aggregate only discovers croli when the caller asked for every
// provider or for croli itself. The handler canonicalizes aliases
// (e.g. "cr" -> "croli") before this check, so only canonical ids appear
// here.
func TestShouldDiscoverCroli(t *testing.T) {
	tests := []struct {
		onlyProvider string
		want         bool
	}{
		{"", true},
		{"croli", true},
		{"openai", false},
		{"free-pi", false},
	}
	for _, tt := range tests {
		if got := shouldDiscoverCroli(tt.onlyProvider); got != tt.want {
			t.Errorf("shouldDiscoverCroli(%q) = %v, want %v", tt.onlyProvider, got, tt.want)
		}
	}
}

// P4: pruning one origin leaves the other bridges' entries alone, and
// pruning an unknown or empty origin is a no-op.
func TestPruneCroliDiscoveryCacheForOrigin(t *testing.T) {
	pruneCroliDiscoveryCache()
	defer pruneCroliDiscoveryCache()
	now := time.Now()
	croliDiscoverySeed(t, "http://a:8088", []string{"m1"}, now)
	croliDiscoverySeed(t, "http://b:8088", []string{"m2"}, now)

	pruneCroliDiscoveryCacheForOrigin("http://a:8088")
	if _, ok := croliDiscoveryCached(t, "http://a:8088"); ok {
		t.Fatal("pruned origin is still cached")
	}
	if got, ok := croliDiscoveryCached(t, "http://b:8088"); !ok || len(got) != 1 || got[0] != "m2" {
		t.Fatalf("untouched origin = %v (ok=%v), want [m2]", got, ok)
	}
	pruneCroliDiscoveryCacheForOrigin("http://missing:8088")
	pruneCroliDiscoveryCacheForOrigin("")
	if _, ok := croliDiscoveryCached(t, "http://b:8088"); !ok {
		t.Fatal("pruning an unknown origin dropped an unrelated entry")
	}
}

// P4: an edit prunes the old and the new bridge origin, nothing else; when
// neither origin can be determined the whole cache is dropped instead of
// risking a stale catalogue.
func TestPruneCroliDiscoveryCacheForConnection(t *testing.T) {
	pruneCroliDiscoveryCache()
	defer pruneCroliDiscoveryCache()
	now := time.Now()
	croliDiscoverySeed(t, "http://old:8088", []string{"m1"}, now)
	croliDiscoverySeed(t, "http://new:8088", []string{"m2"}, now)
	croliDiscoverySeed(t, "http://other:8088", []string{"m3"}, now)

	existing := fakeCroliConn(`{"apiKey":"k","providerSpecificData":{"baseUrl":"http://old:8088"}}`)
	pruneCroliDiscoveryCacheForConnection(existing, `{"apiKey":"k","providerSpecificData":{"baseUrl":"http://new:8088"}}`)
	if _, ok := croliDiscoveryCached(t, "http://old:8088"); ok {
		t.Fatal("old origin is still cached after the edit")
	}
	if _, ok := croliDiscoveryCached(t, "http://new:8088"); ok {
		t.Fatal("new origin is still cached after the edit")
	}
	if _, ok := croliDiscoveryCached(t, "http://other:8088"); !ok {
		t.Fatal("an unrelated origin was pruned by the edit")
	}

	pruneCroliDiscoveryCacheForConnection(fakeCroliConn(`{"apiKey":"k"}`), `not-json`)
	if _, ok := croliDiscoveryCached(t, "http://other:8088"); ok {
		t.Fatal("undeterminable origins must fall back to a full wipe")
	}
}
