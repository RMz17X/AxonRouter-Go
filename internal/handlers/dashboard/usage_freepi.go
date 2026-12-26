package dashboard

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"strings"

	"axonrouter/proxy/internal/providers"
)

// free-pi account checks. The backend has no key-listing endpoint to probe —
// /v1/models answers 404 — so both the connection Check and the quota tracker
// read GET /me, the same account call the CLI polls for its /usage screen
// (free-pi-cli src/usage-tool.ts). It lives at the origin, outside the /v1
// completions root, so it cannot be derived from ProviderConfig.BaseURL.

// freePiMeURL is a var so tests can point it at a local server.
var freePiMeURL = providers.FreePiMeURL

// validateFreePi probes the freepi.ai session token against /me. 200 proves the
// JWT is live; 401/403 mean it expired or was revoked ("logout … revokes the
// sign-in server-side").
func validateFreePi(ctx context.Context, cfg providers.ProviderConfig, apiKey string) validateOutcome {
	status, _, err := validateProbeDo(ctx, http.MethodGet, freePiMeURL, validateAuthHeaders(cfg, apiKey), nil)
	if err != nil {
		return validateOutcome{supported: true, message: err.Error()}
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return validateOutcome{supported: true, message: "Invalid or expired free-pi session token"}
	}
	if status < 200 || status >= 300 {
		return validateOutcome{supported: true, message: fmt.Sprintf("free-pi API error (%d)", status)}
	}
	return validateOutcome{valid: true, supported: true}
}

// freePiMe is the slice of GET /me the quota tracker draws from
// (free-pi-cli's MeResponseSchema): today's allowance in USD, the credit
// wallets, and the next refill instant.
type freePiMe struct {
	Handle                string  `json:"handle"`
	Tier                  string  `json:"tier"`
	RemainingUSDToday     float64 `json:"remaining_usd_today"`
	CapUSDToday           float64 `json:"cap_usd_today"`
	CreditUSD             float64 `json:"credit_usd"`
	AllowanceCredits      float64 `json:"allowance_credits"`
	RemainingCreditsToday float64 `json:"remaining_credits_today"`
	PremiumCredits        float64 `json:"premium_credits"`
	RefillAt              string  `json:"refill_at"`
	Guest                 bool    `json:"guest"`
}

// fetchFreePiUsage reports the connection's live free-pi allowance the way the
// CLI's /usage does: how much of today's allowance is left, plus the credit
// wallets that pay for the premium seats.
func fetchFreePiUsage(ctx context.Context, apiKey string) usageResult {
	if strings.TrimSpace(apiKey) == "" {
		return usageResult{message: "free-pi session token not available. Add a key to view usage."}
	}
	status, _, out, err := usageGet(ctx, freePiMeURL, map[string]string{
		"Authorization": "Bearer " + strings.TrimSpace(apiKey),
		"Accept":        "application/json",
	})
	if err != nil {
		return usageResult{message: fmt.Sprintf("free-pi error: %v", err)}
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return usageResult{plan: "free-pi", message: "free-pi authentication failed. Check the session token."}
	}
	if status < 200 || status >= 300 {
		msg := fmt.Sprintf("free-pi usage API error (%d)", status)
		if t := strings.TrimSpace(string(out)); t != "" {
			if len(t) > 120 {
				t = t[:120]
			}
			msg += ": " + t
		}
		return usageResult{plan: "free-pi", message: msg}
	}

	var me freePiMe
	if err := json.Unmarshal(out, &me); err != nil {
		return usageResult{plan: "free-pi", message: "free-pi usage API returned an unexpected shape"}
	}

	quotas := map[string]any{}
	// Today's allowance: the CLI shows it as a percentage of cap_usd_today.
	// Clamp used at 0 and widen cap when remaining exceeds cap (e.g. a top-up
	// or mid-day cap adjustment) so the dashboard quota bar never goes negative.
	if me.CapUSDToday > 0 {
		capUSD := me.CapUSDToday
		if me.RemainingUSDToday > capUSD {
			capUSD = me.RemainingUSDToday
		}
		usedUSD := capUSD - me.RemainingUSDToday
		if usedUSD < 0 {
			usedUSD = 0
		}
		quotas["Daily allowance"] = usageQuota(usedUSD, capUSD, me.RefillAt)
	}
	// Credit wallets pay for the premium_only seats; they are balances, not
	// rate limits, so they render as availability rows.
	if me.CreditUSD > 0 {
		quotas["Credits"] = creditBalanceQuota(me.CreditUSD)
	}
	if me.PremiumCredits > 0 {
		quotas["Premium credits"] = creditBalanceQuota(me.PremiumCredits)
	}
	if len(quotas) == 0 {
		return usageResult{plan: "free-pi", message: "free-pi connected. No allowance data returned for this token.", quotas: map[string]any{}}
	}
	plan := "free-pi"
	if me.Guest {
		plan = "free-pi (guest)"
	}
	return usageResult{plan: plan, quotas: quotas}
}

// creditBalanceQuota mirrors the balance rows DeepSeek and Zcode emit: a
// wallet with a total and no consumption rate.
func creditBalanceQuota(total float64) map[string]any {
	remaining := 0.0
	if total > 0 {
		remaining = 100
	}
	return map[string]any{
		"used":                0,
		"total":               total,
		"remainingPercentage": remaining,
		"resetAt":             nil,
		"unlimited":           false,
		"isCreditBalance":     true,
		"currency":            "$",
	}
}
