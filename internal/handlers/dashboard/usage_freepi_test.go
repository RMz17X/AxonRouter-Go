package dashboard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"axonrouter/proxy/internal/providers"
)

// TestValidateFreePi pins the connection Check: free-pi has no key-listing
// endpoint to probe (/v1/models answers 404), so the Check reads GET /me — the
// same account call the CLI polls. 200 proves the session token is live,
// 401/403 mean it expired or was revoked server-side.
func TestValidateFreePi(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		want    bool
		wantMsg string
	}{
		{name: "live token", status: http.StatusOK, want: true},
		{name: "revoked token", status: http.StatusUnauthorized, want: false, wantMsg: "Invalid or expired free-pi session token"},
		{name: "forbidden token", status: http.StatusForbidden, want: false, wantMsg: "Invalid or expired free-pi session token"},
		{name: "upstream trouble is not a key verdict", status: http.StatusBadGateway, want: false, wantMsg: "free-pi API error (502)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got := r.Header.Get("Authorization"); got != "Bearer fp-jwt" {
					t.Errorf("Authorization = %q, want Bearer fp-jwt", got)
				}
				w.WriteHeader(tt.status)
			}))
			defer srv.Close()
			prev := freePiMeURL
			freePiMeURL = srv.URL
			t.Cleanup(func() { freePiMeURL = prev })

			cfg := providers.KnownProviders["free-pi"]
			out := validateFreePi(context.Background(), cfg, "fp-jwt")
			if out.valid != tt.want {
				t.Errorf("valid = %v, want %v (message %q)", out.valid, tt.want, out.message)
			}
			if !out.supported {
				t.Error("supported = false, want true: free-pi validation is supported")
			}
			if tt.wantMsg != "" && out.message != tt.wantMsg {
				t.Errorf("message = %q, want %q", out.message, tt.wantMsg)
			}
		})
	}
}

// TestFetchFreePiUsage pins the quota tracker against the real /me shape: the
// daily allowance renders as a used/total pair (with the refill instant as
// resetAt), and the credit wallets render as availability rows.
func TestFetchFreePiUsage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer fp-jwt" {
			t.Errorf("Authorization = %q, want Bearer fp-jwt", got)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{
			"user_id":"u1","handle":"ricki","tier":"signed_in",
			"remaining_usd_today":2.5,"cap_usd_today":10,
			"credit_usd":1500,"premium_credits":40,"refill_at":"2026-12-01T00:00:00Z"
		}`))
	}))
	defer srv.Close()
	prev := freePiMeURL
	freePiMeURL = srv.URL
	t.Cleanup(func() { freePiMeURL = prev })

	res := fetchFreePiUsage(context.Background(), "fp-jwt")
	if res.message != "" {
		t.Fatalf("unexpected message %q", res.message)
	}

	allowance, ok := res.quotas["Daily allowance"].(map[string]any)
	if !ok {
		t.Fatalf("Daily allowance row missing: %v", res.quotas)
	}
	if used, _ := allowance["used"].(float64); used != 7.5 {
		t.Errorf("allowance used = %v, want 7.5 (cap 10 − remaining 2.5)", allowance["used"])
	}
	if total, _ := allowance["total"].(float64); total != 10 {
		t.Errorf("allowance total = %v, want 10", allowance["total"])
	}
	if reset, _ := allowance["resetAt"].(string); reset != "2026-12-01T00:00:00Z" {
		t.Errorf("allowance resetAt = %v, want the refill instant", allowance["resetAt"])
	}

	credits, ok := res.quotas["Credits"].(map[string]any)
	if !ok {
		t.Fatalf("Credits row missing: %v", res.quotas)
	}
	if b, _ := credits["isCreditBalance"].(bool); !b {
		t.Errorf("Credits row isCreditBalance = %v, want true", credits["isCreditBalance"])
	}
	if total, _ := credits["total"].(float64); total != 1500 {
		t.Errorf("Credits total = %v, want 1500", credits["total"])
	}
	if _, ok := res.quotas["Premium credits"]; !ok {
		t.Errorf("Premium credits row missing: %v", res.quotas)
	}
}

// TestFetchFreePiUsageAuthFailure makes sure a revoked token reads as an auth
// failure, not as an empty wallet.
func TestFetchFreePiUsageAuthFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	prev := freePiMeURL
	freePiMeURL = srv.URL
	t.Cleanup(func() { freePiMeURL = prev })

	res := fetchFreePiUsage(context.Background(), "fp-jwt")
	if res.quotas != nil && len(res.quotas) > 0 {
		t.Fatalf("expected no quota rows on 401, got %v", res.quotas)
	}
	if res.message == "" {
		t.Fatal("expected an auth-failure message")
	}
}
