package providers

import (
	"net/http"
	"strings"
	"testing"
)

func TestClassifySpentCredential(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
		want   bool
	}{
		{name: "402 payment required", status: http.StatusPaymentRequired, body: "", want: true},
		{name: "dahl quota body", status: http.StatusPaymentRequired, body: `{"error":{"code":"insufficient_quota","message":"available tokens exhausted"}}`, want: true},
		{name: "401 invalid api key", status: http.StatusUnauthorized, body: `{"error":{"code":"invalid_api_key","message":"invalid API token"}}`, want: true},
		{name: "403 revoked key", status: http.StatusForbidden, body: `{"error":{"message":"API key not valid. Please pass a valid API key."}}`, want: true},
		{name: "403 insufficient balance", status: http.StatusForbidden, body: `{"error":{"message":"insufficient credit balance"}}`, want: true},
		{name: "429 is a throttle, not a dead key", status: http.StatusTooManyRequests, body: `{"error":{"message":"rate limit"}}`, want: false},
		{name: "403 without a credential marker", status: http.StatusForbidden, body: `{"error":{"message":"region not supported"}}`, want: false},
		{name: "500 is not a credential verdict", status: http.StatusInternalServerError, body: `{"error":{"message":"insufficient_quota"}}`, want: false},
		{name: "402 insufficient account funds stays model-scoped", status: http.StatusPaymentRequired, body: `{"error":{"message":"Insufficient account funds"}}`, want: false},
		{name: "402 insufficient funds stays model-scoped", status: http.StatusPaymentRequired, body: `{"error":{"message":"insufficient funds for this model"}}`, want: false},
		{name: "402 insufficient funds but credits exhausted is spent", status: http.StatusPaymentRequired, body: `{"error":{"message":"insufficient funds: credits are exhausted"}}`, want: true},
		{name: "403 billing address check is not a spent credential", status: http.StatusForbidden, body: `{"error":{"message":"billing address verification required"}}`, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cls := ClassifyErrorWithBody(tt.status, strings.ToLower(tt.body), []byte(tt.body), 0, "someprovider")
			if cls.DeactivateKey != tt.want {
				t.Fatalf("DeactivateKey = %v, want %v (%+v)", cls.DeactivateKey, tt.want, cls)
			}
			if tt.want && !cls.Exhausted {
				t.Fatalf("a spent credential must be marked exhausted: %+v", cls)
			}
			if tt.want && cls.CooldownMs != 0 {
				t.Fatalf("a disabled connection must not carry a cooldown: %d", cls.CooldownMs)
			}
		})
	}
}

// TestSpentCredentialLeavesFreePiAlone guards the earlier decision: free-pi's
// refusals are model-scoped by contract and must never disable the account.
func TestSpentCredentialLeavesFreePiAlone(t *testing.T) {
	body := []byte(`{"code":"model_requires_credits","message":"insufficient_quota for this seat"}`)
	cls := ClassifyErrorWithBody(http.StatusForbidden, string(body), body, 0, "free-pi")
	if cls.DeactivateKey {
		t.Fatalf("free-pi refusal deactivated the account: %+v", cls)
	}
	if !cls.ModelScoped {
		t.Fatalf("free-pi refusal stopped being model-scoped: %+v", cls)
	}
}

// TestSpentCredentialRespectsProviderPolicy pins the ownership rule: a provider
// that decides its own credential outcome is never overridden by the generic
// rule, whatever the marker text says.
func TestSpentCredentialRespectsProviderPolicy(t *testing.T) {
	if _, ok := classifySpentCredential(http.StatusPaymentRequired, "insufficient_quota", "minimax-code"); ok {
		t.Fatal("the generic rule claimed a minimax-code 402, which has its own policy")
	}
	if _, ok := classifySpentCredential(http.StatusPaymentRequired, "insufficient_quota", "mmc"); ok {
		t.Fatal("the alias must inherit the provider's own policy")
	}
	if _, ok := classifySpentCredential(http.StatusPaymentRequired, "insufficient_quota", "dahl"); !ok {
		t.Fatal("a provider without its own policy must still be covered")
	}
}
