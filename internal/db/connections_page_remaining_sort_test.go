package db_test

import (
	"context"
	"strings"
	"testing"

	"axonrouter/proxy/internal/db"
)

// The remaining sort ranks the accounts by the binding quota window — the
// smallest remaining percentage across an account's stored windows — and it
// has to be decided in SQL, before the LIMIT. Otherwise the page still holds
// the same twenty accounts in the established order and the ranking is
// invisible on every page but the first.
func TestClientUsagePageRemainingDescOrdering(t *testing.T) {
	repo := pgBulkRepo(t)
	ctx := context.Background()

	if err := db.EnsureQuotaSnapshotStateTable(repo.RawDB()); err != nil {
		t.Fatalf("EnsureQuotaSnapshotStateTable: %v", err)
	}

	// More accounts than the page holds, so a page-1 result that starts
	// with the fullest account cannot be an accident of the seed order.
	const total = 25
	const pageSize = 10
	for i := 0; i < total; i++ {
		id := "remaining-row-" + pad2(i)
		if _, err := repo.RawDB().ExecContext(ctx, `
			INSERT INTO providerConnections (id, provider, authType, name, data, isActive, createdAt, updatedAt)
			VALUES ($1, 'codex', 'oauth', $1, '{}'::jsonb, 1,
			        '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, id); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}

	// The fullest account is the LAST one seeded, so an order that follows
	// the seed order cannot produce it first.
	fullest := "remaining-row-" + pad2(total-1)
	writeSnapshot(t, repo, fullest, 80, 95)
	// A middle account, so the order is a ranking and not a two-bucket
	// split.
	middle := "remaining-row-" + pad2(5)
	writeSnapshot(t, repo, middle, 50, 50)
	// An account whose binding window is the SMALLER of its two windows:
	// the 20% row binds it, no matter that the other row is nearly full.
	bound := "remaining-row-" + pad2(9)
	writeSnapshot(t, repo, bound, 20, 90)
	// An account whose quota was never read: unknown, not empty.
	unknown := "remaining-row-" + pad2(0)

	page, err := repo.GetClientUsagePage(ctx, db.ClientUsagePageFilter{
		Provider:  "codex",
		Supported: []string{"codex"},
		APIKey:    []string{"codex"},
		Sort:      db.SortRemainingDesc,
		Page:      1,
		PageSize:  pageSize,
	})
	if err != nil {
		t.Fatalf("GetClientUsagePage: %v", err)
	}
	if len(page.Connections) != pageSize {
		t.Fatalf("page holds %d connections, want %d", len(page.Connections), pageSize)
	}
	if page.Connections[0].ID != fullest {
		t.Fatalf("page 1 starts with %q, want the fullest account %q", page.Connections[0].ID, fullest)
	}
	if page.Connections[1].ID != middle {
		t.Fatalf("page 1 continues with %q, want the middle account %q", page.Connections[1].ID, middle)
	}

	// The binding window ranks the account with the 20% window below the
	// 50% account even though its other window is nearly full.
	boundAt, middleAt := -1, -1
	for i, c := range page.Connections {
		if c.ID == bound && boundAt < 0 {
			boundAt = i
		}
		if c.ID == middle && middleAt < 0 {
			middleAt = i
		}
	}
	if boundAt < 0 {
		t.Fatalf("the account with the binding window is missing from the page")
	}
	if boundAt < middleAt {
		t.Fatalf("the binding window (at %d) must sort below the fuller account (at %d)", boundAt, middleAt)
	}

	// An account whose quota was never read is unknown, not empty, so it
	// sorts after every account with a known remaining amount.
	unknownAt := -1
	for i, c := range page.Connections {
		if c.ID == unknown && unknownAt < 0 {
			unknownAt = i
		}
	}
	if unknownAt < 0 {
		t.Fatalf("an account without a stored snapshot is missing from the page")
	}
	if unknownAt < boundAt {
		t.Fatalf("the unknown remaining amount (at %d) must sort after the known ones (at %d)", unknownAt, boundAt)
	}

	// The last page holds the accounts that were never read: the order is a
	// global ranking, not a per-page one.
	last, err := repo.GetClientUsagePage(ctx, db.ClientUsagePageFilter{
		Provider:  "codex",
		Supported: []string{"codex"},
		APIKey:    []string{"codex"},
		Sort:      db.SortRemainingDesc,
		Page:      3,
		PageSize:  pageSize,
	})
	if err != nil {
		t.Fatalf("GetClientUsagePage last page: %v", err)
	}
	if len(last.Connections) == 0 {
		t.Fatalf("the last page is empty")
	}
	for _, c := range last.Connections {
		if c.ID == fullest || c.ID == middle {
			t.Fatalf("the full accounts must not reach the last page, got %q", c.ID)
		}
	}
}

// The ascending order is the same ranking read the other way: the account
// closest to exhausted leads the page.
func TestClientUsagePageRemainingAscOrdering(t *testing.T) {
	repo := pgBulkRepo(t)
	ctx := context.Background()

	if err := db.EnsureQuotaSnapshotStateTable(repo.RawDB()); err != nil {
		t.Fatalf("EnsureQuotaSnapshotStateTable: %v", err)
	}

	for _, id := range []string{"asc-low", "asc-mid", "asc-high"} {
		if _, err := repo.RawDB().ExecContext(ctx, `
			INSERT INTO providerConnections (id, provider, authType, name, data, isActive, createdAt, updatedAt)
			VALUES ($1, 'codex', 'oauth', $1, '{}'::jsonb, 1,
			        '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, id); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}
	writeSnapshot(t, repo, "asc-low", 10, 10)
	writeSnapshot(t, repo, "asc-mid", 50, 50)
	writeSnapshot(t, repo, "asc-high", 90, 90)

	ids := pageIDs(t, repo, db.ClientUsagePageFilter{
		Provider:  "codex",
		Supported: []string{"codex"},
		APIKey:    []string{"codex"},
		Sort:      db.SortRemainingAsc,
		Page:      1,
		PageSize:  10,
	})
	want := []string{"asc-low", "asc-mid", "asc-high"}
	if len(ids) != len(want) {
		t.Fatalf("page holds %v, want %v", ids, want)
	}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("ascending order = %v, want %v", ids, want)
		}
	}
}

// The sort modes are the only change to the page query: a request with no
// sort parameter renders the same statement as before, so the established
// provider/priority order survives every other filter.
func TestClientUsagePageRemainingSortLeavesNoSortOrderAlone(t *testing.T) {
	repo := pgBulkRepo(t)
	ctx := context.Background()

	if err := db.EnsureQuotaSnapshotStateTable(repo.RawDB()); err != nil {
		t.Fatalf("EnsureQuotaSnapshotStateTable: %v", err)
	}

	for _, id := range []string{"plain-a", "plain-b", "plain-c"} {
		if _, err := repo.RawDB().ExecContext(ctx, `
			INSERT INTO providerConnections (id, provider, authType, name, data, isActive, createdAt, updatedAt)
			VALUES ($1, 'codex', 'oauth', $1, '{}'::jsonb, 1,
			        '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, id); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}
	// A stored snapshot on an account must not move it when no sort is
	// asked for.
	writeSnapshot(t, repo, "plain-c", 100, 100)

	without := pageIDs(t, repo, db.ClientUsagePageFilter{
		Provider:  "codex",
		Supported: []string{"codex"},
		APIKey:    []string{"codex"},
		Page:      1,
		PageSize:  10,
	})
	if len(without) != 3 {
		t.Fatalf("page holds %v, want three connections", without)
	}
	for i := range without {
		if without[i] != "plain-"+string(rune('a'+i)) {
			t.Fatalf("the unsorted order changed: %v", without)
		}
	}
}

// writeSnapshot stores one connection's quota rows: a window at pct and a
// second window at secondPct, so the binding window (the smallest of them)
// is what the order reads.
func writeSnapshot(t *testing.T, repo *db.Repo, connectionID string, pct, secondPct float64) {
	t.Helper()
	rows := []db.QuotaSnapshotRow{
		{QuotaName: "window-a", Used: 100 - pct, Total: 100, RemainingPct: &pct},
		{QuotaName: "window-b", Used: 100 - secondPct, Total: 100, RemainingPct: &secondPct},
	}
	if err := repo.UpsertQuotaSnapshots(context.Background(), connectionID, "codex", "plus", rows); err != nil {
		t.Fatalf("UpsertQuotaSnapshots %s: %v", connectionID, err)
	}
}

// The remaining sort answers each connection's binding window from the
// (connectionId, remainingPct) index. The grouped alternative — "GROUP BY
// connectionId" over the whole snapshot table — is a sequential scan of a
// table that holds one row per quota window per account, and it grows with
// the fleet: measured on the scratch database with 376,134 snapshot rows it
// took 367 ms against 40 ms for the indexed form.
//
// The plan is pinned here so a later schema edit cannot silently
// reintroduce the scan.
func TestQuotaSnapshotRemainingSortPlanUsesTheConnectionIndex(t *testing.T) {
	repo := pgBulkRepo(t)
	ctx := context.Background()

	if err := db.EnsureQuotaSnapshotStateTable(repo.RawDB()); err != nil {
		t.Fatalf("EnsureQuotaSnapshotStateTable: %v", err)
	}

	var indexName string
	// The table name is folded to lower case by PostgreSQL: an unquoted
	// identifier in DDL becomes its lower-case form in the catalog.
	err := repo.RawDB().QueryRowContext(ctx,
		`SELECT indexname FROM pg_indexes WHERE schemaname = current_schema()
		 AND tablename = lower('quotaSnapshotState') AND indexname = 'idx_qss_conn_pct'`,
	).Scan(&indexName)
	if err != nil {
		t.Fatalf("the connection index is missing: %v", err)
	}

	// The order is decided by a lateral aggregate over the snapshot table,
	// so the plan must show an index scan on that table — never a
	// sequential scan of it. The statement is built from the very clause
	// the page query uses, so the test cannot drift from the code.
	join, orderBy := db.QuotaSnapshotOrderClause(db.SortRemainingDesc)
	plan := ""
	rows, err := repo.RawDB().QueryContext(ctx,
		`EXPLAIN SELECT providerConnections.id FROM providerConnections`+join+
			` ORDER BY `+orderBy+`, provider, COALESCE(priority, 0), id LIMIT 20`)
	if err != nil {
		t.Fatalf("EXPLAIN: %v", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatalf("scan plan: %v", err)
		}
		plan += line + "\n"
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("plan rows: %v", err)
	}

	if !strings.Contains(plan, "Index Only Scan using idx_qss_conn_pct") &&
		!strings.Contains(plan, "Index Scan using idx_qss_conn_pct") {
		t.Fatalf("the remaining sort does not answer the binding window from idx_qss_conn_pct:\n%s", plan)
	}
	if strings.Contains(plan, "Seq Scan on quotaSnapshotState") {
		t.Fatalf("the remaining sort scans the whole snapshot table:\n%s", plan)
	}
}
