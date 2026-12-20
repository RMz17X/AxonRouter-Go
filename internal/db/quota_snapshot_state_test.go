package db_test

import (
	"context"
	"testing"

	"axonrouter/proxy/internal/db"
)

// The quota snapshot table holds one row per quota window of one
// connection, for every provider — not only MiniMax. The rows are what the
// remaining sort reads, so the stored shape is the contract: the amounts
// the provider reported, the percentage of the window that is left, and
// when the row was read.
func TestQuotaSnapshotUpsertStoresCodexShapedRows(t *testing.T) {
	repo := pgBulkRepo(t)
	ctx := context.Background()

	if err := db.EnsureQuotaSnapshotStateTable(repo.RawDB()); err != nil {
		t.Fatalf("EnsureQuotaSnapshotStateTable: %v", err)
	}

	// Codex-shaped rows: a window of 100 with a percentage, and a window
	// whose total is unknown (a plan or an amount rather than a window).
	used := 30.0
	total := 100.0
	remaining := 70.0
	rows := []db.QuotaSnapshotRow{
		{
			QuotaName:    "weekly",
			Used:         used,
			Total:        total,
			Remaining:    &remaining,
			RemainingPct: &remaining,
			ResetAt:      "2026-12-21T00:00:00Z",
		},
		{
			QuotaName: "session",
			Used:      10,
			Total:     100,
		},
	}
	if err := repo.UpsertQuotaSnapshots(ctx, "codex-conn", "codex", "plus", rows); err != nil {
		t.Fatalf("UpsertQuotaSnapshots: %v", err)
	}

	stored, err := repo.QuotaSnapshots(ctx, "codex-conn")
	if err != nil {
		t.Fatalf("QuotaSnapshots: %v", err)
	}
	if len(stored) != 2 {
		t.Fatalf("stored %d rows, want 2", len(stored))
	}

	weekly := stored[0]
	if weekly.QuotaName != "session" && weekly.QuotaName != "weekly" {
		t.Fatalf("unexpected row %q", weekly.QuotaName)
	}
	if weekly.Provider != "codex" {
		t.Errorf("provider = %q, want codex", weekly.Provider)
	}
	if weekly.Plan != "plus" {
		t.Errorf("plan = %q, want plus", weekly.Plan)
	}
	if weekly.UpdatedAt.IsZero() {
		t.Errorf("updatedAt was not stored")
	}

	byName := map[string]db.QuotaSnapshotState{}
	for _, s := range stored {
		byName[s.QuotaName] = s
	}
	w, ok := byName["weekly"]
	if !ok {
		t.Fatalf("the weekly row is missing")
	}
	if w.Used != 30 || w.Total != 100 {
		t.Errorf("used/total = %v/%v, want 30/100", w.Used, w.Total)
	}
	if !w.Remaining.Valid || w.Remaining.Float64 != 70 {
		t.Errorf("remaining = %+v, want 70", w.Remaining)
	}
	if !w.RemainingPct.Valid || w.RemainingPct.Float64 != 70 {
		t.Errorf("remainingPct = %+v, want 70", w.RemainingPct)
	}
	if w.ResetAt != "2026-12-21T00:00:00Z" {
		t.Errorf("resetAt = %q, want the provider's reset time", w.ResetAt)
	}
}

// A row whose total is zero has no percentage of a window to compute: the
// percentage would be a division by zero, and a zero percentage would be
// read as "nothing left" rather than "not known".
func TestQuotaSnapshotPctIsNullWhenTotalIsZero(t *testing.T) {
	repo := pgBulkRepo(t)
	ctx := context.Background()

	if err := db.EnsureQuotaSnapshotStateTable(repo.RawDB()); err != nil {
		t.Fatalf("EnsureQuotaSnapshotStateTable: %v", err)
	}

	if err := repo.UpsertQuotaSnapshots(ctx, "zero-total", "glm", "free", []db.QuotaSnapshotRow{
		{QuotaName: "Plan", Used: 0, Total: 0},
	}); err != nil {
		t.Fatalf("UpsertQuotaSnapshots: %v", err)
	}

	stored, err := repo.QuotaSnapshots(ctx, "zero-total")
	if err != nil {
		t.Fatalf("QuotaSnapshots: %v", err)
	}
	if len(stored) != 1 {
		t.Fatalf("stored %d rows, want 1", len(stored))
	}
	if stored[0].RemainingPct.Valid {
		t.Errorf("remainingPct = %+v, want NULL for a zero total", stored[0].RemainingPct)
	}
	if stored[0].Remaining.Valid {
		t.Errorf("remaining = %+v, want NULL for a zero total", stored[0].Remaining)
	}
}

// A re-read replaces the row it read again: the table is keyed by
// (connectionId, quotaName), so the same window is updated rather than
// duplicated.
func TestQuotaSnapshotUpsertReplacesTheSameWindow(t *testing.T) {
	repo := pgBulkRepo(t)
	ctx := context.Background()

	if err := db.EnsureQuotaSnapshotStateTable(repo.RawDB()); err != nil {
		t.Fatalf("EnsureQuotaSnapshotStateTable: %v", err)
	}

	first := 40.0
	if err := repo.UpsertQuotaSnapshots(ctx, "re-read", "codex", "plus", []db.QuotaSnapshotRow{
		{QuotaName: "weekly", Used: 60, Total: 100, Remaining: &first, RemainingPct: &first},
	}); err != nil {
		t.Fatalf("UpsertQuotaSnapshots (first): %v", err)
	}
	second := 90.0
	if err := repo.UpsertQuotaSnapshots(ctx, "re-read", "codex", "plus", []db.QuotaSnapshotRow{
		{QuotaName: "weekly", Used: 10, Total: 100, Remaining: &second, RemainingPct: &second},
	}); err != nil {
		t.Fatalf("UpsertQuotaSnapshots (second): %v", err)
	}

	stored, err := repo.QuotaSnapshots(ctx, "re-read")
	if err != nil {
		t.Fatalf("QuotaSnapshots: %v", err)
	}
	if len(stored) != 1 {
		t.Fatalf("stored %d rows, want 1 — the same window must be replaced", len(stored))
	}
	if !stored[0].RemainingPct.Valid || stored[0].RemainingPct.Float64 != 90 {
		t.Errorf("remainingPct = %+v, want the re-read value 90", stored[0].RemainingPct)
	}
}
