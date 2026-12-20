package db_test

import (
	"context"
	"testing"

	"axonrouter/proxy/internal/db"
)

// The quota page's richest-first order reads two stores: the ledger
// column the dashboard quota read wrote (minimaxClaimState.creditBalance)
// and the snapshot the auto-claim sweep refreshes for every active
// MiniMax account (minimaxBalanceState.balance).
//
// Before this change the order read the ledger alone, which was NULL for
// every account nobody had opened the quota page for — so the sweep's
// knowledge never reached the page and almost every account sorted last.
//
// The snapshot is read first and the ledger is the fallback: an account
// the sweep has reached is ranked by the amount the sweep last saw, and
// an account only the dashboard knows about keeps its ledger value.
func TestClientUsagePageCreditDescPrefersSnapshotBalance(t *testing.T) {
	repo := pgBulkRepo(t)
	ctx := context.Background()

	// Both tables are AxonRouter-only tables the boot creates separately
	// from the core schema, so the test provisions them here.
	if err := db.EnsureMinimaxClaimStateTable(repo.RawDB()); err != nil {
		t.Fatalf("EnsureMinimaxClaimStateTable: %v", err)
	}
	if err := db.EnsureMiniMaxBalanceStateTable(repo.RawDB()); err != nil {
		t.Fatalf("EnsureMiniMaxBalanceStateTable: %v", err)
	}

	for _, id := range []string{"snap-only", "ledger-only", "both", "neither"} {
		if _, err := repo.RawDB().ExecContext(ctx, `
			INSERT INTO providerConnections (id, provider, authType, name, data, isActive, createdAt, updatedAt)
			VALUES ($1, 'minimax-code-global', 'oauth', $1, '{}'::jsonb, 1,
			        '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, id); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}

	// The snapshot account knows more than the ledger does: it ranks
	// above the ledger-only account even though the ledger value is
	// numerically higher — the snapshot is the fresher store.
	if err := repo.UpdateMiniMaxBalance("snap-only", "minimax-code-global", 5000, "M Plan"); err != nil {
		t.Fatalf("record snapshot balance: %v", err)
	}
	if err := repo.RecordMiniMaxCreditBalance("ledger-only", 900); err != nil {
		t.Fatalf("record ledger balance: %v", err)
	}
	// An account in both stores: the snapshot wins, so the two stores
	// must not be added together and the older ledger value must not
	// decide the rank.
	if err := repo.UpdateMiniMaxBalance("both", "minimax-code-global", 4000, "M Plan"); err != nil {
		t.Fatalf("record snapshot balance: %v", err)
	}
	if err := repo.RecordMiniMaxCreditBalance("both", 100); err != nil {
		t.Fatalf("record ledger balance: %v", err)
	}

	ids := pageIDs(t, repo, db.ClientUsagePageFilter{
		Provider:  "minimax-code-global",
		Supported: []string{"minimax-code-global"},
		APIKey:    []string{"minimax-code-global"},
		Sort:      db.SortCreditDesc,
		Page:      1,
		PageSize:  10,
	})
	if len(ids) != 4 {
		t.Fatalf("page holds %v, want four connections", ids)
	}
	want := []string{"snap-only", "both", "ledger-only", "neither"}
	for i, id := range want {
		if ids[i] != id {
			t.Fatalf("order is %v, want %v", ids, want)
		}
	}
}

// An account with no known balance at all must sort after every account
// with a known one, and after an account whose known balance is zero —
// an unknown balance is not a zero balance.
func TestClientUsagePageCreditDescUnknownLast(t *testing.T) {
	repo := pgBulkRepo(t)
	ctx := context.Background()

	if err := db.EnsureMinimaxClaimStateTable(repo.RawDB()); err != nil {
		t.Fatalf("EnsureMinimaxClaimStateTable: %v", err)
	}
	if err := db.EnsureMiniMaxBalanceStateTable(repo.RawDB()); err != nil {
		t.Fatalf("EnsureMiniMaxBalanceStateTable: %v", err)
	}

	for _, id := range []string{"known-zero", "known-some", "unknown"} {
		if _, err := repo.RawDB().ExecContext(ctx, `
			INSERT INTO providerConnections (id, provider, authType, name, data, isActive, createdAt, updatedAt)
			VALUES ($1, 'minimax-code-global', 'oauth', $1, '{}'::jsonb, 1,
			        '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, id); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}
	// A known zero: the snapshot store records a zero balance for an
	// account that has nothing left.
	if err := repo.UpdateMiniMaxBalance("known-zero", "minimax-code-global", 0, "M Plan"); err != nil {
		t.Fatalf("record snapshot balance: %v", err)
	}
	if err := repo.RecordMiniMaxCreditBalance("known-some", 10); err != nil {
		t.Fatalf("record ledger balance: %v", err)
	}

	ids := pageIDs(t, repo, db.ClientUsagePageFilter{
		Provider:  "minimax-code-global",
		Supported: []string{"minimax-code-global"},
		APIKey:    []string{"minimax-code-global"},
		Sort:      db.SortCreditDesc,
		Page:      1,
		PageSize:  10,
	})
	want := []string{"known-some", "known-zero", "unknown"}
	if len(ids) != 3 {
		t.Fatalf("page holds %v, want three connections", ids)
	}
	for i, id := range want {
		if ids[i] != id {
			t.Fatalf("order is %v, want %v", ids, want)
		}
	}
}

// The snapshot join must not disturb the established order of any other
// provider — the join is a MiniMax Code feature.
func TestClientUsagePageCreditDescSnapshotLeavesOtherProvidersAlone(t *testing.T) {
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
	// A snapshot row on a non-MiniMax account must not move it.
	if err := repo.UpdateMiniMaxBalance("plain-c", "codex", 100000, "M Plan"); err != nil {
		t.Fatalf("record snapshot balance: %v", err)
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
