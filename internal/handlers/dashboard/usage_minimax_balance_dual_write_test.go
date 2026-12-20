package dashboard

import (
	"database/sql"
	"testing"

	"axonrouter/proxy/internal/db"
	"axonrouter/proxy/internal/models"
)

// The auto-claim sweep refreshes every active MiniMax account's balance
// and writes it into the snapshot table the video lane ranks by. The
// quota page's richest-first order read the other store — the claim-state
// ledger column the dashboard quota read writes — so the sweep's
// knowledge never reached the page and almost every account ranked as
// unknown.
//
// rememberMiniMaxBalance is the one place both reads pass through, so it
// writes both stores: the snapshot keeps the video lane's ranking fresh,
// and the ledger keeps the quota page's ranking fresh.
func TestRememberMiniMaxBalanceWritesBothStores(t *testing.T) {
	repo := pgConnRepo(t)
	if err := db.EnsureMinimaxClaimStateTable(repo.RawDB()); err != nil {
		t.Fatalf("EnsureMinimaxClaimStateTable: %v", err)
	}
	if err := db.EnsureMiniMaxBalanceStateTable(repo.RawDB()); err != nil {
		t.Fatalf("EnsureMiniMaxBalanceStateTable: %v", err)
	}

	conn := &models.ProviderConnection{
		ID:       "dual-write-conn",
		Provider: "minimax-code-global",
	}
	res := usageResult{
		plan:   "M Plan",
		quotas: map[string]any{"Credits": map[string]any{"total": 4321}},
	}
	rememberMiniMaxBalance(repo, conn, res)

	var snapshot int64
	if err := repo.RawDB().QueryRow(
		`SELECT balance FROM minimaxBalanceState WHERE connectionId = $1`, conn.ID,
	).Scan(&snapshot); err != nil {
		t.Fatalf("read snapshot balance: %v", err)
	}
	if snapshot != 4321 {
		t.Fatalf("snapshot balance is %d, want 4321", snapshot)
	}

	var ledger sql.NullFloat64
	if err := repo.RawDB().QueryRow(
		`SELECT creditBalance FROM minimaxClaimState WHERE connectionId = $1`, conn.ID,
	).Scan(&ledger); err != nil {
		t.Fatalf("read ledger balance: %v", err)
	}
	if !ledger.Valid {
		t.Fatalf("the ledger balance was not written")
	}
	if ledger.Float64 != 4321 {
		t.Fatalf("ledger balance is %v, want 4321", ledger.Float64)
	}
}

// A read that reports no credits row stores nothing in either store: an
// unknown balance must stay unknown rather than become a stored zero,
// which would rank the account as if it were broke.
func TestRememberMiniMaxBalanceWithoutCreditsWritesNothing(t *testing.T) {
	repo := pgConnRepo(t)
	if err := db.EnsureMinimaxClaimStateTable(repo.RawDB()); err != nil {
		t.Fatalf("EnsureMinimaxClaimStateTable: %v", err)
	}
	if err := db.EnsureMiniMaxBalanceStateTable(repo.RawDB()); err != nil {
		t.Fatalf("EnsureMiniMaxBalanceStateTable: %v", err)
	}

	conn := &models.ProviderConnection{
		ID:       "no-credits-conn",
		Provider: "minimax-code-global",
	}
	rememberMiniMaxBalance(repo, conn, usageResult{
		plan:   "M Plan",
		quotas: map[string]any{"Plan": map[string]any{"name": "M Plan"}},
	})

	var count int
	if err := repo.RawDB().QueryRow(
		`SELECT count(*) FROM minimaxClaimState WHERE connectionId = $1`, conn.ID,
	).Scan(&count); err != nil {
		t.Fatalf("count ledger rows: %v", err)
	}
	if count != 0 {
		t.Fatalf("the ledger holds %d rows for a read without credits, want 0", count)
	}
	if err := repo.RawDB().QueryRow(
		`SELECT count(*) FROM minimaxBalanceState WHERE connectionId = $1`, conn.ID,
	).Scan(&count); err != nil {
		t.Fatalf("count snapshot rows: %v", err)
	}
	if count != 0 {
		t.Fatalf("the snapshot holds %d rows for a read without credits, want 0", count)
	}
}

// The ledger holds the amount the quota page displays, not the raw read.
// An account whose live balance reads zero but which earned check-in
// points displays those points, so the ledger must hold the points: a
// stored zero would rank a solvent account as broke.
func TestRememberMiniMaxBalanceLedgerUsesClaimedPointsFallback(t *testing.T) {
	repo := pgConnRepo(t)
	if err := db.EnsureMinimaxClaimStateTable(repo.RawDB()); err != nil {
		t.Fatalf("EnsureMinimaxClaimStateTable: %v", err)
	}
	if err := db.EnsureMiniMaxBalanceStateTable(repo.RawDB()); err != nil {
		t.Fatalf("EnsureMiniMaxBalanceStateTable: %v", err)
	}

	conn := &models.ProviderConnection{
		ID:       "fallback-points-conn",
		Provider: "minimax-code-global",
	}
	// The account claimed its check-in points earlier: the ledger row
	// holds the points and today's claim date.
	if err := repo.RecordMiniMaxClaimed(conn.ID, 3, 750); err != nil {
		t.Fatalf("record claim: %v", err)
	}
	// The live balance now reads zero.
	res := usageResult{
		plan:   "M Plan",
		quotas: map[string]any{"Credits": map[string]any{"total": 0}},
	}
	rememberMiniMaxBalance(repo, conn, res)

	var ledger sql.NullFloat64
	if err := repo.RawDB().QueryRow(
		`SELECT creditBalance FROM minimaxClaimState WHERE connectionId = $1`, conn.ID,
	).Scan(&ledger); err != nil {
		t.Fatalf("read ledger balance: %v", err)
	}
	if !ledger.Valid {
		t.Fatalf("the ledger balance was not written")
	}
	if ledger.Float64 != 750 {
		t.Fatalf("ledger balance is %v, want the claimed points 750", ledger.Float64)
	}
}

// Another provider's balance is not a MiniMax balance: the dual-write
// must not touch the stores for it.
func TestRememberMiniMaxBalanceIgnoresOtherProviders(t *testing.T) {
	repo := pgConnRepo(t)
	if err := db.EnsureMinimaxClaimStateTable(repo.RawDB()); err != nil {
		t.Fatalf("EnsureMinimaxClaimStateTable: %v", err)
	}
	if err := db.EnsureMiniMaxBalanceStateTable(repo.RawDB()); err != nil {
		t.Fatalf("EnsureMiniMaxBalanceStateTable: %v", err)
	}

	conn := &models.ProviderConnection{ID: "other-provider-conn", Provider: "codex"}
	rememberMiniMaxBalance(repo, conn, usageResult{
		quotas: map[string]any{"Credits": map[string]any{"total": 100}},
	})

	var count int
	if err := repo.RawDB().QueryRow(
		`SELECT count(*) FROM minimaxClaimState WHERE connectionId = $1`, conn.ID,
	).Scan(&count); err != nil {
		t.Fatalf("count ledger rows: %v", err)
	}
	if count != 0 {
		t.Fatalf("the ledger holds %d rows for a non-MiniMax account, want 0", count)
	}
}
