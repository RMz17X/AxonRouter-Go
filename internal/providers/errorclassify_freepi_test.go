package providers

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestClassifyFreePiVerdicts pins the free-tier error policy: the code in the
// envelope decides whose problem it is, every verdict stays model-scoped (one
// busy or credit-gated seat parks itself, the account keeps serving the rest),
// and nothing ever deactivates the credential.
func TestClassifyFreePiVerdicts(t *testing.T) {
	tests := []struct {
		name         string
		status       int
		body         string
		wantFallback bool
		wantScoped   bool
		minCooldown  int
		maxCooldown  int
	}{
		{
			name:         "busy seat parks for a few minutes",
			status:       http.StatusTooManyRequests,
			body:         `{"code":"model_at_capacity","message":"this model is busy right now — try again in a few minutes, or switch models with /model"}`,
			wantFallback: true, wantScoped: true, minCooldown: 120, maxCooldown: 120,
		},
		{
			name:         "credit-gated seat asks for credits, not for a new account",
			status:       http.StatusPaymentRequired,
			body:         `{"code":"model_requires_credits","message":"this model needs purchased credits in your region"}`,
			wantFallback: true, wantScoped: true, minCooldown: 1800, maxCooldown: 1800,
		},
		{
			name:         "premium allowance honours the server's retry_after",
			status:       http.StatusTooManyRequests,
			body:         `{"code":"premium_allowance","retry_after_seconds":90,"message":"premium allowance used up today"}`,
			wantFallback: true, wantScoped: true, minCooldown: 91, maxCooldown: 91,
		},
		{
			name:         "daily cap honours clears_at",
			status:       http.StatusTooManyRequests,
			body:         `{"code":"daily_cap","clears_at":"` + time.Now().Add(2*time.Hour).UTC().Format(time.RFC3339) + `","message":"out of free credits today"}`,
			wantFallback: true, wantScoped: true, minCooldown: 7100, maxCooldown: 7300,
		},
		{
			name:         "free-tier concurrency waits one slot",
			status:       http.StatusTooManyRequests,
			body:         `{"code":"concurrent","message":"only one request at a time on the free tier"}`,
			wantFallback: true, wantScoped: true, minCooldown: 10, maxCooldown: 10,
		},
		{
			name:         "context overflow is request-level: nothing is locked",
			status:       http.StatusBadRequest,
			body:         `{"code":"context_too_long","message":"this conversation is too long"}`,
			wantFallback: false, wantScoped: false, minCooldown: 0, maxCooldown: 0,
		},
		{
			name:         "expired sign-in parks the seat, not the connection",
			status:       http.StatusUnauthorized,
			body:         `{"code":"expired_token","message":"Your free-pi sign-in has expired. Run /login, or restart free-pi-cli."}`,
			wantFallback: true, wantScoped: true, minCooldown: 3600, maxCooldown: 3600,
		},
		{
			name:         "error-wrapped envelope shape",
			status:       http.StatusTooManyRequests,
			body:         `{"error":{"code":"model_at_capacity","message":"busy","type":"free_pi_error"}}`,
			wantFallback: true, wantScoped: true, minCooldown: 120, maxCooldown: 120,
		},
		{
			name:         "envelope behind an error-text prefix is still parsed",
			status:       http.StatusTooManyRequests,
			body:         `429: {"code":"queue_wait","retry_after_seconds":45,"message":"free-pi is near its daily budget"}`,
			wantFallback: true, wantScoped: true, minCooldown: 46, maxCooldown: 46,
		},
		{
			name:         "context_ceiling (0.6.45) is request-level",
			status:       http.StatusBadRequest,
			body:         `{"code":"context_ceiling","message":"this conversation is too large for Freepi's context limit"}`,
			wantFallback: false, wantScoped: false, minCooldown: 0, maxCooldown: 0,
		},
		{
			name:         "context_length_exceeded (0.6.45) is request-level",
			status:       http.StatusBadRequest,
			body:         `{"code":"context_length_exceeded","message":"context too long"}`,
			wantFallback: false, wantScoped: false, minCooldown: 0, maxCooldown: 0,
		},
		{
			name:         "image_input_disabled (0.6.45) is request-level",
			status:       http.StatusBadRequest,
			body:         `{"code":"image_input_disabled","message":"Image reading is temporarily turned off"}`,
			wantFallback: false, wantScoped: false, minCooldown: 0, maxCooldown: 0,
		},
		{
			name:         "cap_hit (0.6.45) parks the seat only",
			status:       http.StatusTooManyRequests,
			body:         `{"code":"cap_hit","message":"free cap hit"}`,
			wantFallback: true, wantScoped: true, minCooldown: 600, maxCooldown: 600,
		},
		{
			name:         "premium_required (0.6.45) parks the seat only",
			status:       http.StatusPaymentRequired,
			body:         `{"code":"premium_required","message":"needs premium credits"}`,
			wantFallback: true, wantScoped: true, minCooldown: 1800, maxCooldown: 1800,
		},
		{
			name:         "rate_limited (0.6.45) parks the seat only",
			status:       http.StatusTooManyRequests,
			body:         `{"code":"rate_limited","message":"too many requests"}`,
			wantFallback: true, wantScoped: true, minCooldown: 60, maxCooldown: 60,
		},
		{
			name:         "image_screen_unavailable (0.6.45) is request-level",
			status:       http.StatusServiceUnavailable,
			body:         `{"code":"image_screen_unavailable","message":"Image safety checking is offline"}`,
			wantFallback: false, wantScoped: false, minCooldown: 0, maxCooldown: 0,
		},
		{
			name:         "attribution_unavailable (0.6.45) parks briefly",
			status:       http.StatusServiceUnavailable,
			body:         `{"code":"attribution_unavailable","message":"temporarily unavailable"}`,
			wantFallback: true, wantScoped: true, minCooldown: 60, maxCooldown: 60,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cls := ClassifyErrorForProvider(tt.status, tt.body, 0, "free-pi")
			if cls.ShouldFallback != tt.wantFallback {
				t.Errorf("ShouldFallback = %v, want %v", cls.ShouldFallback, tt.wantFallback)
			}
			if cls.ModelScoped != tt.wantScoped {
				t.Errorf("ModelScoped = %v, want %v — the account must keep serving every other seat", cls.ModelScoped, tt.wantScoped)
			}
			if cls.DeactivateKey {
				t.Error("DeactivateKey = true; a free-tier refusal must never disable the credential")
			}
			gotSec := cls.CooldownMs / 1000
			if gotSec < tt.minCooldown || gotSec > tt.maxCooldown {
				t.Errorf("cooldown = %ds, want %d..%d", gotSec, tt.minCooldown, tt.maxCooldown)
			}
		})
	}
}

