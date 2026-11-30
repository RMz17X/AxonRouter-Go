package providers

import "strings"

// free-pi serves every seat through one OpenAI-completions lane, so its model
// ids must not inherit the wire dialects of the families they are named after —
// `deepseek-v4-pro` would otherwise pick up the deepseek thinkingFormat from the
// pattern table below, and `gpt-6.2-astra` an OpenAI one. This is the same
// short-circuit CommandCode gets (open-sse/providers/capabilities.js:570),
// carrying free-pi's own limits instead.

// freePiContextWindows is the CLI's CONTEXT_WINDOWS map (free-pi-cli 0.6.28,
// src/provider.ts): the context windows the service advertises per seat.
var freePiContextWindows = map[string]int{
	"particle":                           420000,
	"deepseek-v4-flash":                  420000,
	"deepseek-v4-pro":                    420000,
	"glm-5.3-flash":                      420000,
	"hy4-flash":                          420000,
	"ling-3.1-flash":                     420000,
	"solar-mini-4":                       420000,
	"fusion":                             420000,
	"ling-3.0-tiny":                      262144,
	"ling-3.0-flash":                     262144,
	"qwen3.5-35b-darkbloom":              262144,
	"gpt-oss-20b":                        131072,
	"qwen3.7-flash":                      185000,
	"gpt-6.2-astra":                      195000,
	"deepseek-v4.1-flash-1017-ultrafast": 200000,
	"deepseek-v4.1-flash-600tps":         200000,
	"abliterated-large-v2":               200000,
}

const (
	// freePiDefaultContextWindow is the CLI's UNKNOWN_MODEL_WINDOW: what a seat
	// the map does not list gets (gemini-4-*, kimi-k3.1-pro, solar-pro-4, …).
	freePiDefaultContextWindow = 262144
	// freePiMaxOutput is the CLI's MAX_OUTPUT_TOKENS, applied to every seat.
	freePiMaxOutput = 32768
)

// freePiContextWindowFor mirrors the CLI's contextWindowFor: strip any provider
// prefix, take the explicit map entry first, then the deepseek-v4*/v4.1-flash
// family rule, then the unknown-model default.
func freePiContextWindowFor(modelID string) int {
	id := modelID
	if idx := strings.LastIndex(id, "/"); idx != -1 {
		id = id[idx+1:]
	}
	if w, ok := freePiContextWindows[id]; ok {
		return w
	}
	if strings.HasPrefix(id, "deepseek-v4.1-flash") || strings.HasPrefix(id, "deepseek-v4-flash") {
		return 420000
	}
	return freePiDefaultContextWindow
}

// isFreePiProvider reports whether provider is free-pi under either its id or
// its uiAlias.
func isFreePiProvider(provider string) bool {
	return provider == "free-pi" || provider == "fp"
}

// freePiCapabilities is the capability block every free-pi seat shares: text
// input, reasoning on, tools on, the CLI's own token limits. No thinkingFormat
// is declared — the backend takes plain OpenAI fields and the CLI leaves the
// format to the model.
func freePiCapabilities(model string) Capabilities {
	res := DefaultCapabilities
	res.Reasoning = true
	res.Vision = false
	res.ContextWindow = freePiContextWindowFor(model)
	res.MaxOutput = freePiMaxOutput
	return res
}
