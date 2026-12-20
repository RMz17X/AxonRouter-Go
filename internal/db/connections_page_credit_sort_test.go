package db_test

import (
	"context"
	"testing"

	"axonrouter/proxy/internal/db"
)

// The quota page ranks the MiniMax Code accounts by their stored credits
// balance, so the solvent accounts lead the first page instead of sitting
// on page 40 of thousands. The order has to be decided in SQL — before
// the LIMIT — otherwise the page still holds the same twenty accounts in
// the old order.
//
// This pins the three rules that make it work:
//   - the richest account is first on page 1, even though more accounts
//     exist than the page holds;
//   - an account whose balance was never read is unknown, not zero, and
//     sorts last;
//   - every other provider keeps the established order, byte for byte.
func TestClientUsagePageCreditDescOrdering(t *testing.T) {
	repo := pgBulkRepo(t)
	ctx := context.Background()

	// The credits ledger is an AxonRouter-only table the boot creates
	// separately from the core schema, so the test provisions it here.
	// The balance snapshot table comes with it: the credit order reads
	// the snapshot first and the ledger as its fallback.
	if err := db.EnsureMinimaxClaimStateTable(repo.RawDB()); err != nil {
		t.Fatalf("EnsureMinimaxClaimStateTable: %v", err)
	}
	if err := db.EnsureMiniMaxBalanceStateTable(repo.RawDB()); err != nil {
		t.Fatalf("EnsureMiniMaxBalanceStateTable: %v", err)
	}

	// More accounts than the page holds, so a page-1 result that starts
	// with the richest account cannot be an accident of the seed order.
	const total = 25
	const pageSize = 10
	for i := 0; i < total; i++ {
		id := "credit-row-" + pad2(i)
		if _, err := repo.RawDB().ExecContext(ctx, `
			INSERT INTO providerConnections (id, provider, authType, name, data, isActive, createdAt, updatedAt)
			VALUES ($1, 'minimax-code-global', 'oauth', $1, '{}'::jsonb, 1,
			        '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, id); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}

	// The richest account is the LAST one seeded, so an order that follows
	// the seed order cannot produce it first.
	richest := "credit-row-" + pad2(total-1)
	if err := repo.RecordMiniMaxCreditBalance(richest, 99999); err != nil {
		t.Fatalf("record richest balance: %v", err)
	}
	// A middle account, so the order is a ranking and not a two-bucket
	// split.
	middle := "credit-row-" + pad2(5)
	if err := repo.RecordMiniMaxCreditBalance(middle, 500); err != nil {
		t.Fatalf("record middle balance: %v", err)
	}
	// A broke account: a known zero balance, which is NOT the same as an
	// unknown one.
	broke := "credit-row-" + pad2(1)
	if err := repo.RecordMiniMaxCreditBalance(broke, 0); err != nil {
		t.Fatalf("record broke balance: %v", err)
	}

	page, err := repo.GetClientUsagePage(ctx, db.ClientUsagePageFilter{
		Provider:  "minimax-code-global",
		Supported: []string{"minimax-code-global"},
		APIKey:    []string{"minimax-code-global"},
		Sort:      db.SortCreditDesc,
		Page:      1,
		PageSize:  pageSize,
	})
	if err != nil {
		t.Fatalf("GetClientUsagePage: %v", err)
	}
	if len(page.Connections) != pageSize {
		t.Fatalf("page holds %d connections, want %d", len(page.Connections), pageSize)
	}
	if page.Connections[0].ID != richest {
		t.Fatalf("page 1 starts with %q, want the richest account %q", page.Connections[0].ID, richest)
	}
	if page.Connections[1].ID != middle {
		t.Fatalf("page 1 continues with %q, want the middle account %q", page.Connections[1].ID, middle)
	}
	// The broke account (a known zero) comes before the accounts whose
	// balance was never read.
	brokeAt, unknownAt := -1, -1
	for i, c := range page.Connections {
		if c.ID == broke && brokeAt < 0 {
			brokeAt = i
		}
		if c.ID == "credit-row-00" && unknownAt < 0 {
			unknownAt = i
		}
	}
	if brokeAt < 0 {
		t.Fatalf("the broke account is missing from the page")
	}
	if unknownAt < 0 {
		t.Fatalf("an account without a stored balance is missing from the page")
	}
	if brokeAt > unknownAt {
		t.Fatalf("the known zero balance (at %d) must sort before the unknown balances (at %d)", brokeAt, unknownAt)
	}

	// The last page holds the accounts that never had a balance read: the
	// order is a global ranking, not a per-page one.
	last, err := repo.GetClientUsagePage(ctx, db.ClientUsagePageFilter{
		Provider:  "minimax-code-global",
		Supported: []string{"minimax-code-global"},
		APIKey:    []string{"minimax-code-global"},
		Sort:      db.SortCreditDesc,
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
		if c.ID == richest || c.ID == middle {
			t.Fatalf("the rich accounts must not reach the last page, got %q", c.ID)
		}
	}
}

// The credit sort is a MiniMax Code feature: every other provider keeps
// the established provider/priority order, whether the caller asks for
// the credit sort or not.
func TestClientUsagePageCreditDescLeavesOtherProvidersAlone(t *testing.T) {
	repo := pgBulkRepo(t)
	ctx := context.Background()

	if err := db.EnsureMinimaxClaimStateTable(repo.RawDB()); err != nil {
		t.Fatalf("EnsureMinimaxClaimStateTable: %v", err)
	}
	if err := db.EnsureMiniMaxBalanceStateTable(repo.RawDB()); err != nil {
		t.Fatalf("EnsureMiniMaxBalanceStateTable: %v", err)
	}

	for _, id := range []string{"plain-a", "plain-b", "plain-c"} {
		if _, err := repo.RawDB().ExecContext(ctx, `
			INSERT INTO providerConnections (id, provider, authType, name, data, isActive, createdAt, updatedAt)
			VALUES ($1, 'codex', 'oauth', $1, '{}'::jsonb, 1,
			        '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, id); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}
	// A stored balance on a non-MiniMax account must not move it.
	if err := repo.RecordMiniMaxCreditBalance("plain-c", 100000); err != nil {
		t.Fatalf("record balance: %v", err)
	}

	without := pageIDs(t, repo, db.ClientUsagePageFilter{
		Provider:  "codex",
		Supported: []string{"codex"},
		APIKey:    []string{"codex"},
		Page:      1,
		PageSize:  10,
	})
	with := pageIDs(t, repo, db.ClientUsagePageFilter{
		Provider:  "codex",
		Supported: []string{"codex"},
		APIKey:    []string{"codex"},
		Sort:      db.SortCreditDesc,
		Page:      1,
		PageSize:  10,
	})
	if len(without) != 3 {
		t.Fatalf("page holds %v, want three connections", without)
	}
	for i := range without {
		if without[i] != with[i] {
			t.Fatalf("the credit sort changed a non-MiniMax provider's order: %v vs %v", without, with)
		}
	}
}

// pageIDs runs one page query and returns the connection ids in the order
// the database returned them.
func pageIDs(t *testing.T, repo *db.Repo, filter db.ClientUsagePageFilter) []string {
	t.Helper()
	page, err := repo.GetClientUsagePage(context.Background(), filter)
	if err != nil {
		t.Fatalf("GetClientUsagePage: %v", err)
	}
	ids := make([]string, 0, len(page.Connections))
	for _, c := range page.Connections {
		ids = append(ids, c.ID)
	}
	return ids
}

// pad2 renders a two-digit number so the seeded ids sort in the order
// they were seeded.
func pad2(i int) string {
	if i < 10 {
		return "0" + string(rune('0'+i))
	}
	return string(rune('0'+i/10)) + string(rune('0'+i%10))
}
