package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"axonrouter/proxy/internal/handlers/shared"
	"axonrouter/proxy/internal/models"
	"axonrouter/proxy/internal/providers"
)

// B1: a hung bridge must not park the live-catalog flight without end. The
// flight context is detached (WithoutCancel), so the croli fetch's own
// 1-second bound is the only thing standing between /v1/models and a bridge
// that accepts a connection and then never answers. The resolve must return
// promptly (nil, falling back to the static registry) instead of hanging.
//
// The lower bound matters as much as the upper one: it proves the request
// actually went out to the loopback bridge and waited for the timeout,
// rather than failing fast on the SSRF guard (which would also return
// quickly, but for the wrong reason — a blocked loopback dial).
func TestResolveLiveCatalogCroliHungBridgeIsBounded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()

	h := NewChatHandler(nil)
	conn := &models.ProviderConnection{ID: "conn-croli-hang-b1", Provider: providers.CroliID}
	connData := &shared.ConnectionData{APIKey: "bridge-key", BaseURL: srv.URL}

	start := time.Now()
	got := h.resolveLiveCatalog(context.Background(), conn, connData, providers.CroliID)
	elapsed := time.Since(start)

	if got != nil {
		t.Fatalf("resolveLiveCatalog = %v, want nil (hung bridge must fail, not serve)", got)
	}
	if elapsed < 800*time.Millisecond {
		t.Fatalf("resolveLiveCatalog took %v, want >= 800ms (the 1s fetch bound must actually fire)", elapsed)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("resolveLiveCatalog took %v, want < 5s (hung bridge must not park the flight)", elapsed)
	}
}

// TestResolveLiveCatalogCroli proves /v1/models serves the bridge's catalogue
// for a croli connection: the bridge root comes from the connection's base URL,
// the bridge key travels as the Bearer token, and a route pasted into the
// stored URL is trimmed back to /v1/models. (Restored from live_catalog_test.go
// — the branch had dropped it when the croli tests moved to this file.)
func TestResolveLiveCatalogCroli(t *testing.T) {
	var gotPath, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"glm-5.3-flash"},{"id":"deepseek-v4.1-flash"}]}`))
	}))
	defer srv.Close()

	// resolveLiveCatalog caches process-wide; clear the entries afterwards so
	// no other test can observe this bridge's catalogue.
	t.Cleanup(func() {
		liveCatalogStore.mu.Lock()
		liveCatalogStore.entries = make(map[string]liveCatalogEntry)
		liveCatalogStore.mu.Unlock()
	})

	h := &ChatHandler{Client: srv.Client()}
	conn := &models.ProviderConnection{ID: "conn-croli-live-test"}
	cd := &shared.ConnectionData{BaseURL: srv.URL + "/v1/chat/completions", APIKey: "bridge-key"}

	got := h.resolveLiveCatalog(context.Background(), conn, cd, providers.CroliID)
	if len(got) != 2 || got[0].ID != "glm-5.3-flash" || got[1].ID != "deepseek-v4.1-flash" {
		t.Fatalf("resolveLiveCatalog(croli) = %v, want [glm-5.3-flash deepseek-v4.1-flash]", idsOf(got))
	}
	if gotPath != providers.CroliModelsPath {
		t.Errorf("bridge path = %q, want %q", gotPath, providers.CroliModelsPath)
	}
	if gotAuth != "Bearer bridge-key" {
		t.Errorf("Authorization = %q, want %q", gotAuth, "Bearer bridge-key")
	}
	if got[0].Name != "glm-5.3-flash" {
		t.Errorf("model Name = %q, want the id", got[0].Name)
	}

	// A second call answers from the cache without re-dialling the bridge.
	gotAgain := h.resolveLiveCatalog(context.Background(), conn, cd, providers.CroliID)
	if len(gotAgain) != 2 {
		t.Fatalf("cached resolveLiveCatalog(croli) = %v", idsOf(gotAgain))
	}
}
