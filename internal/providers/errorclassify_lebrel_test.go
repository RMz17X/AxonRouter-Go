package providers

import (
	"net/http"
	"testing"
)

func TestClassifyLebrel(t *testing.T) {
	tests := []struct {
		name        string
		status      int
		body        string
		wantOK      bool
		wantDeact   bool
		wantScoped  bool
		wantExhaust bool
		wantFB      bool
		wantCoolMS  int
	}{
		{
			name:       "a model the free endpoint does not carry parks the model, never the account",
			status:     http.StatusNotFound,
			body:       `{"error":{"message":"lebrel: model_not_allowed"}}`,
			wantOK:     true,
			wantScoped: true,
			wantFB:     true,
			wantCoolMS: 60 * 1000,
		},
		{
			name:       "the plain wording of the same verdict parks the model too",
			status:     http.StatusNotFound,
			body:       `{"error":{"message":"lebrel: the free endpoint does not serve lebrel/glm-5.3-flash-uncensored"}}`,
			wantOK:     true,
			wantScoped: true,
			wantFB:     true,
			wantCoolMS: 60 * 1000,
		},
		{
			name:        "an exhausted account parks the ACCOUNT until the daily reset",
			status:      http.StatusBadGateway,
			body:        `{"error":{"code":"all_accounts_exhausted","message":"all lebrel accounts are exhausted"}}`,
			wantOK:      true,
			wantExhaust: true,
			wantFB:      true,
		},
		{
			name:        "a spent picture allowance parks the account until the daily reset",
			status:      http.StatusBadGateway,
			body:        `{"error":{"code":"pictures_day_used","message":"all lebrel accounts are out of pictures; the free allowance resets at 00:00 UTC"}}`,
			wantOK:      true,
			wantExhaust: true,
			wantFB:      true,
		},
		{
			name:      "a refused bridge key retires the connection",
			status:    http.StatusUnauthorized,
			body:      `{"error":{"code":"invalid_api_key","message":"invalid bridge key"}}`,
			wantOK:    true,
			wantDeact: true,
			wantFB:    true,
		},
		{
			name:      "a failed re-login retires the connection, not the accounts",
			status:    http.StatusUnauthorized,
			body:      `{"error":{"message":"lebrel re-login failed"}}`,
			wantOK:    true,
			wantDeact: true,
			wantFB:    true,
		},
		{
			name:   "an ordinary 429 is left to the generic rules",
			status: http.StatusTooManyRequests,
			body:   `{"error":{"message":"rate limited"}}`,
		},
		{
			name:   "a 502 without the pool wording is not an exhaustion verdict",
			status: http.StatusBadGateway,
			body:   `{"error":{"message":"upstream crashed"}}`,
		},
		{
			name:   "a 404 without the model wording is not a model verdict",
			status: http.StatusNotFound,
			body:   `{"error":{"message":"no such route"}}`,
		},
		{
			// The upstream refuses a REQUEST it will not accept. It says
			// nothing about the model, the account or the credential, so
			// nothing is parked and the connection is not retired: a
			// cooldown here would take a working connection out of service
			// over a request the client can fix by changing what it sends.
			name:   "a refused request parks nothing",
			status: http.StatusBadRequest,
			body:   `{"error":{"code":"agent_request_failed","message":"Agent request could not be completed"}}`,
			wantOK: true,
		},
		{
			name:   "the plain wording of the same refusal parks nothing either",
			status: http.StatusBadRequest,
			body:   `{"error":{"message":"Agent request could not be completed"}}`,
			wantOK: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cls, ok := classifyLebrel(tt.status, tt.body, "lebrel")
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
			if cls.Exhausted != tt.wantExhaust {
				t.Errorf("Exhausted = %v, want %v", cls.Exhausted, tt.wantExhaust)
			}
			if cls.ShouldFallback != tt.wantFB {
				t.Errorf("ShouldFallback = %v, want %v", cls.ShouldFallback, tt.wantFB)
			}
			if tt.wantCoolMS != 0 && cls.CooldownMs != tt.wantCoolMS {
				t.Errorf("CooldownMs = %d, want %d", cls.CooldownMs, tt.wantCoolMS)
			}
			// The daily-reset park runs to the next UTC midnight, so it is
			// a computed instant and not a fixed hour. The bound is what
			// matters: it must cover the rest of the day and no more.
			if tt.wantExhaust {
				if cls.CooldownMs <= 0 || cls.CooldownMs > 24*60*60*1000 {
					t.Errorf("the daily-reset cooldown = %d ms, want a value within the day", cls.CooldownMs)
				}
			}
		})
	}
}

// TestClassifyLebrelViaAliasAndIsolation pins the alias and the provider
// fence: `lb` reaches the rule, siblings never do.
func TestClassifyLebrelViaAliasAndIsolation(t *testing.T) {
	if cls := ClassifyErrorWithBody(http.StatusNotFound, "model_not_allowed", []byte("model_not_allowed"), 0, "lb"); !cls.ModelScoped {
		t.Fatalf("lb alias did not reach the lebrel model rule: %+v", cls)
	}
	for _, provider := range []string{"dahl", "free-pi", "freebuff", "croli", "openai"} {
		if _, ok := classifyLebrel(http.StatusNotFound, "model_not_allowed", provider); ok {
			t.Fatalf("%s picked up the lebrel model verdict", provider)
		}
	}
}
