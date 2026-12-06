package providers

import (
	"net/http"
	"testing"
)

// DeepAI Code answers a revoked/invalidated session with 401 auth_required,
// not the generic "unauthorized" / "invalid api key" text. That verdict must
// deactivate the connection on the first sighting so the router rotates to a
// healthy account instead of locking the dead one for a minute and drawing it
// again on the next request.
func TestClassifyDeepAIAuthRequiredDeactivates(t *testing.T) {
	tests := []struct {
		name       string
		provider   string
		statusCode int
		body       string
		want       bool
	}{
		{
			name:       "deepai auth_required",
			provider:   "deepai",
			statusCode: http.StatusUnauthorized,
			body:       `{"error":{"message":"Sign in to DeepAI to use DeepAI Code.","type":"auth_required","code":"auth_required"}}`,
			want:       true,
		},
		{
			name:       "deepai sign in prose only",
			provider:   "deepai",
			statusCode: http.StatusUnauthorized,
			body:       `{"error":{"message":"Sign in to DeepAI to use DeepAI Code."}}`,
			want:       true,
		},
		{
			name:       "other provider 401",
			provider:   "openai",
			statusCode: http.StatusUnauthorized,
			body:       `{"error":{"type":"auth_required"}}`,
			want:       false,
		},
		{
			name:       "deepai non-401",
			provider:   "deepai",
			statusCode: http.StatusForbidden,
			body:       `{"error":{"type":"auth_required"}}`,
			want:       false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cls := ClassifyErrorForProvider(tt.statusCode, tt.body, 0, tt.provider)
			if cls.DeactivateKey != tt.want {
				t.Errorf("DeactivateKey = %v, want %v (class %+v)", cls.DeactivateKey, tt.want, cls)
			}
		})
	}
}

func TestLooksLikePermanentFailureAuthRequired(t *testing.T) {
	if !LooksLikePermanentFailure(`{"error":{"code":"auth_required"}}`) {
		t.Error("auth_required must be reported as a permanent credential failure")
	}
}

// The lane's other refusals, from the shipped client's
// deepAIAccountRejectionCode set. None of them means "wait a minute": the
// version guard blames our build (never the key), a refused check-in needs a
// new sign-in, a host binding needs the operator, and a model gate covers that
// model only.
func TestClassifyDeepAILane(t *testing.T) {
	tests := []struct {
		name           string
		provider       string
		statusCode     int
		body           string
		wantMatched    bool
		wantFallback   bool
		wantDeactivate bool
		wantModelScope bool
		wantExhausted  bool
		wantCooldown   int
	}{
		{
			name:         "426 marks lane_version_unsupported",
			provider:     "deepai",
			statusCode:   http.StatusUpgradeRequired,
			body:         `{"error":{"code":"lane_version_unsupported"}}`,
			wantMatched:  true,
			wantFallback: true,
			wantCooldown: 0,
		},
		{
			name:         "426 body without a code still blames the build",
			provider:     "deepai",
			statusCode:   http.StatusUpgradeRequired,
			body:         `too many tries`,
			wantMatched:  true,
			wantFallback: true,
		},
		{
			name:           "check_in_refused deactivates the key",
			provider:       "deepai",
			statusCode:     http.StatusUnauthorized,
			body:           `{"error":{"code":"check_in_refused","message":"Check-in refused."}}`,
			wantMatched:    true,
			wantFallback:   true,
			wantDeactivate: true,
		},
		{
			name:         "machine_bound parks the connection",
			provider:     "deepai",
			statusCode:   http.StatusForbidden,
			body:         `{"error":{"code":"machine_bound"}}`,
			wantMatched:  true,
			wantFallback: true,
			wantCooldown: cooldownBannedAccount,
		},
		{
			name:         "network_bound parks the connection",
			provider:     "deepai",
			statusCode:   http.StatusForbidden,
			body:         `{"error":{"code":"network_bound"}}`,
			wantMatched:  true,
			wantFallback: true,
			wantCooldown: cooldownBannedAccount,
		},
		{
			name:           "pro_required is model scoped",
			provider:       "deepai",
			statusCode:     http.StatusForbidden,
			body:           `{"error":{"code":"pro_required"}}`,
			wantMatched:    true,
			wantFallback:   true,
			wantModelScope: true,
			wantExhausted:  true,
			wantCooldown:   cooldownBannedAccount,
		},
		{
			name:           "theos_exhausted is model scoped and exhausted",
			provider:       "deepai",
			statusCode:     http.StatusTooManyRequests,
			body:           `{"error":{"code":"theos_exhausted"}}`,
			wantMatched:    true,
			wantFallback:   true,
			wantModelScope: true,
			wantExhausted:  true,
			wantCooldown:   cooldownBannedAccount,
		},
		{
			name:         "free lane alias resolves to the same rules",
			provider:     "daifree",
			statusCode:   http.StatusUpgradeRequired,
			body:         `{"error":{"code":"lane_version_unsupported"}}`,
			wantMatched:  true,
			wantFallback: true,
			wantCooldown: 0,
		},
		{
			name:           "another provider keeps the generic verdict",
			provider:       "openai",
			statusCode:     http.StatusUpgradeRequired,
			body:           `{"error":{"code":"lane_version_unsupported"}}`,
			wantMatched:    false,
			wantFallback:   false,
			wantDeactivate: false,
			wantModelScope: false,
			wantExhausted:  false,
			wantCooldown:   0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cls := ClassifyErrorForProvider(tt.statusCode, tt.body, 0, tt.provider)
			if tt.wantMatched && !cls.ShouldFallback {
				t.Errorf("verdict did not match (class %+v)", cls)
			}
			if !tt.wantMatched {
				if cls.DeactivateKey || cls.ModelScoped || cls.Exhausted {
					t.Errorf("verdict leaked into another provider: %+v", cls)
				}
				return
			}
			if cls.DeactivateKey != tt.wantDeactivate {
				t.Errorf("DeactivateKey = %v, want %v", cls.DeactivateKey, tt.wantDeactivate)
			}
			if cls.ModelScoped != tt.wantModelScope {
				t.Errorf("ModelScoped = %v, want %v", cls.ModelScoped, tt.wantModelScope)
			}
			if cls.Exhausted != tt.wantExhausted {
				t.Errorf("Exhausted = %v, want %v", cls.Exhausted, tt.wantExhausted)
			}
			if cls.CooldownMs != tt.wantCooldown {
				t.Errorf("CooldownMs = %d, want %d", cls.CooldownMs, tt.wantCooldown)
			}
		})
	}
}

// A refused check-in is a revoked sign-in, not a throttle: the operator has to
// sign in again, so the stored error must read as a permanent credential
// failure rather than "try later".
func TestLooksLikePermanentFailureCheckInRefused(t *testing.T) {
	if !LooksLikePermanentFailure(`{"error":{"code":"check_in_refused"}}`) {
		t.Error("check_in_refused must be reported as a permanent credential failure")
	}
	if LooksLikePermanentFailure(`{"error":{"code":"lane_version_unsupported"}}`) {
		t.Error("lane_version_unsupported must not be reported as a credential failure")
	}
}
