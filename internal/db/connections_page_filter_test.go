package db_test

import (
	"context"
	"sort"
	"strings"
	"testing"

	"axonrouter/proxy/internal/db"
)

// The roster's status filter is answered by PostgreSQL over the provider's
// whole list, not by the snapshot's page slice: an account the operator wants
// to re-enable may sit on page 40. This pins the SQL predicate to the enabled
// flag (active = isActive 1, inactive = not 1), the provider scoping, the
// interaction with the identity search, and that the reported total is the
// filtered count so the pager cannot promise pages that hold nothing.
func TestProviderConnectionsPageFilter(t *testing.T) {
	repo := pgBulkRepo(t)
	ctx := context.Background()

	seed := []struct {
		id       string
		provider string
		email    string
		active   int
	}{
		{id: "mix-active-a", provider: "mixprov", email: "alpha@example.com", active: 1},
		{id: "mix-active-b", provider: "mixprov", email: "beta@example.com", active: 1},
		{id: "mix-inactive-a", provider: "mixprov", email: "gamma@example.com", active: 0},
		{id: "mix-inactive-b", provider: "mixprov", email: "delta@example.com", active: 0},
		{id: "other-active", provider: "otherprov", email: "alpha@example.com", active: 1},
	}
	for _, row := range seed {
		_, err := repo.RawDB().ExecContext(ctx, `
			INSERT INTO providerConnections (id, provider, authType, name, email, data, isActive, createdAt, updatedAt)
			VALUES ($1, $2, 'oauth', $1, $3, '{}'::jsonb, $4, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
			row.id, row.provider, row.email, row.active)
		if err != nil {
			t.Fatalf("seed %s: %v", row.id, err)
		}
	}

	tests := []struct {
		name      string
		filter    db.ProviderConnectionsPageFilter
		want      []string
		wantTotal int
	}{
		{
			name:      "active bucket is the enabled rows of the provider",
			filter:    db.ProviderConnectionsPageFilter{Provider: "mixprov", Status: "active", Limit: 50},
			want:      []string{"mix-active-a", "mix-active-b"},
			wantTotal: 2,
		},
		{
			name:      "inactive bucket is the disabled rows of the provider",
			filter:    db.ProviderConnectionsPageFilter{Provider: "mixprov", Status: "inactive", Limit: 50},
			want:      []string{"mix-inactive-a", "mix-inactive-b"},
			wantTotal: 2,
		},
		{
			name:      "no status filter keeps the whole provider",
			filter:    db.ProviderConnectionsPageFilter{Provider: "mixprov", Status: "all", Limit: 50},
			want:      []string{"mix-active-a", "mix-active-b", "mix-inactive-a", "mix-inactive-b"},
			wantTotal: 4,
		},
		{
			name:      "unknown status is ignored rather than emptying the page",
			filter:    db.ProviderConnectionsPageFilter{Provider: "mixprov", Status: "bogus", Limit: 50},
			want:      []string{"mix-active-a", "mix-active-b", "mix-inactive-a", "mix-inactive-b"},
			wantTotal: 4,
		},
		{
			name:      "status and identity search combine",
			filter:    db.ProviderConnectionsPageFilter{Provider: "mixprov", Status: "inactive", Search: "gamma", Limit: 50},
			want:      []string{"mix-inactive-a"},
			wantTotal: 1,
		},
		{
			name:      "a search that only matches the other bucket reports nothing",
			filter:    db.ProviderConnectionsPageFilter{Provider: "mixprov", Status: "active", Search: "gamma", Limit: 50},
			want:      nil,
			wantTotal: 0,
		},
		{
			name:      "search alone still crosses providers",
			filter:    db.ProviderConnectionsPageFilter{Search: "alpha@example.com", Limit: 50},
			want:      []string{"mix-active-a", "other-active"},
			wantTotal: 2,
		},
		{
			name:      "the total counts the filtered set, not the page",
			filter:    db.ProviderConnectionsPageFilter{Provider: "mixprov", Status: "active", Limit: 1, Offset: 1},
			want:      []string{"mix-active-b"},
			wantTotal: 2,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rows, total, err := repo.GetProviderConnectionsPage(tt.filter)
			if err != nil {
				t.Fatalf("GetProviderConnectionsPage: %v", err)
			}
			got := make([]string, 0, len(rows))
			for _, row := range rows {
				got = append(got, row.ID)
			}
			sort.Strings(got)
			want := append([]string(nil), tt.want...)
			sort.Strings(want)
			if strings.Join(got, ",") != strings.Join(want, ",") {
				t.Fatalf("ids = %v, want %v", got, want)
			}
			if total != tt.wantTotal {
				t.Fatalf("total = %d, want %d", total, tt.wantTotal)
			}
		})
	}
}
