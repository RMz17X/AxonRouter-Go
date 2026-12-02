package providers

// Freebuff model catalogue and root-agent routing.
//
// The table below is not invented: it is transcribed from the Freebuff CLI
// 0.2.38 binary (npm `freebuff@0.2.38`, the release the CLI itself downloads),
// from the model registry it carries and the agent-id maps beside it
// (`base3-free-*` / `base2-free-*`). Two consequences follow, and they are the
// reason this lives in one place:
//
//   - the dashboard can list the models the CLI offers, instead of a provider
//     page with no models at all;
//   - the executor's `agentId` comes from the same table, so a model the CLI
//     shows is routed to the agent the CLI would have used for it.
//
// A model absent from both maps is not routed: guessing an agent id served the
// request with an agent that was not built for the model.

// FreebuffCLIUserAgent is the agent string the Freebuff session endpoints have
// been answering to. It is one constant because three call sites use it (session
// admit/release, agent-run start/finish, the dashboard health probe) and a bump
// that misses one of them leaves a path on the old generation.
const FreebuffCLIUserAgent = "codebuff-cli/0.0.138"

// FreebuffCLIClientVersion is the value the CLI sends as
// `x-freebuff-client-version`. It tracks the installed release (the CLI reads
// CODEBUFF_CLI_VERSION), which is a different number from the user-agent the
// session endpoints historically keyed on.
const FreebuffCLIClientVersion = "0.2.38"

// freebuffBase3Agents maps a model id to the `base3-free-*` root agent. The
// `base3-fast-` prefix on the fast DeepSeek route is upstream's own naming, not
// a typo: it is a different agent, not a variant of the `base3-free-` one.
var freebuffBase3Agents = map[string]string{
	"stealth/ox-alpha":                "base3-free-ox-alpha",
	"stealth/space-bunny-alpha":       "base3-free-space-bunny-alpha",
	"deepseek/deepseek-v4-pro":        "base3-free-deepseek",
	"deepseek/deepseek-v4-flash":      "base3-free-deepseek-flash",
	"deepseek/deepseek-v4-flash-fast": "base3-fast-free-deepseek-flash",
	"minimax/minimax-m3":              "base3-free-minimax-m3",
	"mimo/mimo-v2.5":                  "base3-free-mimo",
	"mimo/mimo-v2.6-pro":              "base3-free-mimo-2-6-pro",
	"openai/gpt-5.6-luna":             "base3-free-luna",
	"openai/gpt-5.6-luna-es":          "base3-free-luna-es",
	"openai/gpt-6-luna":               "base3-free-luna-6",
	"openai/gpt-6.1-sol":              "base3-free-gpt-6-1-sol",
	"openai/gpt-6.1-terra":            "base3-free-gpt-6-1-terra",
	"google/gemini-4-argon":           "base3-free-gemini-4-argon",
	"google/gemini-3.8-flash":         "base3-free-gemini-3-8-flash",
	"z-ai/glm-5.2":                    "base3-free-glm",
	"z-ai/glm-5.3-flash":              "base3-free-glm-5-3-flash",
	"meta/muse-spark-1.2-contributor": "base3-free-muse-spark",
	"meta/muse-spark-1.3-contributor": "base3-free-muse-spark-1-3",
	"upstage/solar-pro4":              "base3-free-solar-pro4",
	"upstage/solar-mini4":             "base3-free-solar-mini4",
	"crof/kimi-k3-eco":                "base3-free-kimi-k3-eco",
}

