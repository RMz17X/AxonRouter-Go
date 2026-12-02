package providers

import "testing"

func TestFreebuffCatalogueHasAnAgentForEveryModel(t *testing.T) {
	if len(FreebuffModels) < 20 {
		t.Fatalf("catalogue has %d models, expected the CLI's full list", len(FreebuffModels))
	}
	for _, model := range FreebuffModels {
		agent, ok := FreebuffAgentForModel(model)
		if !ok || agent == "" {
			t.Errorf("%s is in the catalogue but routes to no agent", model)
		}
	}
}

func TestFreebuffAgentForModelKnownIds(t *testing.T) {
	tests := []struct {
		model string
		agent string
	}{
		// The fast DeepSeek route is a different agent prefix upstream; copying it
		// wrong is the kind of drift this table exists to prevent.
		{"deepseek/deepseek-v4-flash-fast", "base3-fast-free-deepseek-flash"},
		{"deepseek/deepseek-v4-flash", "base3-free-deepseek-flash"},
		{"openai/gpt-6-luna", "base3-free-luna-6"},
		{"meta/muse-spark-1.3-contributor", "base3-free-muse-spark-1-3"},
		// No base3 agent exists for Fable; the CLI keeps it on base2.
		{"anthropic/claude-fable-5.1", "base2-free-fable"},
	}
	for _, tt := range tests {
		got, ok := FreebuffAgentForModel(tt.model)
		if !ok || got != tt.agent {
			t.Errorf("FreebuffAgentForModel(%q) = (%q,%v), want (%q,true)", tt.model, got, ok, tt.agent)
		}
	}
	if _, ok := FreebuffAgentForModel("vendor/not-a-real-model"); ok {
		t.Error("an unknown model must not resolve to an agent")
	}
}

func TestIsFreebuffFreeModel(t *testing.T) {
	free := []string{"deepseek/deepseek-v4-flash", "mimo/mimo-v2.5", "upstage/solar-pro4", "meta/muse-spark-1.3-contributor"}
	premium := []string{"openai/gpt-6.1-sol", "deepseek/deepseek-v4-flash-fast", "z-ai/glm-5.2"}
	for _, m := range free {
		if !IsFreebuffFreeModel(m) {
			t.Errorf("%s should be free", m)
		}
	}
	for _, m := range premium {
		if IsFreebuffFreeModel(m) {
			t.Errorf("%s should be premium", m)
		}
	}
	if IsFreebuffFreeModel("vendor/not-a-real-model") {
		t.Error("an unknown model must not read as free")
	}
}