// TestClassifyFreePiStaysProviderScoped makes sure the free-pi envelope does not
// leak into other providers: another provider answering the same JSON must fall
// through to the generic rules.
func TestClassifyFreePiStaysProviderScoped(t *testing.T) {
	body := `{"code":"model_at_capacity","message":"busy"}`
	if cls := ClassifyErrorForProvider(http.StatusTooManyRequests, body, 0, "freebuff"); cls.ModelScoped {
		t.Fatalf("freebuff picked up the free-pi verdict: %+v", cls)
	}
	// And the alias resolves to the same provider.
	if !ClassifyErrorForProvider(http.StatusTooManyRequests, body, 0, "fp").ModelScoped {
		t.Fatal("the fp alias must use the free-pi verdict too")
	}
}

// TestParseFreePiRefusal covers the parse edge cases the classifier depends on.
func TestParseFreePiRefusal(t *testing.T) {
	tests := []struct {
		name     string
		body     string
		wantOK   bool
		wantCode string
		wantMsg  string
	}{
		{name: "plain envelope", body: `{"code":"daily_cap","message":"out of free credits today"}`, wantOK: true, wantCode: "daily_cap", wantMsg: "out of free credits today"},
		{name: "nested error", body: `{"error":{"code":"queue_wait","message":"busy"}}`, wantOK: true, wantCode: "queue_wait", wantMsg: "busy"},
		{name: "text prefix", body: `500: {"code":"upstream_error","message":"upstream model provider had an issue"}`, wantOK: true, wantCode: "upstream_error"},
		{name: "not an envelope", body: `Bad Gateway`, wantOK: false},
		{name: "json without a code", body: `{"message":"hi"}`, wantOK: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := ParseFreePiRefusal([]byte(tt.body))
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tt.wantOK)
			}
			if !tt.wantOK {
				return
			}
			if got.ErrorCode() != tt.wantCode {
				t.Errorf("code = %q, want %q", got.ErrorCode(), tt.wantCode)
			}
			if tt.wantMsg != "" && got.MessageText() != tt.wantMsg {
				t.Errorf("message = %q, want %q", got.MessageText(), tt.wantMsg)
			}
		})
	}
}

