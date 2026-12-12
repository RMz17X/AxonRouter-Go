package providers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFetchLebrelModelsOpenAIShape(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != LebrelModelsPath {
			t.Errorf("path = %q, want %q", r.URL.Path, LebrelModelsPath)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer bridge-key" {
			t.Errorf("Authorization = %q", got)
		}
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"lebrel/deepseek-v4.1-flash-uncensored"}]}`))
	}))
	defer ts.Close()

	got, err := FetchLebrelModels(context.Background(), ts.URL, "bridge-key", http.DefaultClient)
	if err != nil {
		t.Fatalf("FetchLebrelModels: %v", err)
	}
	if len(got) != 1 || got[0] != "lebrel/deepseek-v4.1-flash-uncensored" {
		t.Fatalf("models = %v", got)
	}
}

func TestFetchLebrelModelsPlainShape(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"models":["m1","m2"]}`))
	}))
	defer ts.Close()

	got, err := FetchLebrelModels(context.Background(), ts.URL, "k", http.DefaultClient)
	if err != nil {
		t.Fatalf("FetchLebrelModels: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("models = %v", got)
	}
}

// An operator may paste the chat route; discovery pins its own path. A route
// a pastes must never change what the discovery request asks for.
func TestFetchLebrelModelsTrimsRouteAndRefuses(t *testing.T) {
	var paths []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
	}))
	defer ts.Close()

	if _, err := FetchLebrelModels(context.Background(), ts.URL+"/v1/chat/completions", "k", http.DefaultClient); err == nil {
		t.Fatal("expected the 401 to surface")
	}
	if len(paths) != 1 || paths[0] != LebrelModelsPath {
		t.Fatalf("paths = %v, want [%s]", paths, LebrelModelsPath)
	}

	if _, err := FetchLebrelModels(context.Background(), "", "k", http.DefaultClient); err == nil {
		t.Error("an empty origin must be refused, not dialled")
	}
}

// A nil client must be refused, not dereferenced: the caller owns the
// transport (providers cannot build the SSRF-guarded one), so a missing
// client is a programming error that must surface as an error.
func TestFetchLebrelModelsRefusesNilClient(t *testing.T) {
	if _, err := FetchLebrelModels(context.Background(), "http://127.0.0.1:8897", "k", nil); err == nil {
		t.Error("a nil client must be refused, not dialled")
	}
}

// The provider is inert until an operator adds a connection: the registry
// carries no base URL, so nothing dials a bridge nobody pointed at.
func TestLebrelRegistryHasNoDefaultBaseURL(t *testing.T) {
	cfg, ok := KnownProviders[LebrelID]
	if !ok {
		t.Fatal("lebrel must be registered in KnownProviders")
	}
	if cfg.BaseURL != "" {
		t.Errorf("lebrel must not carry a default BaseURL, got %q", cfg.BaseURL)
	}
	if !cfg.LocalByDesign {
		t.Error("lebrel is a self-hosted bridge: its dial must be loopback-allowed")
	}
	if cfg.AuthScheme != "bearer" {
		t.Errorf("AuthScheme = %q, want bearer", cfg.AuthScheme)
	}
}

// The registry entry is what the dashboard renders, so it must carry the
// display metadata the other bridge providers carry.
func TestLebrelRegistryEntry(t *testing.T) {
	meta, ok := ProviderRegistry[LebrelID]
	if !ok {
		t.Fatal("lebrel must be registered in ProviderRegistry")
	}
	if meta.ID != LebrelID {
		t.Errorf("ID = %q, want %q", meta.ID, LebrelID)
	}
	if meta.Alias != LebrelAlias {
		t.Errorf("Alias = %q, want %q", meta.Alias, LebrelAlias)
	}
	if meta.AuthType != AuthTypeSessions {
		t.Errorf("AuthType = %q, want %q — the credential is a browser session, not a pasted key", meta.AuthType, AuthTypeSessions)
	}
	if len(meta.ServiceKinds) == 0 || meta.ServiceKinds[0] != "llm" {
		t.Errorf("ServiceKinds = %v, want [llm]", meta.ServiceKinds)
	}
	if meta.Notice == nil || meta.Notice.Text == "" {
		t.Error("lebrel must carry a notice: the bridge needs an explanation")
	}
}

// The alias must resolve to the provider, and the provider must not be
// reachable through any other provider's alias.
func TestLebrelAliasResolves(t *testing.T) {
	if got := ResolveAlias(LebrelAlias); got != LebrelID {
		t.Errorf("ResolveAlias(%q) = %q, want %q", LebrelAlias, got, LebrelID)
	}
	if got := ResolveAlias(LebrelID); got != LebrelID {
		t.Errorf("ResolveAlias(%q) = %q, want %q", LebrelID, got, LebrelID)
	}
	// Provider isolation: no sibling provider's alias may point at lebrel.
	for alias, canonical := range ProviderAliasMap {
		if canonical == LebrelID && alias != LebrelAlias {
			t.Errorf("alias %q also resolves to lebrel", alias)
		}
	}
}

// The catalogue carries the three uncensored chat models the bridge serves,
// plus the native lane's picture model.
func TestLebrelModelCatalog(t *testing.T) {
	want := []string{
		"lebrel/deepseek-v4.1-flash-uncensored",
		"lebrel/glm-5.3-flash-uncensored",
		"lebrel/qwen3.8-27b-uncensored",
		"lebrel/picture",
	}
	models := GetProviderModels(LebrelID)
	if len(models) != len(want) {
		t.Fatalf("GetProviderModels(%q) = %v, want %v", LebrelID, models, want)
	}
	for i, m := range want {
		if models[i] != m {
			t.Errorf("model %d = %q, want %q", i, models[i], m)
		}
	}
	// The alias must reach the same catalogue.
	if got := GetProviderModels(LebrelAlias); len(got) != len(want) {
		t.Errorf("GetProviderModels(%q) = %v, want the same %d models", LebrelAlias, got, len(want))
	}
	// The picture model is an image model, so the LLM list keeps it out.
	if got := GetProviderModelKind(LebrelID, "picture"); got != "image" {
		t.Errorf("GetProviderModelKind(%q, picture) = %q, want image", LebrelID, got)
	}
	if got := GetProviderModelKind(LebrelAlias, "picture"); got != "image" {
		t.Errorf("GetProviderModelKind(%q, picture) = %q, want image — the alias must resolve", LebrelAlias, got)
	}
	// The two listing paths hand the id over in different shapes: the static
	// catalogue dump passes the registry id verbatim, the per-connection path
	// strips the provider prefix first. Both spellings must resolve to the
	// same kind, or the picture model leaks into the LLM list on one of them.
	if got := GetProviderModelKind(LebrelID, "lebrel/picture"); got != "image" {
		t.Errorf("GetProviderModelKind(%q, lebrel/picture) = %q, want image", LebrelID, got)
	}
}
