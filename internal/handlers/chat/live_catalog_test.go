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

func TestExpandKiroVariants(t *testing.T) {
	tests := []struct {
		name    string
		upID    string
		wantIDs []string
	}{
		{
			name:    "auto skips agentic variants",
			upID:    "auto",
			wantIDs: []string{"auto", "auto-thinking"},
		},
		{
			name:    "regular model expands to four variants",
			upID:    "claude-sonnet-4",
			wantIDs: []string{"claude-sonnet-4", "claude-sonnet-4-thinking", "claude-sonnet-4-agentic", "claude-sonnet-4-thinking-agentic"},
		},
		{
			name:    "synthetic suffix is stripped first",
			upID:    "claude-sonnet-4-thinking-agentic",
			wantIDs: []string{"claude-sonnet-4", "claude-sonnet-4-thinking", "claude-sonnet-4-agentic", "claude-sonnet-4-thinking-agentic"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := expandKiroVariants(tt.upID, "Kiro x", 200000)
			if len(got) != len(tt.wantIDs) {
				t.Fatalf("expandKiroVariants(%q) returned %d variants (%v), want %d", tt.upID, len(got), idsOf(got), len(tt.wantIDs))
			}
			for i, want := range tt.wantIDs {
				if got[i].ID != want {
					t.Errorf("variant %d = %q, want %q (all: %v)", i, got[i].ID, want, idsOf(got))
				}
			}
			if got[0].ContextLength != 200000 {
				t.Errorf("expected context length 200000, got %d", got[0].ContextLength)
			}
		})
	}
}

func TestKiroDisplayName(t *testing.T) {
	tests := []struct {
		name   string
		model  string
		id     string
		rate   float64
		expect string
	}{
		{name: "rate 1 omits multiplier", model: "Sonnet", id: "claude-sonnet-4", rate: 1, expect: "Kiro Sonnet"},
		{name: "custom rate is shown", model: "Sonnet", id: "claude-sonnet-4", rate: 2.5, expect: "Kiro Sonnet (2.5x credit)"},
		{name: "falls back to id", model: "", id: "auto", rate: 1, expect: "Kiro auto"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := kiroDisplayName(tt.model, tt.id, tt.rate); got != tt.expect {
				t.Errorf("kiroDisplayName(%q, %q, %v) = %q, want %q", tt.model, tt.id, tt.rate, got, tt.expect)
			}
		})
	}
}

func TestParseGrokCLILiveModels(t *testing.T) {
	tests := []struct {
		name string
		body string
		want []LiveModel
	}{
		{
			name: "data envelope",
			body: `{"data":[{"id":"grok-build","context_length":300000},{"model_id":"grok-4.7"}]}`,
			want: []LiveModel{
				{ID: "grok-build", ContextLength: 300000, MaxOutput: 64000},
				{ID: "grok-4.7"},
			},
		},
		{
			name: "bare array",
			body: `[{"id":"grok-4.5-high","maxOutputTokens":8000}]`,
			want: []LiveModel{{ID: "grok-4.5-high", MaxOutput: 8000}},
		},
		{
			name: "object map keyed by id",
			body: `{"grok-4.6":{"contextWindow":128000}}`,
			want: []LiveModel{{ID: "grok-4.6", ContextLength: 128000}},
		},
		{
			name: "duplicates collapse",
			body: `{"data":[{"id":"grok-4.5"},{"id":"grok-4.5"}]}`,
			want: []LiveModel{{ID: "grok-4.5"}},
		},
		{
			name: "unparseable body yields nothing",
			body: `not-json`,
			want: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseGrokCLILiveModels([]byte(tt.body))
			if len(got) != len(tt.want) {
				t.Fatalf("parseGrokCLILiveModels(%s) = %v, want %v", tt.body, idsOf(got), idsOf(tt.want))
			}
			for i := range tt.want {
				if got[i].ID != tt.want[i].ID {
					t.Errorf("model %d id = %q, want %q", i, got[i].ID, tt.want[i].ID)
				}
				if got[i].ContextLength != tt.want[i].ContextLength {
					t.Errorf("model %d contextLength = %d, want %d", i, got[i].ContextLength, tt.want[i].ContextLength)
				}
				if got[i].MaxOutput != tt.want[i].MaxOutput {
					t.Errorf("model %d maxOutput = %d, want %d", i, got[i].MaxOutput, tt.want[i].MaxOutput)
				}
			}
		})
	}
}

func TestKiroRegion(t *testing.T) {
	tests := []struct {
		profileArn string
		want       string
	}{
		{profileArn: "arn:aws:codewhisperer:eu-west-1:123456789012:profile/ABC", want: "eu-west-1"},
		{profileArn: "", want: kiroDefaultRegion},
		{profileArn: "not-an-arn", want: kiroDefaultRegion},
	}
	for _, tt := range tests {
		if got := kiroRegion(tt.profileArn); got != tt.want {
			t.Errorf("kiroRegion(%q) = %q, want %q", tt.profileArn, got, tt.want)
		}
	}
}

func idsOf(models []LiveModel) []string {
	out := make([]string, 0, len(models))
	for _, m := range models {
		out = append(out, m.ID)
	}
	return out
}

func TestLiveCatalogStoreNegativeWithTTL(t *testing.T) {
	key := "test-neg-ttl-key"
	liveCatalogStoreNegativeWithTTL(key, 24*time.Hour)

	liveCatalogStore.mu.RLock()
	entry, ok := liveCatalogStore.entries[key]
	liveCatalogStore.mu.RUnlock()

	if !ok {
		t.Fatal("expected entry to exist in liveCatalogStore")
	}
	if time.Until(entry.expiresAt) < 23*time.Hour {
		t.Errorf("expected expiresAt to be ~24h in the future, got %v", time.Until(entry.expiresAt))
	}

	// Calling normal liveCatalogStoreNegative should not lower the 24h expiration
	liveCatalogStoreNegative(key)

	liveCatalogStore.mu.RLock()
	entry2, _ := liveCatalogStore.entries[key]
	liveCatalogStore.mu.RUnlock()

	if time.Until(entry2.expiresAt) < 23*time.Hour {
		t.Errorf("liveCatalogStoreNegative must not overwrite longer TTL, got %v", time.Until(entry2.expiresAt))
	}
}

// TestResolveLiveCatalogCroli proves /v1/models serves the bridge's catalogue
// for a croli connection: the bridge root comes from the connection's base URL,
// the bridge key travels as the Bearer token, and a route pasted into the
// stored URL is trimmed back to /v1/models.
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
