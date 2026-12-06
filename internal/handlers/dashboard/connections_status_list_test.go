package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"testing"
)

// GET /api/connections?status=... must filter over the provider's whole list
// and report the filtered total, not the roster size: the roster's pager
// trusts X-Total-Count, and a status filter that only looked at the current
// page slice would promise pages that hold nothing (or hide the disabled
// account the operator opened the filter to find).
func TestGetConnections_StatusFilter(t *testing.T) {
	repo := pgConnRepo(t)
	h := &DashboardHandler{Repo: repo}

	seed := []struct {
		id       string
		provider string
		active   bool
	}{
		{id: "list-active-a", provider: "listprov", active: true},
		{id: "list-active-b", provider: "listprov", active: true},
		{id: "list-inactive-a", provider: "listprov", active: false},
		{id: "list-other", provider: "otherprov", active: false},
	}
	for _, row := range seed {
		if err := repo.CreateProviderConnectionFull(row.id, row.provider, "oauth", row.id+"@example.com", nil, `{}`); err != nil {
			t.Fatalf("seed %s: %v", row.id, err)
		}
		if !row.active {
			if err := repo.SetConnectionStatus(row.id, false); err != nil {
				t.Fatalf("disable %s: %v", row.id, err)
			}
		}
	}

	tests := []struct {
		name      string
		query     string
		want      []string
		wantTotal int
	}{
		{
			name:      "inactive bucket, provider scoped",
			query:     "/api/connections?provider=listprov&status=inactive&page=1&pageSize=10",
			want:      []string{"list-inactive-a"},
			wantTotal: 1,
		},
		{
			name:      "active bucket, provider scoped",
			query:     "/api/connections?provider=listprov&status=active&page=1&pageSize=10",
			want:      []string{"list-active-a", "list-active-b"},
			wantTotal: 2,
		},
		{
			name:      "no status filter keeps the whole provider",
			query:     "/api/connections?provider=listprov&page=1&pageSize=10",
			want:      []string{"list-active-a", "list-active-b", "list-inactive-a"},
			wantTotal: 3,
		},
		{
			name:      "status filter crosses providers when unscoped",
			query:     "/api/connections?status=inactive&page=1&pageSize=10",
			want:      []string{"list-inactive-a", "list-other"},
			wantTotal: 2,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.HandleGetConnections(rec, httptest.NewRequest(http.MethodGet, tt.query, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}

			var rows []map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil {
				t.Fatalf("decode body: %v (body %s)", err, rec.Body.String())
			}
			got := make([]string, 0, len(rows))
			for _, row := range rows {
				id, _ := row["id"].(string)
				got = append(got, id)
			}
			sort.Strings(got)
			sort.Strings(tt.want)
			if len(got) != len(tt.want) {
				t.Fatalf("ids = %v, want %v", got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Fatalf("ids = %v, want %v", got, tt.want)
				}
			}

			totalHeader := rec.Header().Get("X-Total-Count")
			if totalHeader == "" {
				t.Fatal("X-Total-Count missing")
			}
			total, err := strconv.Atoi(totalHeader)
			if err != nil {
				t.Fatalf("X-Total-Count = %q: %v", totalHeader, err)
			}
			if total != tt.wantTotal {
				t.Fatalf("X-Total-Count = %d, want %d", total, tt.wantTotal)
			}
		})
	}
}
