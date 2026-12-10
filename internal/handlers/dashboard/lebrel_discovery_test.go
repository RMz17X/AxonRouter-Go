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

func lebrelTestHandler() *DashboardHandler {
	// Discovery only needs a nil-safe Repo path: with no store it answers
	// empty, which the aggregate treats as "no models".
	return &DashboardHandler{}
}

func TestFetchLebrelModelsOpenAIShape(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			t.Errorf("path = %q, want /v1/models", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer bridge-key" {
			t.Errorf("Authorization = %q", got)
		}
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"lebrel/deepseek-v4.1-flash-uncensored"}]}`))
	}))
	defer ts.Close()

	got, err := providers.FetchLebrelModels(context.Background(), ts.URL, "bridge-key", http.DefaultClient)
	if err != nil {
		t.Fatalf("fetchLebrelModels: %v", err)
	}
	if len(got) != 1 || got[0] != "lebrel/deepseek-v4.1-flash-uncensored" {
		t.Fatalf("models = %v", got)
	}
}

func TestFetchLebrelModelsRefusal(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
	}))
	defer ts.Close()

	if _, err := providers.FetchLebrelModels(context.Background(), ts.URL, "k", http.DefaultClient); err == nil {
		t.Fatal("expected the refusal to surface as an error")
	}
}

func TestLebrelDiscoveryUnionAcrossBridges(t *testing.T) {
	a := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"shared"},{"id":"only-a"}]}`))
	}))
	defer a.Close()
	b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"shared"},{"id":"only-b"}]}`))
	}))
	defer b.Close()

	// Two origins, one catalogue: the union, deduplicated, in first-seen order.
	got := lebrelDiscoveryUnionForTest(t, a.URL, b.URL)
	if len(got) != 3 {
		t.Fatalf("union = %v, want 3 unique ids", got)
	}
}

func TestLebrelDiscoverySurvivesOneDeadBridge(t *testing.T) {
	alive := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"m1"}]}`))
	}))
	defer alive.Close()
	dead := "http://127.0.0.1:1" // nothing listens here

	got := lebrelDiscoveryUnionForTest(t, dead, alive.URL)
	if len(got) != 1 || got[0] != "m1" {
		t.Fatalf("union = %v, want the live bridge's models", got)
	}
}

func TestLebrelDiscoveryCacheHitsOrigin(t *testing.T) {
	var hits int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		_, _ = w.Write([]byte(`{"data":[{"id":"m1"}]}`))
	}))
	defer ts.Close()

	pruneLebrelDiscoveryCache()
	creds := lebrelConnCreds{origin: ts.URL, key: "k"}
	ctx := context.Background()
	h := lebrelTestHandler()
	first := h.lebrelModelsForOrigin(ctx, creds)
	second := h.lebrelModelsForOrigin(ctx, creds)
	if hits != 1 {
		t.Fatalf("upstream hits = %d, want 1 (second read must come from the cache)", hits)
	}
	if len(first) != 1 || len(second) != 1 {
		t.Fatalf("models = %v / %v", first, second)
	}
	pruneLebrelDiscoveryCache()
}

func TestLebrelConnCredsFromShapes(t *testing.T) {
	tests := []struct {
		name    string
		data    string
		wantOK  bool
		wantOrg string
	}{
		{"top-level baseUrl", `{"apiKey":"k","baseUrl":"http://h:8897/"}`, true, "http://h:8897"},
		{"providerSpecificData baseUrl", `{"accessToken":"k","providerSpecificData":{"baseUrl":"http://h:1"}}`, true, "http://h:1"},
		{"no url", `{"apiKey":"k"}`, false, ""},
		{"no key", `{"baseUrl":"http://h:1"}`, false, ""},
		{"garbage", `not-json`, false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := lebrelConnCredsFrom(fakeLebrelConn(tt.data))
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tt.wantOK)
			}
			if ok && got.origin != tt.wantOrg {
				t.Errorf("origin = %q, want %q", got.origin, tt.wantOrg)
			}
		})
	}
}

