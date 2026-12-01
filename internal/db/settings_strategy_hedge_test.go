package db_test

import (
	"errors"
	"testing"

	"axonrouter/proxy/internal/db"
	"axonrouter/proxy/internal/db/dbtest"
)

// SetProviderStrategy must persist the hedge knobs it accepts: the parser
// carries them (TestParseSettingsCarriesHedgeStrategyKnobs), so a write that
// drops them would silently undo a save that went through this helper instead
// of the raw map merge. When no database is configured the test skips, like
// the other database-backed tests in this package.
func TestSetProviderStrategy_PersistsHedgeKnobs(t *testing.T) {
	conn, _, cleanupDB, err := dbtest.NewSchemaHandle("strategyhedge")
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
	repo := db.NewRepo(conn)

	hedgeOff := false
	admissionMs := -1
	if err := repo.SetProviderStrategy("dahl", db.ProviderStrategy{
		HedgeEnabled:     &hedgeOff,
		HedgeDelayMs:     120,
		HedgeMaxAttempts: 4,
		HedgeAdmissionMs: &admissionMs,
	}); err != nil {
		t.Fatalf("SetProviderStrategy failed: %v", err)
	}

	s, err := repo.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings failed: %v", err)
	}
	strat, ok := s.ProviderStrategies["dahl"]
	if !ok {
		t.Fatal("dahl strategy missing after write")
	}
	if strat.HedgeEnabled == nil || *strat.HedgeEnabled {
		t.Error("hedgeEnabled=false must survive the write as an explicit false")
	}
	if strat.HedgeDelayMs != 120 {
		t.Errorf("hedgeDelayMs = %d, want 120", strat.HedgeDelayMs)
	}
	if strat.HedgeMaxAttempts != 4 {
		t.Errorf("hedgeMaxAttempts = %d, want 4", strat.HedgeMaxAttempts)
	}
	if strat.HedgeAdmissionMs == nil || *strat.HedgeAdmissionMs != -1 {
		t.Error("hedgeAdmissionMs=-1 must survive the write as an explicit -1")
	}
}
