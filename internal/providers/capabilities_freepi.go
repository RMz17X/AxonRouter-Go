package providers

import "strings"

// free-pi serves every seat through one OpenAI-completions lane, so its model
// ids must not inherit the wire dialects of the families they are named after —
// `deepseek-v4-pro` would otherwise pick up the deepseek thinkingFormat from the
// pattern table below, and `gpt-6.2-astra` an OpenAI one. This is the same
// short-circuit CommandCode gets (open-sse/providers/capabilities.js:570),
// carrying free-pi's own limits instead.

// freePiContextWindows is the CLI's CONTEXT_WINDOWS map (free-pi-cli 0.6.45,
// src/provider.ts): the context windows the service advertises per seat.
var freePiContextWindows = map[string]int{
	"particle":                           850000,
	"deepseek-v4-flash":                  850000,
	"deepseek-v4-pro":                    850000,
	"glm-5.3-flash":                      850000,
	"hy4-flash":                          850000,
	"ling-3.1-flash":                     850000,
	"fusion":                             850000,
	"gemini-4-hydrogen":                  850000,
	"gemini-4-argon":                     850000,
	"gemini-4-argon-flex":                850000,
	"claude-opus-5.6":                    850000,
	"claude-sonnet-5.6":                  850000,
	"solar-mini-4":                       445000,
	"ling-3.0-tiny":                      262144,
	"ling-3.0-flash":                     262144,
	"qwen3.5-35b-darkbloom":              262144,
	"gpt-oss-20b":                        131072,
	"qwen3.7-flash":                      185000,
	"gpt-6.2-astra":                      195000,
	"gpt-6.3-astra":                      195000,
	"savant-1.4":                         3400000,
	"deepseek-v4.1-flash-1017-ultrafast": 200000,
	"deepseek-v4.1-flash-600tps":         200000,
	"abliterated-large-v2":               200000,
	"qwen4-35b-a3b-fp8-uncensored":       131072,
}

const (
	// freePiDefaultFamilyWindow is the CLI's CONTEXT_WINDOW (raised from 420k
	// to 850k in free-pi-cli 0.6.41 to match the raised 1M server prompt cap).
	freePiDefaultFamilyWindow = 850000
	// freePiDefaultContextWindow is the CLI's UNKNOWN_MODEL_WINDOW: what a seat
	// the map does not list gets (gemini-4-carbon/neon, kimi-k3.1-pro, solar-pro-4, …).
	freePiDefaultContextWindow = 262144
	// freePiMaxOutput is the CLI's MAX_OUTPUT_TOKENS, applied to every seat.
	freePiMaxOutput = 32768
)

// freePiContextWindowFor mirrors the CLI's contextWindowFor: strip any provider
// prefix, take the explicit map entry first (exact or lowercase), then the
// deepseek-v4*/v4.1-flash family rule, then the unknown-model default.
func freePiContextWindowFor(modelID string) int {
	id := modelID
	if idx := strings.LastIndex(id, "/"); idx != -1 {
		id = id[idx+1:]
	}
	lower := strings.ToLower(id)
	if w, ok := freePiContextWindows[id]; ok {
		return w
	}
	if w, ok := freePiContextWindows[lower]; ok {
		return w
	}
	if strings.HasPrefix(lower, "deepseek-v4.1-flash") || strings.HasPrefix(lower, "deepseek-v4-flash") {
		return freePiDefaultFamilyWindow
	}
	return freePiDefaultContextWindow
}

// isFreePiProvider reports whether provider is free-pi under either its id or
// its uiAlias.
func isFreePiProvider(provider string) bool {
	return provider == "free-pi" || provider == "fp"
}

// freePiCapabilities is the capability block every free-pi seat shares: text
// input (plus image input when GET /client-version marks vision: true),
// reasoning on, tools on, the CLI's own token limits. No thinkingFormat is
// declared — the backend takes plain OpenAI fields and the CLI leaves the
// format to the model.
func freePiCapabilities(model string) Capabilities {
	res := DefaultCapabilities
	res.Reasoning = true
	res.Vision = IsFreePiVisionModel(model)
	res.ContextWindow = freePiContextWindowFor(model)
	res.MaxOutput = freePiMaxOutput
	return res
}
