package providers

import (
	"net/http"
	"testing"
)

func TestClassifyFreebuff(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		body       string
		wantOK     bool
		wantDeact  bool
		wantScoped bool
		wantCoolMS int
	}{
		{
			name:       "account banned retires the account",
			status:     http.StatusForbidden,
			body:       `{"error":"account_banned","message":"this account is banned"}`,
			wantOK:     true,
			wantDeact:  true,
			wantScoped: false,
			wantCoolMS: 0,
		},
		{
			name:       "waiting room parks the seat, not the payer",
			status:     http.StatusPreconditionRequired,
			body:       `{"status":"waiting_room_required","message":"waiting room"}`,
			wantOK:     true,
			wantScoped: true,
			wantCoolMS: 60 * 1000,
		},
		{
			name:       "model lock parks the model",
			status:     http.StatusConflict,
			body:       `{"status":"model_locked","currentModel":"openai/gpt-6-luna"}`,
			wantOK:     true,
			wantScoped: true,
			wantCoolMS: 60 * 1000,
		},
		{
			name:       "country gate parks the seat for a pool change",
			status:     http.StatusForbidden,
			body:       `{"status":"country_blocked","countryCode":"ID"}`,
			wantOK:     true,
			wantScoped: true,
			wantCoolMS: 30 * 60 * 1000,
		},
		{
			name:   "an ordinary rate limit is left to the generic rules",
			status: http.StatusTooManyRequests,
			body:   `{"error":"rate limit exceeded"}`,
		},
		{
			name:   "prose mentioning banned on a 200 is not a ban",
			status: http.StatusOK,
			body:   `{"error":"this word banned appears in prose"}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cls, ok := classifyFreebuff(tt.status, tt.body, "freebuff")
			if ok != tt.wantOK {
				t.Fatalf("classifyFreebuff() ok = %v, want %v", ok, tt.wantOK)
			}
			if !ok {
				return
			}
			if cls.DeactivateKey != tt.wantDeact {
				t.Errorf("DeactivateKey = %v, want %v", cls.DeactivateKey, tt.wantDeact)
			}
			if cls.ModelScoped != tt.wantScoped {
				t.Errorf("ModelScoped = %v, want %v", cls.ModelScoped, tt.wantScoped)
			}
			if cls.CooldownMs != tt.wantCoolMS {
				t.Errorf("CooldownMs = %d, want %d", cls.CooldownMs, tt.wantCoolMS)
			}
		})
	}
}

// TestClassifyFreebuffLeavesOtherProvidersAlone pins provider isolation: the
// markers are Freebuff's words, but a sibling provider must never pick them up.
func TestClassifyFreebuffLeavesOtherProvidersAlone(t *testing.T) {
	for _, provider := range []string{"dahl", "free-pi", "minimax-code", "opencode", "antigravity"} {
		if _, ok := classifyFreebuff(http.StatusForbidden, `{"error":"account_banned"}`, provider); ok {
			t.Fatalf("%s picked up the freebuff ban verdict", provider)
		}
	}
}

// TestClassifyErrorWithBodyRoutesFreebuffThroughItsOwnRule proves the wiring,
// not just the helper: the alias reaches the same verdict.
func TestClassifyErrorWithBodyRoutesFreebuffThroughItsOwnRule(t *testing.T) {
	body := []byte(`{"status":"model_locked","currentModel":"z-ai/glm-5.2"}`)
	cls := ClassifyErrorWithBody(http.StatusConflict, string(body), body, 0, "fb")
	if !cls.ModelScoped {
		t.Fatalf("fb alias did not reach the freebuff seat rule: %+v", cls)
	}
}

// TestClassifyFreebuffDeadToken pins the 401 that the live service actually
// sends: `{"error":"unauthorized","message":"Invalid API key"}`. It is the
// account being dead, so the connection leaves routing instead of being retried
// on every request.
func TestClassifyFreebuffDeadToken(t *testing.T) {
	// The caller passes the extracted error text, lowercased — which for this
	// service is the short code, not the sentence.
	cls, ok := classifyFreebuff(http.StatusUnauthorized, "unauthorized", "freebuff")
	if !ok {
		t.Fatal("a 401 invalid-api-key must be classified")
	}
	if !cls.DeactivateKey {
		t.Errorf("DeactivateKey = false, want true: %+v", cls)
	}
	if cls.ModelScoped {
		t.Error("a dead token is account-scoped, not model-scoped")
	}
}