// freebuffBase2Agents covers the ids that only exist on the older `base2-free-*`
// generation. Claude Fable has no base3 agent, and these are the catalogue
// entries the CLI still routes through base2.
var freebuffBase2Agents = map[string]string{
	"anthropic/claude-fable-5.1":   "base2-free-fable",
	"anthropic/claude-fable-5":     "base2-free-fable",
	"deepseek/deepseek-v4.1-flash": "base2-free-deepseek-v4-1-flash",
	"z-ai/glm-5.3":                 "base2-free-glm-5-3",
	"z-ai/glm-5.3-prime":           "base2-free-glm-5-3-prime",
	"z-ai/glm-5.3-flashx":          "base2-free-glm-5-3-flashx",
	"z-ai/glm-5-turbo":             "base2-free-glm-5-turbo",
	"openai/gpt-6-sol":             "base2-free-gpt-6-sol",
	"openai/gpt-6-sol-pro":         "base2-free-gpt-6-sol-pro",
	"openai/gpt-6-luna-pro":        "base2-free-gpt-6-luna-pro",
	"openai/gpt-6-astra":           "base2-free-gpt-6-astra",
	"openai/gpt-6-astra-pro":       "base2-free-gpt-6-astra-pro",
	"openai/gpt-5.6-sol":           "base2-free-gpt-5-6-sol",
	"openai/gpt-5.6-sol-pro":       "base2-free-gpt-5-6-sol-pro",
	"openai/gpt-5.6-terra":         "base2-free-gpt-5-6-terra",
	"openai/gpt-5.6-terra-pro":     "base2-free-gpt-5-6-terra-pro",
	"openai/gpt-5.6-luna-pro":      "base2-free-gpt-5-6-luna-pro",
	"openai/gpt-5.5":               "base2-free-gpt-5-5",
	"openai/gpt-5.5-pro":           "base2-free-gpt-5-5-pro",
	"openai/gpt-5.4-pro":           "base2-free-gpt-5-4-pro",
	"openai/o3-pro":                "base2-free-o3-pro",
	"anthropic/claude-opus-5.5":    "base2-free-claude-opus-5-5",
	"anthropic/claude-opus-5":      "base2-free-claude-opus-5",
	"anthropic/claude-sonnet-5":    "base2-free-claude-sonnet-5",
	"anthropic/claude-opus-4.8":    "base2-free-claude-opus-4-8",
	"anthropic/claude-sonnet-4.6":  "base2-free-claude-sonnet-4-6",
	"qwen/qwen3.8-max-prime":       "base2-free-qwen3-8-max-prime",
	"qwen/qwen3.8-max-0902":        "base2-free-qwen3-8-max-0902",
	"qwen/qwen3.8-flash":           "base2-free-qwen3-8-flash",
	"qwen/qwen3.8-27b":             "base2-free-qwen3-8-27b",
	"qwen/qwen3.7-max":             "base2-free-qwen3-7-max",
	"qwen/qwen3.7-plus":            "base2-free-qwen3-7-plus",
	"qwen/qwen3.6-max-preview":     "base2-free-qwen3-6-max-preview",
	"qwen/qwen3.6-plus":            "base2-free-qwen3-6-plus",
	"x-ai/grok-4.7":                "base2-free-grok-4-7",
	"x-ai/grok-4.6":                "base2-free-grok-4-6",
	"x-ai/grok-4.5":                "base2-free-grok-4-5",
	"x-ai/grok-4.20":               "base2-free-grok-4-20",
	"google/gemini-3.7-flash":      "base2-free-gemini-3-7-flash",
	"google/gemini-3.6-flash":      "base2-free-gemini-3-6-flash",
	"google/gemini-3.5-flash":      "base2-free-gemini-3-5-flash",
	"moonshotai/kimi-k3":           "base2-free-kimi-k3",
	"mistralai/mistral-large":      "base2-free-mistral-large",
	"mistralai/codestral-2508":     "base2-free-codestral-2508",
	"meta-llama/llama-4-maverick":  "base2-free-llama-4-maverick",
}

// FreebuffModels is the catalogue the Freebuff CLI 0.2.38 presents, in its own
// order. The dashboard lists these; the executor routes every one of them.
var FreebuffModels = []string{
	"stealth/ox-alpha",
	"stealth/space-bunny-alpha",
	"deepseek/deepseek-v4-pro",
	"minimax/minimax-m3",
	"openai/gpt-5.6-luna",
	"openai/gpt-6-luna",
	"openai/gpt-6.1-sol",
	"openai/gpt-6.1-terra",
	"google/gemini-4-argon",
	"upstage/solar-pro4",
	"upstage/solar-mini4",
	"google/gemini-3.8-flash",
	"meta/muse-spark-1.3-contributor",
	"meta/muse-spark-1.2-contributor",
	"z-ai/glm-5.2",
	"z-ai/glm-5.3-flash",
	"deepseek/deepseek-v4-flash",
	"deepseek/deepseek-v4-flash-fast",
	"mimo/mimo-v2.5",
	"mimo/mimo-v2.6-pro",
	"anthropic/claude-fable-5.1",
}

// freebuffPremiumModels are the catalogue rows the CLI marks premium (a paid
// plan or a purchased session). The rest of the catalogue is free.
var freebuffPremiumModels = map[string]bool{
	"deepseek/deepseek-v4-pro":        true,
	"minimax/minimax-m3":              true,
	"openai/gpt-5.6-luna":             true,
	"openai/gpt-6-luna":               true,
	"openai/gpt-6.1-sol":              true,
	"openai/gpt-6.1-terra":            true,
	"google/gemini-4-argon":           true,
	"google/gemini-3.8-flash":         true,
	"z-ai/glm-5.2":                    true,
	"deepseek/deepseek-v4-flash-fast": true,
	"mimo/mimo-v2.6-pro":              true,
	"anthropic/claude-fable-5.1":      true,
}

// FreebuffAgentForModel returns the root agent the CLI would start for this
// model. The second result is false when the model is in neither map: the
// caller decides what to do, instead of silently downgrading the request to an
// agent that was never built for the model.
func FreebuffAgentForModel(model string) (string, bool) {
	if agent, ok := freebuffBase3Agents[model]; ok {
		return agent, true
	}
	if agent, ok := freebuffBase2Agents[model]; ok {
		return agent, true
	}
	return "", false
}

// IsFreebuffFreeModel reports whether the CLI offers the model without a paid
// plan. Unknown models answer false: they are not part of the free catalogue.
func IsFreebuffFreeModel(model string) bool {
	if freebuffPremiumModels[model] {
		return false
	}
	_, known := FreebuffAgentForModel(model)
	return known
}
