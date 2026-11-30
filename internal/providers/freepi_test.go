package providers

import (
	"strings"
	"testing"
)

// TestFreePiProviderRegistration pins the three places a new provider has to
// agree: the display metadata the dashboard reads, the wire config the executor
// dials, and the catalogue the router resolves. They are separate maps, and a
// provider added to one and forgotten in another is the failure mode this test
// exists for (a picker entry that routes nowhere, or a routable id the dashboard
// never offers).
func TestFreePiProviderRegistration(t *testing.T) {
	meta, ok := ProviderRegistry["free-pi"]
	if !ok {
		t.Fatal("free-pi is missing from ProviderRegistry, so the dashboard cannot offer it")
	}
	if meta.Alias != "fp" {
		t.Errorf("registry alias = %q, want %q", meta.Alias, "fp")
	}
	if meta.Category != CategoryFreeTier {
		t.Errorf("category = %q, want %q", meta.Category, CategoryFreeTier)
	}
	if meta.AuthType != "apikey" {
		t.Errorf("authType = %q, want %q (the freepi.ai session JWT is pasted as a key)", meta.AuthType, "apikey")
	}
	if meta.ModelsFetcher == nil || meta.ModelsFetcher.Type != "freepi-free" {
		t.Fatalf("modelsFetcher = %+v, want type freepi-free", meta.ModelsFetcher)
	}
	if got, want := meta.ModelsFetcher.URL, FreePiCatalogURL; got != want {
		t.Errorf("modelsFetcher url = %q, want %q", got, want)
	}

	cfg, ok := KnownProviders["free-pi"]
	if !ok {
		t.Fatal("free-pi is missing from KnownProviders, so no request can route to it")
	}
	if got, want := cfg.BaseURL, FreePiBaseURL; got != want {
		t.Errorf("baseURL = %q, want %q", got, want)
	}
	if !strings.HasSuffix(cfg.BaseURL, "/v1") {
		t.Errorf("baseURL %q must keep the /v1 suffix the CLI's completionsBaseUrl adds", cfg.BaseURL)
	}
	if cfg.AuthHeader != "Authorization" || cfg.AuthScheme != "bearer" {
		t.Errorf("auth = %q/%q, want Authorization/bearer", cfg.AuthHeader, cfg.AuthScheme)
	}
	if cfg.NoAuth || cfg.DefaultAPIKey != "" {
		t.Error("free-pi requires the connection's token; it must not be registered as no-auth or with a baked-in key")
	}
	if got, want := cfg.StaticHeaders["x-client-version"], FreePiClientVersion; got != want {
		t.Errorf("x-client-version = %q, want %q", got, want)
	}
	if got := cfg.StaticHeaders["x-ad-context"]; got != "none" {
		t.Errorf("x-ad-context = %q, want the CLI's opt-out value \"none\"", got)
	}
}

// TestFreePiModelsRouteAndResolve covers the catalogue: every id here is what
// `free-pi/<model>` resolves against, and the alias has to reach the same list.
func TestFreePiModelsRouteAndResolve(t *testing.T) {
	if len(FreePiModels) == 0 {
		t.Fatal("FreePiModels is empty, so free-pi would route nothing")
	}

	seen := make(map[string]bool, len(FreePiModels))
	for _, id := range FreePiModels {
		if id == "" {
			t.Error("FreePiModels contains an empty id")
		}
		if seen[id] {
			t.Errorf("FreePiModels lists %q twice", id)
		}
		seen[id] = true
	}

	for _, key := range []string{"free-pi", "fp"} {
		got := GetProviderModels(key)
		if len(got) != len(FreePiModels) {
			t.Fatalf("GetProviderModels(%q) = %d models, want %d", key, len(got), len(FreePiModels))
		}
	}

	// The defence section is the CLI's second provider (free-pi-defense); those
	// ids must not leak into this catalogue.
	for _, id := range FreePiModels {
		if strings.HasPrefix(id, "abliterated") || id == "uncensored-1.2" || id == "gemma-4-uncensored" {
			t.Errorf("%q belongs to free-pi's defence section and must not be in the main catalogue", id)
		}
	}

	if canonical := ResolveAlias("fp"); canonical != "free-pi" {
		t.Errorf("ResolveAlias(\"fp\") = %q; want free-pi", canonical)
	}
}
