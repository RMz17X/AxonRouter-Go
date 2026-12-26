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
	if got, want := cfg.BaseURL, FreePiChatURL; got != want {
		t.Errorf("baseURL = %q, want %q", got, want)
	}
	// The OpenAI forwarder dials BaseURL verbatim, so the lane path has to be on
	// it: registering the bare root answered 404 live (2026-11-30).
	if !strings.HasSuffix(cfg.BaseURL, "/v1/chat/completions") {
		t.Errorf("baseURL %q must carry the /v1/chat/completions path", cfg.BaseURL)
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

// TestFreePiCapabilities pins the limits and dialect the CLI publishes for its
// seats: the CONTEXT_WINDOWS map wins over the family rule, the deepseek-v4.1
// family rule fills the bare id, unlisted seats get UNKNOWN_MODEL_WINDOW, and —
// the reason the short-circuit exists — no free-pi id inherits the thinking
// format of the family its name comes from.
func TestFreePiCapabilities(t *testing.T) {
	tests := []struct {
		name       string
		model      string
		wantCtx    int
		wantVision bool
	}{
		{name: "explicit map entry", model: "particle", wantCtx: 850000, wantVision: true},
		{name: "deepseek v4.1 family rule", model: "deepseek-v4.1-flash", wantCtx: 850000, wantVision: true},
		{name: "explicit entry beats the family rule", model: "deepseek-v4.1-flash-1017-ultrafast", wantCtx: 200000, wantVision: true},
		{name: "smallest advertised window", model: "gpt-oss-20b", wantCtx: 131072, wantVision: false},
		{name: "qwen window", model: "qwen3.7-flash", wantCtx: 185000, wantVision: true},
		{name: "solar mini raised window", model: "solar-mini-4", wantCtx: 445000, wantVision: false},
		{name: "claude opus window and vision", model: "claude-opus-5.6", wantCtx: 850000, wantVision: true},
		{name: "gpt-6.3 astra window and vision", model: "gpt-6.3-astra", wantCtx: 195000, wantVision: true},
		{name: "savant long context window", model: "savant-1.4", wantCtx: 3400000, wantVision: false},
		{name: "unlisted seat gets the unknown-model default", model: "solar-pro-4", wantCtx: 262144, wantVision: false},
		{name: "provider prefix is stripped first", model: "free-pi/particle", wantCtx: 850000, wantVision: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := GetCapabilitiesForModel("free-pi", tt.model)
			if got.ContextWindow != tt.wantCtx {
				t.Errorf("ContextWindow = %d, want %d", got.ContextWindow, tt.wantCtx)
			}
			if got.Vision != tt.wantVision {
				t.Errorf("Vision = %v, want %v", got.Vision, tt.wantVision)
			}
			if got.MaxOutput != freePiMaxOutput {
				t.Errorf("MaxOutput = %d, want %d", got.MaxOutput, freePiMaxOutput)
			}
			if !got.Reasoning {
				t.Error("Reasoning = false, want true (the CLI marks every seat reasoning)")
			}
			if got.ThinkingFormat != "" {
				t.Errorf("ThinkingFormat = %q, want empty: a free-pi seat must not inherit the wire dialect of the family its id is named after", got.ThinkingFormat)
			}
		})
	}

	// The alias resolves to the same block.
	if got := GetCapabilitiesForModel("fp", "particle"); got.ContextWindow != 850000 || !got.Vision {
		t.Errorf("fp/particle = (ctx=%d, vision=%v), want (850000, true)", got.ContextWindow, got.Vision)
	}
}
