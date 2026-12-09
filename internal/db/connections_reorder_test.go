package db

import (
	"testing"

	"axonrouter/proxy/internal/db/dbtest"
)

// Reordering moves an account inside the provider's pool.
//
// The endpoint is what the roster's chevrons call, and it is the only
// correct way to reorder: the previous client-side swap wrote two rows in
// two independent requests, and a partial failure between them left two
// rows sharing a priority. A stable sort over tied priorities then made
// every later click a literal no-op - the pair became permanently
// un-reorderable through the UI.
//
// The endpoint does the swap plus the 1..N renumbering in one transaction
// over the provider's whole pool, so the pool can never end up with two
// rows sharing a priority, and the account moves to the position the
// operator expects rather than swapping with whatever row happened to be
// rendered next to it.
func TestReorderProviderConnectionsMovesTheAccountInThePool(t *testing.T) {
	conn, _, cleanup, err := dbtest.NewSchemaHandle("reorder_pool")
	if err != nil {
		t.Skipf("skipping database test (no test postgres): %v", err)
		return
	}
	defer cleanup()
	if err := EnsureCoreSchema(conn); err != nil {
		t.Fatalf("EnsureCoreSchema failed: %v", err)
	}
	repo := NewRepo(conn)

	for i, id := range []string{"conn-a", "conn-b", "conn-c"} {
		if _, err := conn.Exec(
			`INSERT INTO providerConnections (id, provider, authType, name, isActive, priority, data, createdAt, updatedAt)
			 VALUES ($1, 'prov', 'api-key', $2, 1, $3, '{}', NOW(), NOW())`,
			id, id, i+1,
		); err != nil {
			t.Fatalf("insert %s: %v", id, err)
		}
	}

	// Move the third account up one slot.
	if err := repo.ReorderProviderConnections("prov", "conn-c", -1); err != nil {
		t.Fatalf("ReorderProviderConnections: %v", err)
	}

	rows, err := repo.GetProviderConnections("prov", false)
	if err != nil {
		t.Fatalf("GetProviderConnections: %v", err)
	}
	got := make([]string, 0, len(rows))
	for _, r := range rows {
		got = append(got, r.ID)
	}
	want := []string{"conn-a", "conn-c", "conn-b"}
	if len(got) != len(want) {
		t.Fatalf("pool order = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("pool order = %v, want %v", got, want)
		}
	}
}

// The renumbering is what keeps the pool free of tied priorities: after a
// move, every row carries a distinct rank.
func TestReorderProviderConnectionsLeavesNoTiedPriorities(t *testing.T) {
	conn, _, cleanup, err := dbtest.NewSchemaHandle("reorder_ties")
	if err != nil {
		t.Skipf("skipping database test (no test postgres): %v", err)
		return
	}
	defer cleanup()
	if err := EnsureCoreSchema(conn); err != nil {
		t.Fatalf("EnsureCoreSchema failed: %v", err)
	}
	repo := NewRepo(conn)

	for i, id := range []string{"conn-a", "conn-b", "conn-c", "conn-d"} {
		if _, err := conn.Exec(
			`INSERT INTO providerConnections (id, provider, authType, name, isActive, priority, data, createdAt, updatedAt)
			 VALUES ($1, 'prov', 'api-key', $2, 1, $3, '{}', NOW(), NOW())`,
			id, id, i+1,
		); err != nil {
			t.Fatalf("insert %s: %v", id, err)
		}
	}

	if err := repo.ReorderProviderConnections("prov", "conn-d", -1); err != nil {
		t.Fatalf("ReorderProviderConnections: %v", err)
	}

	rows, err := repo.GetProviderConnections("prov", false)
	if err != nil {
		t.Fatalf("GetProviderConnections: %v", err)
	}
	seen := make(map[int]bool, len(rows))
	for _, r := range rows {
		if r.Priority == nil {
			t.Errorf("row %s carries no priority: the pool has an unranked row", r.ID)
			continue
		}
		p := *r.Priority
		if seen[p] {
			t.Errorf("two rows share priority %d: the pool has a tied pair", p)
		}
		seen[p] = true
	}
}

// The reorder is scoped to one provider: another provider's pool is not
// touched, and its rows keep their priorities.
func TestReorderProviderConnectionsDoesNotCrossProviders(t *testing.T) {
	conn, _, cleanup, err := dbtest.NewSchemaHandle("reorder_scoped")
	if err != nil {
		t.Skipf("skipping database test (no test postgres): %v", err)
		return
	}
	defer cleanup()
	if err := EnsureCoreSchema(conn); err != nil {
		t.Fatalf("EnsureCoreSchema failed: %v", err)
	}
	repo := NewRepo(conn)

	for i, id := range []string{"conn-a", "conn-b"} {
		if _, err := conn.Exec(
			`INSERT INTO providerConnections (id, provider, authType, name, isActive, priority, data, createdAt, updatedAt)
			 VALUES ($1, 'prov', 'api-key', $2, 1, $3, '{}', NOW(), NOW())`,
			id, id, i+1,
		); err != nil {
			t.Fatalf("insert %s: %v", id, err)
		}
	}
	if _, err := conn.Exec(
		`INSERT INTO providerConnections (id, provider, authType, name, isActive, priority, data, createdAt, updatedAt)
		 VALUES ('other-1', 'other', 'api-key', 'other-1', 1, 1, '{}', NOW(), NOW())`,
	); err != nil {
		t.Fatalf("insert other provider: %v", err)
	}

	if err := repo.ReorderProviderConnections("prov", "conn-b", -1); err != nil {
		t.Fatalf("ReorderProviderConnections: %v", err)
	}

	other, err := repo.GetProviderConnections("other", false)
	if err != nil {
		t.Fatalf("GetProviderConnections(other): %v", err)
	}
	if len(other) != 1 {
		t.Fatalf("the other provider's pool has %d rows, want 1", len(other))
	}
	if other[0].Priority == nil || *other[0].Priority != 1 {
		t.Errorf("the other provider's row priority = %v, want 1", other[0].Priority)
	}
}
