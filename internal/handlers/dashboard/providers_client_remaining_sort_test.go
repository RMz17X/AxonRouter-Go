package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"axonrouter/proxy/internal/db"
)

// The providers/client list accepts sort=remaining-desc and
// sort=remaining-asc for any provider filter: the accounts are ranked by
// the binding quota window the server stored for them, so the order is
// global rather than a ranking inside the fetched page.
func TestProvidersClientRemainingSort(t *testing.T) {
	repo := pgConnRepo(t)
	if err := db.EnsureQuotaSnapshotStateTable(repo.RawDB()); err != nil {
		t.Fatalf("EnsureQuotaSnapshotStateTable: %v", err)
	}
	h := &DashboardHandler{Repo: repo}

	// The seed order sets the priorities: the first row seeded has the
	// lowest priority, so the established (priority) order is the REVERSE
	// of the remaining order. A sort that changed nothing would leave
	// rs-low first.
	for _, id := range []string{"rs-low", "rs-mid", "rs-high", "rs-unknown"} {
		if err := repo.CreateProviderConnectionFull(id, "codex", "oauth", id+"@example.com", nil, "{}"); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}
	for id, pct := range map[string]float64{"rs-low": 5, "rs-mid": 50, "rs-high": 95} {
		p := pct
		rows := []db.QuotaSnapshotRow{
			{QuotaName: "weekly", Used: 100 - p, Total: 100, RemainingPct: &p},
		}
		if err := repo.UpsertQuotaSnapshots(context.Background(), id, "codex", "plus", rows); err != nil {
			t.Fatalf("snapshot %s: %v", id, err)
		}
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

	// Descending: the fullest account leads, the account whose quota was
	// never read trails it.
	desc := ids("?provider=codex&sort=remaining-desc")
	if len(desc) != 4 {
		t.Fatalf("codex page = %v, want four connections", desc)
	}
	if desc[0] != "rs-high" {
		t.Fatalf("descending page starts with %q, want rs-high: %v", desc[0], desc)
	}
	if desc[len(desc)-1] != "rs-unknown" {
		t.Fatalf("descending page ends with %q, want the unknown remaining rs-unknown: %v", desc[len(desc)-1], desc)
	}

	// Ascending: the same ranking read the other way.
	asc := ids("?provider=codex&sort=remaining-asc")
	if len(asc) != 4 {
		t.Fatalf("codex page = %v, want four connections", asc)
	}
	if asc[0] != "rs-low" {
		t.Fatalf("ascending page starts with %q, want rs-low: %v", asc[0], asc)
	}
	if asc[len(asc)-1] != "rs-unknown" {
		t.Fatalf("ascending page ends with %q, want the unknown remaining rs-unknown: %v", asc[len(asc)-1], asc)
	}

	// Without the sort the established (priority) order stands.
	unsorted := ids("?provider=codex")
	if len(unsorted) != 4 {
		t.Fatalf("codex page = %v, want four connections", unsorted)
	}
	if unsorted[0] != "rs-low" {
		t.Fatalf("the unsorted page starts with %q, want rs-low by priority: %v", unsorted[0], unsorted)
	}
}
