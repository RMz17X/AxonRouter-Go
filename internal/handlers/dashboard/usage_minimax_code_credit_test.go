package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"axonrouter/proxy/internal/db"
)

// A successful MiniMax Code quota read stores the balance it observed, so
// the quota page can rank the accounts by it without reading every
// account first.
//
// A read that failed stores nothing: an unknown balance must stay unknown
// rather than become a stored zero, which would put the account at the
// bottom of the ranking as if it were broke.
func TestMiniMaxCreditBalancePersistedOnQuotaRead(t *testing.T) {
	repo := pgConnRepo(t)
	if err := db.EnsureMinimaxClaimStateTable(repo.RawDB()); err != nil {
		t.Fatalf("EnsureMinimaxClaimStateTable: %v", err)
	}

	// The upstream answers the workspace read with a credits balance and
	// the membership read with nothing that would change it.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/api/user/info":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{"userInfo": map[string]any{"realUserID": "42"}},
			})
		case "/matrix/api/v1/user/get_user_extra_info":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"workspaces": []any{
						map[string]any{
							"workspace_id":      "ws-1",
							"workspace_type":    0,
							"has_token_plan":    false,
							"op_credit_summary": map[string]any{"total_remaining_amount": "4321"},
						},
					},
				},
			})
		case "/matrix/api/v1/commerce/get_membership_info":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{}})
		}
	}))
	defer srv.Close()
	restore := stubMiniMaxClaimSite(t, "minimax-code-global", srv.URL)
	defer restore()

	connID := "persist-credit-conn"
	ctx := withMiniMaxCreditTarget(t.Context(), repo, connID)

	res := fetchMiniMaxCodeUsage(ctx, "minimax-code-global", "at", "42")
	credits, ok := res.quotas["Credits"].(map[string]any)
	if !ok {
		t.Fatalf("the read produced no credits row: %+v", res.quotas)
	}
	if got := credits["total"]; got != float64(4321) {
		t.Fatalf("credits total = %v, want 4321", got)
	}

	// The balance is stored against the connection.
	balances := repo.MiniMaxCreditBalances("minimax-code-global")
	if len(balances) != 0 {
		// The connection is not a providerConnections row in this test, so
		// the provider-scoped batch reader does not see it; the row itself
		// is what matters.
		t.Logf("provider-scoped balances: %v", balances)
	}
	var stored float64
	if err := repo.QueryRow(
		`SELECT creditBalance FROM minimaxClaimState WHERE connectionId = ?`, connID).Scan(&stored); err != nil {
		t.Fatalf("the balance was not stored: %v", err)
	}
	if stored != 4321 {
		t.Fatalf("stored balance = %v, want 4321", stored)
	}
}

// A failed read stores nothing. The account's stored balance keeps the
// value it had, and an account that never had one stays unknown.
func TestMiniMaxCreditBalanceNotPersistedOnFailedRead(t *testing.T) {
	repo := pgConnRepo(t)
	if err := db.EnsureMinimaxClaimStateTable(repo.RawDB()); err != nil {
		t.Fatalf("EnsureMinimaxClaimStateTable: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	restore := stubMiniMaxClaimSite(t, "minimax-code-global", srv.URL)
	defer restore()

	connID := "failed-credit-conn"
	ctx := withMiniMaxCreditTarget(t.Context(), repo, connID)

	res := fetchMiniMaxCodeUsage(ctx, "minimax-code-global", "at", "42")
	if len(res.quotas) != 0 {
		t.Fatalf("the failed read produced quotas: %+v", res.quotas)
	}

	var stored float64
	err := repo.QueryRow(
		`SELECT creditBalance FROM minimaxClaimState WHERE connectionId = ?`, connID).Scan(&stored)
	if err == nil {
		t.Fatalf("a failed read stored a balance: %v", stored)
	}
}