// TestFreePiCooldownBound pins the day-long ceiling: a malformed or distant
// clears_at must not park a seat for a week.
func TestFreePiCooldownBound(t *testing.T) {
	r := FreePiRefusal{Code: "daily_cap", ClearsAt: time.Now().Add(30 * 24 * time.Hour).UTC().Format(time.RFC3339)}
	if got := freePiCooldownSeconds(r, "daily_cap", time.Now()); got != 86400 {
		t.Fatalf("cooldown = %ds, want the 86400 ceiling", got)
	}
	r = FreePiRefusal{Code: "daily_cap", ClearsAt: "not-a-time"}
	if got := freePiCooldownSeconds(r, "daily_cap", time.Now()); got != freePiDefaultCooldowns["daily_cap"] {
		t.Fatalf("cooldown = %ds, want the per-code default", got)
	}
}

// TestFreePiRefusalMessageKeepsTheServerSentence is what a client reads when the
// gateway forwards a refusal: free-pi's own wording tells the operator to switch
// models, which is the correct action and the generic status text is not.
func TestFreePiRefusalMessageKeepsTheServerSentence(t *testing.T) {
	body := []byte(`{"code":"model_at_capacity","message":"this model is busy right now — try again in a few minutes, or switch models with /model"}`)
	got := FreePiRefusalMessage(body)
	if !strings.Contains(got, "switch models") {
		t.Fatalf("message = %q, want the server sentence", got)
	}
	if FreePiRefusalMessage([]byte("nope")) != "" {
		t.Fatal("a non-envelope body must not invent a message")
	}
}

// TestClassifyFreePiFromRawBody is the regression for the live failure on
// 2026-11-30: extractErrorText keeps only the refusal's human `message`, so a
// classifier that reads the code out of that text sees nothing and falls back to
// the generic 403 rules — which wrote an account-wide cooldown and took the
// whole provider down for one credit-gated seat. The body-aware entry point must
// keep the verdict model-scoped.
func TestClassifyFreePiFromRawBody(t *testing.T) {
	body := []byte(`{"code":"model_requires_credits","message":"This model needs premium credits.","error":{"code":"model_requires_credits","message":"This model needs premium credits.","type":"free_pi_error"},"limit":"model_requires_credits","remaining_credits_today":4000}`)
	extracted := "This model needs premium credits."

	cls := ClassifyErrorWithBody(http.StatusForbidden, extracted, body, 0, "free-pi")
	if !cls.ModelScoped {
		t.Fatalf("ModelScoped = false for a credit-gated seat (%+v): the account must not be cooled down", cls)
	}
	if cls.DeactivateKey {
		t.Fatal("DeactivateKey = true; a credit-gated seat must not disable the connection")
	}
	if got := cls.CooldownMs / 1000; got != freePiDefaultCooldowns["model_requires_credits"] {
		t.Fatalf("cooldown = %ds, want %ds", got, freePiDefaultCooldowns["model_requires_credits"])
	}

	// The text-only path still degrades to the generic rules for other providers.
	if got := ClassifyErrorWithBody(http.StatusForbidden, extracted, body, 0, "freebuff"); got.ModelScoped {
		t.Fatal("freebuff picked up the free-pi body verdict")
	}
}
