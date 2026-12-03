package dashboard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"axonrouter/proxy/internal/models"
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

	got, err := fetchCroliModels(context.Background(), croliConnCreds{origin: ts.URL, key: "bridge-key"})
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

	got, err := fetchCroliModels(context.Background(), croliConnCreds{origin: ts.URL, key: "k"})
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

	if _, err := fetchCroliModels(context.Background(), croliConnCreds{origin: ts.URL, key: "k"}); err == nil {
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