func lebrelDiscoveryUnionForTest(t *testing.T, origins ...string) []string {
	t.Helper()
	pruneLebrelDiscoveryCache()
	h := lebrelTestHandler()
	seen := map[string]bool{}
	out := []string{}
	for _, origin := range origins {
		for _, id := range h.lebrelModelsForOrigin(context.Background(), lebrelConnCreds{origin: origin, key: "k"}) {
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

func fakeLebrelConn(data string) *models.ProviderConnection {
	name := "bridge"
	return &models.ProviderConnection{Data: data, Name: &name}
}

func lebrelDiscoveryCached(t *testing.T, origin string) ([]string, bool) {
	t.Helper()
	lebrelDiscoveryMu.Lock()
	defer lebrelDiscoveryMu.Unlock()
	e, ok := lebrelDiscoveryCache[origin]
	return e.models, ok
}

func lebrelDiscoverySeed(t *testing.T, origin string, models []string, fetchedAt time.Time) {
	t.Helper()
	lebrelDiscoveryMu.Lock()
	defer lebrelDiscoveryMu.Unlock()
	lebrelDiscoveryCache[origin] = lebrelDiscovered{models: models, fetchedAt: fetchedAt}
}

// Discovery must refuse a metadata/LAN target through the SSRF guard, even
// though the URL carries a bearer key — the same guard the chat lane obeys.
// The error must surface as proxy.ErrSSRFBlocked, not a dial timeout: a
// blocked dial fails fast, a dialled one would hang or leak.
func TestFetchLebrelModelsBlockedForMetadataIP(t *testing.T) {
	t.Setenv("ALLOW_PRIVATE_NETWORKING", "")
	_, err := fetchLebrelModels(context.Background(), lebrelConnCreds{origin: "http://169.254.169.254", key: "bridge-key"})
	if err == nil {
		t.Fatal("expected the metadata IP to be refused")
	}
	if !errors.Is(err, proxy.ErrSSRFBlocked) {
		t.Fatalf("error = %v, want it to wrap proxy.ErrSSRFBlocked", err)
	}
}

// A failed fetch is a negative entry — a dead bridge is dialled once per
// negative window, not on every page view.
func TestLebrelDiscoveryNegativeCache(t *testing.T) {
	var hits int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":"down"}`))
	}))
	defer ts.Close()

	pruneLebrelDiscoveryCache()
	defer pruneLebrelDiscoveryCache()
	h := lebrelTestHandler()
	creds := lebrelConnCreds{origin: ts.URL, key: "k"}
	if got := h.lebrelModelsForOrigin(context.Background(), creds); got != nil {
		t.Fatalf("first read = %v, want nil", got)
	}
	if got := h.lebrelModelsForOrigin(context.Background(), creds); got != nil {
		t.Fatalf("second read = %v, want nil from the negative entry", got)
	}
	if hits != 1 {
		t.Fatalf("upstream hits = %d, want 1 (second read must not re-dial)", hits)
	}
}

// An expired entry whose bridge is now down still serves its stale catalogue
// instead of blanking the page, and the failure is not retried inside the
// negative window.
func TestLebrelDiscoveryStaleWhileRevalidate(t *testing.T) {
	var hits int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":"down"}`))
	}))
	defer ts.Close()

	pruneLebrelDiscoveryCache()
	defer pruneLebrelDiscoveryCache()
	lebrelDiscoverySeed(t, ts.URL, []string{"old-model"}, time.Now().Add(-6*time.Minute))

	h := lebrelTestHandler()
	creds := lebrelConnCreds{origin: ts.URL, key: "k"}
	if got := h.lebrelModelsForOrigin(context.Background(), creds); len(got) != 1 || got[0] != "old-model" {
		t.Fatalf("first read = %v, want the stale catalogue", got)
	}
	if got := h.lebrelModelsForOrigin(context.Background(), creds); len(got) != 1 || got[0] != "old-model" {
		t.Fatalf("second read = %v, want the stale catalogue from the negative entry", got)
	}
	if hits != 1 {
		t.Fatalf("upstream hits = %d, want 1 (one re-attempt, then the negative window holds)", hits)
	}
}

