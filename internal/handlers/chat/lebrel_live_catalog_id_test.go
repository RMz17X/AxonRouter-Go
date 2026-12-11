package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"axonrouter/proxy/internal/handlers/shared"
	"axonrouter/proxy/internal/models"
	"axonrouter/proxy/internal/providers"
)

// The live catalogue and the listing's own lookup must speak the same id.
//
// The listing composes the published id from the BARE model id and then looks
// the live entry up by that same bare id. A live catalogue that carried the
// upstream's wire id ("lebrel/<model>") therefore never matched: the model
// published, but its live capabilities (limits, flags) were silently dropped.
//
// This pins the composition itself, so a catalogue that changes shape again
// fails here instead of quietly losing the live data on the page.
func TestLebrelLiveCatalogIDMatchesTheListingLookup(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	conn := &models.ProviderConnection{ID: "conn-lebrel-live-lookup", Provider: providers.LebrelID}
	cd := &shared.ConnectionData{BaseURL: srv.URL + "/v1/chat/completions", APIKey: "bridge-key"}

	live := h.resolveLiveCatalog(context.Background(), conn, cd, providers.LebrelID)
	if len(live) != 1 {
		t.Fatalf("resolveLiveCatalog(lebrel) = %v, want one entry", idsOf(live))
	}

	// The listing looks the live entry up by the bare model id it composed
	// from the live catalogue. This is the lookup appendConnectionModels
	// performs, reproduced here so the contract is pinned on both sides.
	liveByID := map[string]LiveModel{}
	for _, entry := range live {
		liveByID[entry.ID] = entry
	}
	published := providers.ComposeModelID(providers.LebrelID, live[0].ID)
	if published != "lebrel/deepseek-v4.1-flash-uncensored" {
		t.Errorf("published id = %q, want %q", published, "lebrel/deepseek-v4.1-flash-uncensored")
	}
	if _, ok := liveByID[live[0].ID]; !ok {
		t.Errorf("the live entry %q is not reachable by its own id", live[0].ID)
	}
}
