//go:build integration

package integration

import (
	"net/http"
	"testing"
)

// TestFreePiComboKeepsTheAccountAfterACreditGatedSeat is the regression for the
// live failure on 2026-11-30: a combo whose first member is a credit-gated
// free-pi seat answered 403, and the combo loop excluded the whole connection —
// so the next member, a free seat on the same account, could not be served and
// the request died with "upstream capacity temporarily exhausted".
//
// A model-scoped verdict must park only that seat. The combo has to fall through
// to the second member on the same connection and succeed.
func TestFreePiComboKeepsTheAccountAfterACreditGatedSeat(t *testing.T) {
	env := newEnv(t)
	// The harness records each request before the handler runs and consumes the
	// body on the way, so the first attempt is identified by count, not by
	// parsing it here.
	var upstream *Upstream
	upstream = env.NewUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		if upstream.Count() <= 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(`{"code":"model_requires_credits","message":"This model needs premium credits.","error":{"code":"model_requires_credits","message":"This model needs premium credits.","type":"free_pi_error"}}`))
			return
		}
		chatCompletionResponder()(w, r)
	})
	env.AddConnection(t, "conn-free-pi", "free-pi", "free-pi Integration", upstream, "fp-session-jwt")
	env.AddCombo(t, "combo-fp", "fp-fallback", []string{"free-pi/deepseek-v4-pro", "free-pi/particle"})

	res := env.Post(t, "/v1/chat/completions", ChatBody("fp-fallback", false))
	if res.Status != http.StatusOK {
		t.Fatalf("combo = %d, want 200 via the free seat (body: %s)", res.Status, truncate(res.Body))
	}

	if got := upstream.Count(); got < 2 {
		t.Fatalf("upstream received %d request(s), want the credit-gated seat then the free seat", got)
	}
	if got := upstream.Last(t).Model(t); got != "particle" {
		t.Fatalf("the combo finished on %q, want particle", got)
	}

	// The free seat must still answer on its own afterwards: the account was
	// never taken out of service by the credit-gated member.
	second := env.Post(t, "/v1/chat/completions", ChatBody("free-pi/glm-5.3-flash", false))
	if second.Status != http.StatusOK {
		t.Fatalf("free seat after the combo = %d, want 200 (body: %s)", second.Status, truncate(second.Body))
	}
}
