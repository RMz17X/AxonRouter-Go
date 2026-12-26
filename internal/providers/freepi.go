package providers

import (
	"context"
	json "encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
)

// free-pi (https://freepi.ai) is a free, ad-supported distribution of the pi
// coding agent. Its CLI is an OpenAI-completions client in front of one backend,
// so the gateway only needs the wire facts the CLI itself uses — synced against
// free-pi-cli 0.6.45 (`dist/main-e0mx8d17.js`, module `src/provider.ts`) and
// confirmed against the live service:
//
//	baseUrl  completionsBaseUrl(FREEPI_BASE_URL) → https://api.freepi.ai/v1
//	api      "openai-completions" (POST /chat/completions, SSE while streaming)
//	auth     Authorization: Bearer <freepi.ai session JWT>
//	headers  x-session-id, x-client-version, x-ad-context
//
// Only /v1/chat/completions exists: /v1/models, /v1/messages, /v1/responses,
// /v1/embeddings and /v1/completions all answer 404, so this provider has one
// lane and no catalog endpoint to sync against. The model list is the CLI's own
// catalogue, published publicly at FreePiCatalogURL (`/client-version`, which
// answers without a token), and registered statically here the way the other
// fixed-catalogue providers are.
const (
	// FreePiBaseURL is the OpenAI-compatible root the CLI dials
	// (src/env.ts DEFAULT_BASE_URL + completionsBaseUrl).
	FreePiBaseURL = "https://api.freepi.ai/v1"

	// FreePiChatURL is the lane requests actually go to. A registry entry's
	// BaseURL is dialed as-is by the OpenAI forwarder (freebuff registers its
	// full /chat/completions path the same way), so the endpoint — not just the
	// root — belongs here. Registering the bare root answered 404 live.
	FreePiChatURL = FreePiBaseURL + "/chat/completions"

	// FreePiCatalogURL is the public catalogue/version feed the CLI reads at
	// startup (src/update-check.ts: GET /client-version). It needs no token and
	// carries the `models[]` list this provider is built from.
	FreePiCatalogURL = "https://api.freepi.ai/client-version"

	// FreePiClientVersion is the x-client-version the CLI sends. The backend
	// uses it to answer /client-version with a min/latest gate, so a value below
	// `min` would be refused; it tracks the free-pi-cli release this provider was
	// synced against (live floor is still 0.6.28, latest is 0.6.45).
	FreePiClientVersion = "0.6.45"

	// FreePiMeURL is the account endpoint the CLI polls for allowance and
	// credits (GET {baseUrl}/me, Bearer). It lives at the origin, outside the
	// /v1 completions root, and is what the dashboard's Check button and quota
	// tracker read.
	FreePiMeURL = "https://api.freepi.ai/me"
)

// freePiMeURL is the /me endpoint FreePiAccountHandle reads — a var so tests
// can point it at a local fake.
var freePiMeURL = FreePiMeURL

// FreePiAccountHandle resolves the freepi.ai account handle behind a session
// token via /me — the same call the sign-in flow makes right after minting.
// An empty result means the token is dead or the lookup failed; callers fall
// back to their own naming. Used by the paste-a-token door, which has no
// sign-in flow to carry the handle over.
func FreePiAccountHandle(token string) string {
	if token == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, freePiMeURL, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return ""
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	var me map[string]any
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&me); err != nil {
		return ""
	}
	handle, _ := me["handle"].(string)
	return strings.TrimSpace(handle)
}

// freePiSessionID is this gateway process's free-pi session id, generated once
// at startup. The CLI sends its local pi-session id as x-session-id on every
// completion call; a gateway is one long-lived session, so one stable id per
// process is the honest equivalent — the backend sees a consistent session
// instead of a new anonymous one per request.
var freePiSessionID = uuid.NewString()

// FreePiSessionID returns the session id this process sends as x-session-id.
func FreePiSessionID() string { return freePiSessionID }