// Concurrent misses for one origin collapse into a single upstream fetch
// (singleflight), so a burst of page loads fans out to one dial.
func TestLebrelDiscoverySingleflight(t *testing.T) {
	var hits int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		time.Sleep(150 * time.Millisecond)
		_, _ = w.Write([]byte(`{"data":[{"id":"m1"}]}`))
	}))
	defer ts.Close()

	pruneLebrelDiscoveryCache()
	defer pruneLebrelDiscoveryCache()
	h := lebrelTestHandler()
	creds := lebrelConnCreds{origin: ts.URL, key: "k"}

	const callers = 10
	results := make([][]string, callers)
	var wg sync.WaitGroup
	for i := range callers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = h.lebrelModelsForOrigin(context.Background(), creds)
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

// The aggregate only discovers lebrel when the caller asked for every
// provider or for lebrel itself.
func TestShouldDiscoverLebrel(t *testing.T) {
	tests := []struct {
		onlyProvider string
		want         bool
	}{
		{"", true},
		{"lebrel", true},
		{"openai", false},
		{"croli", false},
	}
	for _, tt := range tests {
		if got := shouldDiscoverLebrel(tt.onlyProvider); got != tt.want {
			t.Errorf("shouldDiscoverLebrel(%q) = %v, want %v", tt.onlyProvider, got, tt.want)
		}
	}
}

// Pruning one origin leaves the other bridges' entries alone, and pruning an
// unknown or empty origin is a no-op.
func TestPruneLebrelDiscoveryCacheForOrigin(t *testing.T) {
	pruneLebrelDiscoveryCache()
	defer pruneLebrelDiscoveryCache()
	now := time.Now()
	lebrelDiscoverySeed(t, "http://a:8897", []string{"m1"}, now)
	lebrelDiscoverySeed(t, "http://b:8897", []string{"m2"}, now)

	pruneLebrelDiscoveryCacheForOrigin("http://a:8897")
	if _, ok := lebrelDiscoveryCached(t, "http://a:8897"); ok {
		t.Fatal("pruned origin is still cached")
	}
	if got, ok := lebrelDiscoveryCached(t, "http://b:8897"); !ok || len(got) != 1 || got[0] != "m2" {
		t.Fatalf("untouched origin = %v (ok=%v), want [m2]", got, ok)
	}
	pruneLebrelDiscoveryCacheForOrigin("http://missing:8897")
	pruneLebrelDiscoveryCacheForOrigin("")
	if _, ok := lebrelDiscoveryCached(t, "http://b:8897"); !ok {
		t.Fatal("pruning an unknown origin dropped an unrelated entry")
	}
}

// An edit prunes the old and the new bridge origin, nothing else; when
// neither origin can be determined the whole cache is dropped instead of
// risking a stale catalogue.
func TestPruneLebrelDiscoveryCacheForConnection(t *testing.T) {
	pruneLebrelDiscoveryCache()
	defer pruneLebrelDiscoveryCache()
	now := time.Now()
	lebrelDiscoverySeed(t, "http://old:8897", []string{"m1"}, now)
	lebrelDiscoverySeed(t, "http://new:8897", []string{"m2"}, now)
	lebrelDiscoverySeed(t, "http://other:8897", []string{"m3"}, now)

	existing := fakeLebrelConn(`{"apiKey":"k","providerSpecificData":{"baseUrl":"http://old:8897"}}`)
	pruneLebrelDiscoveryCacheForConnection(existing, `{"apiKey":"k","providerSpecificData":{"baseUrl":"http://new:8897"}}`)
	if _, ok := lebrelDiscoveryCached(t, "http://old:8897"); ok {
		t.Fatal("old origin is still cached after the edit")
	}
	if _, ok := lebrelDiscoveryCached(t, "http://new:8897"); ok {
		t.Fatal("new origin is still cached after the edit")
	}
	if _, ok := lebrelDiscoveryCached(t, "http://other:8897"); !ok {
		t.Fatal("an unrelated origin was pruned by the edit")
	}

	pruneLebrelDiscoveryCacheForConnection(fakeLebrelConn(`{"apiKey":"k"}`), "not-json")
	if _, ok := lebrelDiscoveryCached(t, "http://other:8897"); ok {
		t.Fatal("undeterminable origins must fall back to a full wipe")
	}
}
