package providers

import (
	"strings"
	"testing"
)

// The public model id is composed once, from the published alias and the bare
// model, no matter what qualifier the catalogue entry or a legacy request
// happens to carry. Every listing, info and dashboard path builds on these two
// helpers, so pinning them pins the surfaces that call them.
func TestComposeModelID(t *testing.T) {
	tests := []struct {
		name        string
		providerKey string
		modelID     string
		want        string
	}{
		{
			name:        "lebrel catalogue id is not published doubled",
			providerKey: "lebrel",
			modelID:     "lebrel/deepseek-v4.1-flash-uncensored",
			want:        "lebrel/deepseek-v4.1-flash-uncensored",
		},
		{
			name:        "a bare lebrel model gains the published prefix",
			providerKey: "lebrel",
			modelID:     "glm-5.3-flash-uncensored",
			want:        "lebrel/glm-5.3-flash-uncensored",
		},
		{
			name:        "a legacy doubled lebrel id collapses",
			providerKey: "lebrel",
			modelID:     "lebrel/lebrel/qwen3.8-27b-uncensored",
			want:        "lebrel/qwen3.8-27b-uncensored",
		},
		{
			name:        "the lb spelling collapses to the published prefix",
			providerKey: "lb",
			modelID:     "lb/lebrel/deepseek-v4.1-flash-uncensored",
			want:        "lebrel/deepseek-v4.1-flash-uncensored",
		},
		{
			name:        "fal-ai publishes under fal without doubling",
			providerKey: "fal-ai",
			modelID:     "fal-ai/flux/dev",
			want:        "fal/flux/dev",
		},
		{
			name:        "the fal alias key produces the same id",
			providerKey: "fal",
			modelID:     "fal-ai/flux/dev",
			want:        "fal/flux/dev",
		},
		{
			name:        "a provider published verbatim does not double",
			providerKey: "nvidia",
			modelID:     "nvidia/nemotron-3-ultra-550b-a55b",
			want:        "nvidia/nemotron-3-ultra-550b-a55b",
		},
		{
			name:        "poolside publishes under ps",
			providerKey: "poolside",
			modelID:     "poolside/laguna-s-2.1",
			want:        "ps/laguna-s-2.1",
		},
		{
			name:        "a bare model keeps its provider namespace",
			providerKey: "openrouter",
			modelID:     "openai/gpt-4o-mini-tts",
			want:        "openrouter/openai/gpt-4o-mini-tts",
		},
		{
			name:        "another provider's namespace is never stripped",
			providerKey: "sumopod",
			modelID:     "gemini/gemini-3.5-flash",
			want:        "sp/gemini/gemini-3.5-flash",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ComposeModelID(tt.providerKey, tt.modelID); got != tt.want {
				t.Errorf("ComposeModelID(%q, %q) = %q, want %q", tt.providerKey, tt.modelID, got, tt.want)
			}
		})
	}
}

func TestBareModelID(t *testing.T) {
	tests := []struct {
		name        string
		providerKey string
		modelID     string
		extra       []string
		want        string
	}{
		{
			name:        "the published prefix comes off once",
			providerKey: "lebrel",
			modelID:     "lebrel/deepseek-v4.1-flash-uncensored",
			want:        "deepseek-v4.1-flash-uncensored",
		},
		{
			name:        "every legacy level comes off",
			providerKey: "lebrel",
			modelID:     "lb/lebrel/lebrel/deepseek-v4.1-flash-uncensored",
			want:        "deepseek-v4.1-flash-uncensored",
		},
		{
			name:        "a bare id passes through",
			providerKey: "lebrel",
			modelID:     "deepseek-v4.1-flash-uncensored",
			want:        "deepseek-v4.1-flash-uncensored",
		},
		{
			name:        "a connection prefix is stripped when named",
			providerKey: "lebrel",
			modelID:     "my-lebrel/lebrel/deepseek-v4.1-flash-uncensored",
			extra:       []string{"my-lebrel"},
			want:        "deepseek-v4.1-flash-uncensored",
		},
		{
			name:        "a model that merely starts with the alias is kept",
			providerKey: "lebrel",
			modelID:     "lebrelish-model",
			want:        "lebrelish-model",
		},
		{
			name:        "an empty id stays empty",
			providerKey: "lebrel",
			modelID:     "",
			want:        "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := BareModelID(tt.providerKey, tt.modelID, tt.extra...); got != tt.want {
				t.Errorf("BareModelID(%q, %q, %v) = %q, want %q", tt.providerKey, tt.modelID, tt.extra, got, tt.want)
			}
		})
	}
}

func TestPublishedAlias(t *testing.T) {
	tests := []struct {
		providerKey string
		want        string
	}{
		{"lebrel", "lebrel"},
		{"lb", "lebrel"},
		{"fal-ai", "fal"},
		{"poolside", "ps"},
		{"openai", "openai"},
	}
	for _, tt := range tests {
		t.Run(tt.providerKey, func(t *testing.T) {
			if got := PublishedAlias(tt.providerKey); got != tt.want {
				t.Errorf("PublishedAlias(%q) = %q, want %q", tt.providerKey, got, tt.want)
			}
		})
	}
}

// The registry catalogue stores some ids with their provider prefix
// (lebrel/…, fal-ai/…, nvidia/…, poolside/…) and some without. Whatever the
// static surface iterates, it must publish each model exactly once under the
// provider's published alias.
func TestProviderModelsPublishOnceUnderPublishedAlias(t *testing.T) {
	lebrelModels := GetProviderModels("lebrel")
	if len(lebrelModels) == 0 {
		t.Fatal("no lebrel catalogue models")
	}
	for _, modelID := range lebrelModels {
		got := ComposeModelID("lebrel", modelID)
		if want := "lebrel/" + BareModelID("lebrel", modelID); got != want {
			t.Errorf("ComposeModelID(lebrel, %q) = %q, want %q", modelID, got, want)
		}
		if strings.HasPrefix(BareModelID("lebrel", modelID), "lebrel/") {
			t.Errorf("BareModelID(lebrel, %q) still carries the qualifier", modelID)
		}
	}
	for _, modelID := range GetProviderModels("fal-ai") {
		if got := ComposeModelID("fal-ai", modelID); got[:4] != "fal/" {
			t.Errorf("ComposeModelID(fal-ai, %q) = %q, want the fal/ prefix", modelID, got)
		}
	}
}