// FreePiModels is the catalogue published at FreePiCatalogURL, minus the
// `section: "defense"` and `section: "private"` entries — the CLI serves those
// under separate provider names ("free-pi-defense" / "free-pi-private") so they
// stay distinct pickers, and this gateway keeps the same split rather than
// mixing them into one catalogue.
//
// Order follows the feed: the free-unlimited and free-daily-allowance seats
// first, then the credit-priced (and currently benched) ones. Keep it in step
// with the feed and with web/src/lib/models.ts (the dashboard block is asserted
// by TestDashboardCatalogListsEveryRoutedModel).
var FreePiModels = append(append([]string{}, FreePiFreeModels...), FreePiPremiumModels...)

// FreePiFreeModels are the seats covered by the free tier (`free: true`,
// `access: "free_unlimited"`, or `access: "free"` in GET /client-version).
// They are listed separately because the dashboard marks them: nothing about
// the id says "free", so the badge has to come from this table rather than from
// a suffix or a price.
var FreePiFreeModels = []string{
	// Free Unlimited (free: true, access: "free_unlimited").
	"particle",
	"deepseek-v4.1-flash",
	"glm-5.3-flash", // limited capacity upstream
	// Free Daily Allowance (access: "free").
	"gpt-oss-20b",
	"hy4-flash",
	"ling-3.1-flash",
	"qwen3.7-flash",
	"solar-mini-4",
}

// FreePiPremiumModels are the non-free seats (`access: "premium_only"`, plus
// temporarily benched seats that carry no free access flag): they still route,
// and a free-tier account gets `model_requires_credits` from credit-gated ones,
// which parks that seat only.
var FreePiPremiumModels = []string{
	"amazon-ergo-1.0",
	"claude-opus-5.6",
	"claude-sonnet-5.6",
	"deepseek-v4.1-flash-1017-ultrafast",
	"deepseek-v4-pro",
	"gemini-4-carbon",
	"gemini-4-hydrogen",
	"gemini-4-neon",
	"glm-5.4",
	"gpt-6.2-astra",
	"gpt-6.3-astra",
	"inkling-2-mini",
	"kimi-k3.1-pro",
	"ling-3.0-flash", // temporarily unavailable in live /client-version (access: null, unavailable: true)
	"mimo-v2.6-flash",
	"mistral-5-flash",
	"mistral-5-nano",
	"qwen3.5-35b-darkbloom",
	"qwen4-35b-a3b",
	"solar-pro-4",
	"ultra-ultra-fast-credits",
}

// freePiVisionModels lists the seats marked `vision: true` in GET /client-version
// (native multimodal image input introduced in free-pi-cli 0.6.41).
var freePiVisionModels = map[string]bool{
	"particle":                           true,
	"deepseek-v4.1-flash":                true,
	"glm-5.3-flash":                      true,
	"claude-opus-5.6":                    true,
	"claude-sonnet-5.6":                  true,
	"deepseek-v4.1-flash-1017-ultrafast": true,
	"gemini-4-carbon":                    true,
	"gemini-4-hydrogen":                  true,
	"gemini-4-neon":                      true,
	"glm-5.4":                            true,
	"gpt-6.2-astra":                      true,
	"gpt-6.3-astra":                      true,
	"hy4-flash":                          true,
	"inkling-2-mini":                     true,
	"kimi-k3.1-pro":                      true,
	"mimo-v2.6-flash":                    true,
	"mistral-5-flash":                    true,
	"mistral-5-nano":                     true,
	"qwen3.7-flash":                      true,
	"qwen4-35b-a3b":                      true,
}

// IsFreePiVisionModel reports whether a free-pi seat accepts image input.
func IsFreePiVisionModel(modelID string) bool {
	id := strings.TrimSpace(modelID)
	if idx := strings.LastIndex(id, "/"); idx != -1 {
		id = id[idx+1:]
	}
	return freePiVisionModels[strings.ToLower(id)]
}

// IsFreePiFreeModel reports whether a free-pi seat is covered by the daily
// allowance. Unknown ids answer false: an unrecognised seat is not advertised as
// free, so the dashboard never promises something the account may be charged for.
func IsFreePiFreeModel(modelID string) bool {
	id := strings.TrimSpace(modelID)
	if id == "" {
		return false
	}
	for _, m := range FreePiFreeModels {
		if m == id {
			return true
		}
	}
	return false
}
