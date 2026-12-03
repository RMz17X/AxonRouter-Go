package providers

import (
	"net/http"
	"testing"
)

func TestClassifyCroli(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		body       string
		wantOK     bool
		wantDeact  bool
		wantScoped bool
		wantFB     bool
		wantCoolMS int
	}{
		{
			name:       "dead channel parks the model, never the account",
			status:     http.StatusServiceUnavailable,
			body:       `{"error":{"message":"503 No available channel"}}`,
			wantOK:     true,
			wantScoped: true,
			wantFB:     true,
			wantCoolMS: 60 * 1000,
		},
		{
			name:       "model the pool does not serve parks the model",
			status:     http.StatusNotFound,
			body:       `{"error":{"code":"model_not_found","message":"model_not_found"}}`,
			wantOK:     true,
			wantScoped: true,
			wantFB:     true,
			wantCoolMS: 60 * 1000,
		},
		{
			name:      "bridge refusing our key retires the connection",
			status:    http.StatusUnauthorized,
			body:      `{"error":{"message":"Invalid API key"}}`,
			wantOK:    true,
			wantDeact: true,
			wantFB:    true,
		},
		{
			name:   "signature bypass is a request fault, nothing to lock",
			status: http.StatusForbidden,
			body:   `{"error":{"code":"access_denied","message":"update Croli"}}`,
			wantOK: true,
			wantFB: false,
		},
		{
			name:   "an ordinary 429 is left to the generic rules",
			status: http.StatusTooManyRequests,
			body:   `{"error":{"message":"rate limited"}}`,
		},
		{
			name:   "503 without the channel wording is not a channel verdict",
			status: http.StatusServiceUnavailable,
			body:   `{"error":{"message":"upstream crashed"}}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cls, ok := classifyCroli(tt.status, tt.body, "croli")
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tt.wantOK)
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
			if cls.ShouldFallback != tt.wantFB {
				t.Errorf("ShouldFallback = %v, want %v", cls.ShouldFallback, tt.wantFB)
			}
			if cls.CooldownMs != tt.wantCoolMS {
				t.Errorf("CooldownMs = %d, want %d", cls.CooldownMs, tt.wantCoolMS)
			}
		})
	}
}

// TestClassifyCroliViaAliasAndIsolation pins the alias and the provider fence:
// `cr` reaches the rule, siblings never do.
func TestClassifyCroliViaAliasAndIsolation(t *testing.T) {
	if cls := ClassifyErrorWithBody(http.StatusServiceUnavailable, "no available channel", []byte("no available channel"), 0, "cr"); !cls.ModelScoped {
		t.Fatalf("cr alias did not reach the croli channel rule: %+v", cls)
	}
	for _, provider := range []string{"dahl", "free-pi", "freebuff", "minimax-code", "opencode"} {
		if _, ok := classifyCroli(http.StatusServiceUnavailable, "no available channel", provider); ok {
			t.Fatalf("%s picked up the croli channel verdict", provider)
		}
	}
}
