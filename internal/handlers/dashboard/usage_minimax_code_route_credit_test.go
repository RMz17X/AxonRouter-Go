package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/go-chi/chi/v5"

	"axonrouter/proxy/internal/db"
	"axonrouter/proxy/internal/db/dbtest"
)

// The production path is the quota read the tracker makes: GET
// /api/usage/{connectionId}. That request carries the connection id in
// the route, and the read happens deep in the provider dispatch, which has
// no repository of its own.
//
// This pins that the balance such a read observed reaches the ledger
// under the RIGHT connection — the one the route named. A read that
// stored the balance against the wrong connection (or none) would leave
// the ranking empty while the quota page looked healthy.
func TestMiniMaxCreditBalancePersistedFromRouteParam(t *testing.T) {
	// The production seam resolves the repository from the process-wide
	// database handle, so this test has to own that handle: a throwaway
	// schema, pointed at by DATABASE_URL.
	dsn, cleanupDSN, err := dbtest.NewSchemaDSN("minimax_route")
	if err != nil {
		t.Skipf("skipping database-backed test: %v", err)
	}
	defer cleanupDSN()

	oldURL, hadURL := os.LookupEnv("DATABASE_URL")
	t.Setenv("DATABASE_URL", dsn)
	db.ResetGlobalDatabaseForTest(t)
	if err := db.InitGlobalDatabase(); err != nil {
		t.Fatalf("InitGlobalDatabase: %v", err)
	}
	defer func() {
		if hadURL {
			_ = os.Setenv("DATABASE_URL", oldURL)
		} else {
			_ = os.Unsetenv("DATABASE_URL")
		}
	}()

	conn, err := db.GetConnection()
	if err != nil {
		t.Fatalf("GetConnection: %v", err)
	}
	if err := db.EnsureMinimaxClaimStateTable(conn); err != nil {
		t.Fatalf("EnsureMinimaxClaimStateTable: %v", err)
	}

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
							"op_credit_summary": map[string]any{"total_remaining_amount": "777"},
						},
					},
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{}})
		}
	}))
	defer srv.Close()
	restore := stubMiniMaxClaimSite(t, "minimax-code-global", srv.URL)
	defer restore()

	// The request the tracker makes, through the real router, so the
	// route param is in the context the read runs under.
	//
	// The context is detached exactly the way the quota handler detaches
	// it (context.WithoutCancel): the read must survive the browser
	// cancelling the request, and the route param has to survive the
	// detachment with it.
	r := chi.NewRouter()
	r.Get("/api/usage/{connectionId}", func(w http.ResponseWriter, req *http.Request) {
		fetchCtx := context.WithoutCancel(req.Context())
		res := fetchMiniMaxCodeUsage(fetchCtx, "minimax-code-global", "at", "42")
		credits, ok := res.quotas["Credits"].(map[string]any)
		if !ok {
			t.Errorf("the read produced no credits row: %+v", res.quotas)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"total": credits["total"]})
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/usage/route-conn-1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}

	// The balance landed under the connection the route named.
	var stored float64
	if err := db.NewRepo(conn).QueryRow(
		`SELECT creditBalance FROM minimaxClaimState WHERE connectionId = ?`,
		"route-conn-1").Scan(&stored); err != nil {
		t.Fatalf("the balance was not stored against the routed connection: %v", err)
	}
	if stored != 777 {
		t.Fatalf("stored balance = %v, want 777", stored)
	}
}
