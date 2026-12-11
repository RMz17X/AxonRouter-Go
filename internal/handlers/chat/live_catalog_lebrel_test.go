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

// A hung bridge must not park the live-catalog flight without end. The
// flight context is detached (WithoutCancel), so the lebrel fetch's own
// 1-second bound is the only thing standing between /v1/models and a bridge
// that accepts a connection and then never answers.
//
// The lower bound matters as much as the upper one: it proves the request
// actually went out to the loopback bridge and waited for the timeout,
// rather than failing fast on the SSRF guard (which would also return
// quickly, but for the wrong reason — a blocked loopback dial).
func TestResolveLiveCatalogLebrelHungBridgeIsBounded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()

	h := NewChatHandler(nil)
	conn := &models.ProviderConnection{ID: "conn-lebrel-hang-b1", Provider: providers.LebrelID}
	connData := &shared.ConnectionData{APIKey: "bridge-key", BaseURL: srv.URL}

	start := time.Now()
	got := h.resolveLiveCatalog(context.Background(), conn, connData, providers.LebrelID)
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

// TestResolveLiveCatalogLebrel proves /v1/models serves the bridge's catalogue
// for a lebrel connection: the bridge root comes from the connection's base
// URL, the bridge key travels as the Bearer token, and a route pasted into
// the stored URL is trimmed back to /v1/models.
func TestResolveLiveCatalogLebrel(t *testing.T) {
	var gotPath, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"lebrel/deepseek-v4.1-flash-uncensored"}]}`))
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
	conn := &models.ProviderConnection{ID: "conn-lebrel-live-test"}
	cd := &shared.ConnectionData{BaseURL: srv.URL + "/v1/chat/completions", APIKey: "bridge-key"}

	// The bridge serves its wire id ("lebrel/<model>"), but the live catalog
	// publishes it BARE, the way the registry catalogue stores it: the
	// listing composes "<alias>/<id>", so a prefixed live entry would be
	// published doubled and would never match the by-id lookup the listing
	// builds over the live catalogue.
	got := h.resolveLiveCatalog(context.Background(), conn, cd, providers.LebrelID)
	if len(got) != 1 || got[0].ID != "deepseek-v4.1-flash-uncensored" {
		t.Fatalf("resolveLiveCatalog(lebrel) = %v, want [deepseek-v4.1-flash-uncensored]", idsOf(got))
	}
	if gotPath != providers.LebrelModelsPath {
		t.Errorf("bridge path = %q, want %q", gotPath, providers.LebrelModelsPath)
	}
	if gotAuth != "Bearer bridge-key" {
		t.Errorf("Authorization = %q, want %q", gotAuth, "Bearer bridge-key")
	}
	if got[0].Name != "deepseek-v4.1-flash-uncensored" {
		t.Errorf("model Name = %q, want the bare id", got[0].Name)
	}

	// A second call answers from the cache without re-dialling the bridge.
	gotAgain := h.resolveLiveCatalog(context.Background(), conn, cd, providers.LebrelID)
	if len(gotAgain) != 1 {
		t.Fatalf("cached resolveLiveCatalog(lebrel) = %v", idsOf(gotAgain))
	}
}

// A lebrel connection with neither a bridge URL nor a session account has
// no upstream to dial: the honest failure is that sentence, not a dial to an
// empty host.
//
// A connection that DOES carry session accounts is the native lane: the
// gateway talks to lebrel.ai itself, so it needs no bridge URL.
func TestLebrelConnectionNeedsBridgeURL(t *testing.T) {
	h := NewChatHandler(nil)
	if _, err := h.getProviderConfig(providers.LebrelID, nil); err == nil {
		t.Error("a lebrel connection without a bridge URL must be refused")
	}
	if _, err := h.getProviderConfig(providers.LebrelAlias, nil); err == nil {
		t.Error("the lb alias must reach the same guard")
	}
	native := &ConnectionData{
		ProviderSpecificData: map[string]any{
			"lebrelAccounts": []any{map[string]any{"email": "a@example.com"}},
		},
	}
	if _, err := h.getProviderConfig(providers.LebrelID, native); err != nil {
		t.Errorf("a native lebrel connection must not need a bridge URL: %v", err)
	}
}
