package dashboard

import (
	"context"
	"errors"
	"testing"

	"axonrouter/proxy/internal/db"
	"axonrouter/proxy/internal/db/dbtest"
	"axonrouter/proxy/internal/models"
)

// Every provider's quota read is stored, so the quota page can order
// accounts by how much quota they have left — a ranking that was possible
// for MiniMax only, because only MiniMax's balance was persisted.
//
// These tests run against a real PostgreSQL (internal/db/dbtest provisions a
// throwaway schema inside the database INTEGRATION_DATABASE_URL names). When
// no database is configured the suite skips.
func pgSnapshotRepo(t *testing.T) *db.Repo {
	t.Helper()
	conn, _, cleanupDB, err := dbtest.NewSchemaHandle("quotasnapshot")
	if err != nil {
		if errors.Is(err, dbtest.ErrNoDatabase) {
			t.Skipf("skipping database-backed test: %v", err)
		}
		t.Fatalf("provision test database: %v", err)
	}
	t.Cleanup(cleanupDB)
	if err := db.EnsureCoreSchema(conn); err != nil {
		t.Fatalf("EnsureCoreSchema: %v", err)
	}
	if err := db.EnsureQuotaSnapshotStateTable(conn); err != nil {
		t.Fatalf("EnsureQuotaSnapshotStateTable: %v", err)
	}
	return db.NewRepo(conn)
}

// A Codex-shaped read — a window with a used amount, a total and a
// remaining percentage — is stored for a provider that is not MiniMax.
func TestPersistQuotaSnapshotsStoresNonMiniMaxProvider(t *testing.T) {
	repo := pgSnapshotRepo(t)
	conn := &models.ProviderConnection{ID: "codex-1", Provider: "codex"}

	persistQuotaSnapshots(context.Background(), repo, conn, usageResult{
		plan: "plus",
		quotas: map[string]any{
			"weekly": map[string]any{
				"used":                30.0,
				"total":               100.0,
				"remainingPercentage": 70.0,
				"resetAt":             "2026-12-21T00:00:00Z",
			},
		},
	})

	stored, err := repo.QuotaSnapshots(context.Background(), "codex-1")
	if err != nil {
		t.Fatalf("QuotaSnapshots: %v", err)
	}
	if len(stored) != 1 {
		t.Fatalf("stored %d rows, want 1", len(stored))
	}
	row := stored[0]
	if row.QuotaName != "weekly" {
		t.Errorf("quotaName = %q, want weekly", row.QuotaName)
	}
	if row.Provider != "codex" {
		t.Errorf("provider = %q, want codex", row.Provider)
	}
	if row.Plan != "plus" {
		t.Errorf("plan = %q, want plus", row.Plan)
	}
	if row.Used != 30 || row.Total != 100 {
		t.Errorf("used/total = %v/%v, want 30/100", row.Used, row.Total)
	}
	if !row.RemainingPct.Valid || row.RemainingPct.Float64 != 70 {
		t.Errorf("remainingPct = %+v, want 70", row.RemainingPct)
	}
	if row.ResetAt != "2026-12-21T00:00:00Z" {
		t.Errorf("resetAt = %q, want the provider's reset time", row.ResetAt)
	}
}

// A row whose total is zero has no window percentage to compute. A zero
// percentage would read as "nothing left", which is a different statement
// from "not known".
func TestPersistQuotaSnapshotsLeavesPctNullWhenTotalIsZero(t *testing.T) {
	repo := pgSnapshotRepo(t)
	conn := &models.ProviderConnection{ID: "glm-1", Provider: "glm"}

	persistQuotaSnapshots(context.Background(), repo, conn, usageResult{
		plan: "free",
		quotas: map[string]any{
			"Credits": map[string]any{
				"used":                0.0,
				"total":               0.0,
				"remainingPercentage": 0.0,
				"isCreditBalance":     true,
			},
		},
	})

	stored, err := repo.QuotaSnapshots(context.Background(), "glm-1")
	if err != nil {
		t.Fatalf("QuotaSnapshots: %v", err)
	}
	if len(stored) != 1 {
		t.Fatalf("stored %d rows, want 1", len(stored))
	}
	if stored[0].RemainingPct.Valid {
		t.Errorf("remainingPct = %+v, want NULL for a zero total", stored[0].RemainingPct)
	}
}

// The "Plan" row is a plan label, not a quota window: storing it would add
// an unknown window to every account that has one, and an unknown window
// sorts behind every known one.
func TestPersistQuotaSnapshotsSkipsThePlanRow(t *testing.T) {
	repo := pgSnapshotRepo(t)
	conn := &models.ProviderConnection{ID: "plan-1", Provider: "minimax-code"}

	persistQuotaSnapshots(context.Background(), repo, conn, usageResult{
		plan: "M2",
		quotas: map[string]any{
			"Plan": map[string]any{"name": "Plan", "used": 0.0, "total": 0.0},
		},
	})

	stored, err := repo.QuotaSnapshots(context.Background(), "plan-1")
	if err != nil {
		t.Fatalf("QuotaSnapshots: %v", err)
	}
	if len(stored) != 0 {
		t.Fatalf("stored %d rows, want none — the Plan row is not a window", len(stored))
	}
}

// A failed read has no quota state to store, so it stores nothing: an
// empty read must not overwrite what the last good read knew.
func TestPersistQuotaSnapshotsWritesNothingForAnEmptyRead(t *testing.T) {
	repo := pgSnapshotRepo(t)
	conn := &models.ProviderConnection{ID: "empty-1", Provider: "claude"}

	persistQuotaSnapshots(context.Background(), repo, conn, usageResult{
		plan:   "max",
		quotas: map[string]any{},
	})

	stored, err := repo.QuotaSnapshots(context.Background(), "empty-1")
	if err != nil {
		t.Fatalf("QuotaSnapshots: %v", err)
	}
	if len(stored) != 0 {
		t.Fatalf("stored %d rows, want none", len(stored))
	}
}
