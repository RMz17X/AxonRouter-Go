package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"axonrouter/proxy/internal/db"
)

// The providers/client list honours sort=credit-desc for the two MiniMax
// Code providers: the page leads with the accounts that hold the most
// credits, across every account rather than within the page.
//
// The mode is a MiniMax Code feature. On every other provider the sort
// parameter changes nothing, so a caller that sends it for another
// provider keeps the established order.
func TestProvidersClientCreditSort(t *testing.T) {
	repo := pgConnRepo(t)
	if err := db.EnsureMinimaxClaimStateTable(repo.RawDB()); err != nil {
		t.Fatalf("EnsureMinimaxClaimStateTable: %v", err)
	}
	if err := db.EnsureMiniMaxBalanceStateTable(repo.RawDB()); err != nil {
		t.Fatalf("EnsureMiniMaxBalanceStateTable: %v", err)
	}
	h := &DashboardHandler{Repo: repo}

	// The seed order sets the priorities: the first row seeded has the
	// lowest priority, so the established (priority) order is the
	// REVERSE of the credit order. A sort that changed nothing would
	// leave cs-poor first.
	for _, seed := range []struct{ id, provider string }{
		{"cs-poor", "minimax-code-global"},
		{"cs-rich", "minimax-code-global"},
		{"cs-unknown", "minimax-code-global"},
		{"cs-codex", "codex"},
	} {
		if err := repo.CreateProviderConnectionFull(seed.id, seed.provider, "oauth", seed.id+"@example.com", nil, "{}"); err != nil {
			t.Fatalf("seed %s: %v", seed.id, err)
		}
	}
	if err := repo.RecordMiniMaxCreditBalance("cs-rich", 5000); err != nil {
		t.Fatalf("record rich balance: %v", err)
	}
	if err := repo.RecordMiniMaxCreditBalance("cs-poor", 1); err != nil {
		t.Fatalf("record poor balance: %v", err)
	}

	r := chi.NewRouter()
	r.Get("/api/providers/client", h.HandleGetProvidersClient)

	ids := func(query string) []string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/providers/client"+query, nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: status %d: %s", query, rec.Code, rec.Body.String())
		}
		var out struct {
			Connections []struct {
				ID string `json:"id"`
			} `json:"connections"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		got := make([]string, 0, len(out.Connections))
		for _, c := range out.Connections {
			got = append(got, c.ID)
		}
		return got
	}

	// The credit sort puts the rich account first and the account with an
	// unknown balance last.
	minimax := ids("?provider=minimax-code-global&sort=credit-desc")
	if len(minimax) != 3 {
		t.Fatalf("minimax page = %v, want three connections", minimax)
	}
	if minimax[0] != "cs-rich" {
		t.Fatalf("minimax page starts with %q, want cs-rich: %v", minimax[0], minimax)
	}
	if minimax[len(minimax)-1] != "cs-unknown" {
		t.Fatalf("minimax page ends with %q, want the unknown balance cs-unknown: %v", minimax[len(minimax)-1], minimax)
	}

	// Without the sort the established (priority) order stands, and it is
	// the reverse of the credit order.
	unsorted := ids("?provider=minimax-code-global")
	if len(unsorted) != 3 {
		t.Fatalf("minimax page = %v, want three connections", unsorted)
	}
	if unsorted[0] != "cs-poor" {
		t.Fatalf("the unsorted page starts with %q, want cs-poor by priority: %v", unsorted[0], unsorted)
	}

	// A provider that carries no credits balance keeps its order, even
	// when the sort is asked for.
	codexSorted := ids("?provider=codex&sort=credit-desc")
	if len(codexSorted) != 1 || codexSorted[0] != "cs-codex" {
		t.Fatalf("codex page = %v, want just cs-codex", codexSorted)
	}
}
