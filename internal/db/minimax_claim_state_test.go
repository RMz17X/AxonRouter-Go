package db

import (
	"testing"
	"time"

	"axonrouter/proxy/internal/db/dbtest"
)

func TestMiniMaxClaimState_Lifecycle(t *testing.T) {
	conn, _, cleanup, err := dbtest.NewSchemaHandle("minimax_claim")
	if err != nil {
		t.Skipf("skipping database test (no test postgres): %v", err)
		return
	}
	defer cleanup()

	if err := EnsureCoreSchema(conn); err != nil {
		t.Fatalf("EnsureCoreSchema failed: %v", err)
	}
	if err := EnsureMinimaxClaimStateTable(conn); err != nil {
		t.Fatalf("EnsureMinimaxClaimStateTable failed: %v", err)
	}

	repo := NewRepo(conn)

	// Initially not claimed
	claimed, dayNo := repo.MinimaxClaimedToday("conn-test-1")
	if claimed || dayNo != 0 {
		t.Fatalf("expected not claimed initially, got claimed=%v, dayNo=%d", claimed, dayNo)
	}

	// Record a claim
	if err := repo.RecordMiniMaxClaimed("conn-test-1", 5, 800); err != nil {
		t.Fatalf("RecordMiniMaxClaimed failed: %v", err)
	}

	// Verify it reports claimed today with correct dayNo and points
	claimed, dayNo = repo.MinimaxClaimedToday("conn-test-1")
	if !claimed || dayNo != 5 {
		t.Fatalf("expected claimed=true dayNo=5, got claimed=%v, dayNo=%d", claimed, dayNo)
	}

	claimedWithPts, dayNoWithPts, pts := repo.MinimaxClaimedTodayWithPoints("conn-test-1")
	if !claimedWithPts || dayNoWithPts != 5 || pts != 800 {
		t.Fatalf("expected claimed=true dayNo=5 pts=800, got claimed=%v dayNo=%d pts=%d", claimedWithPts, dayNoWithPts, pts)
	}
	if gotPts := repo.GetMinimaxClaimPoints("conn-test-1"); gotPts != 800 {
		t.Fatalf("expected GetMinimaxClaimPoints=800, got %d", gotPts)
	}

	// Another connection is unaffected
	claimed2, _ := repo.MinimaxClaimedToday("conn-test-2")
	if claimed2 {
		t.Fatalf("expected conn-test-2 to be unclaimed")
	}

	// Verify idempotency / upsert update
	if err := repo.RecordMiniMaxClaimed("conn-test-1", 6, 1000); err != nil {
		t.Fatalf("RecordMiniMaxClaimed update failed: %v", err)
	}
	claimed, dayNo = repo.MinimaxClaimedToday("conn-test-1")
	if !claimed || dayNo != 6 {
		t.Fatalf("expected updated dayNo=6, got %d", dayNo)
	}

	// Verify MinimaxClaimedTodayMap batch read
	m := repo.MinimaxClaimedTodayMap()
	if m["conn-test-1"] != 6 {
		t.Fatalf("expected conn-test-1 in claimed map with dayNo 6, got %v", m)
	}
	if _, ok := m["conn-test-2"]; ok {
		t.Fatalf("conn-test-2 should not be in claimed map")
	}
}

func TestMiniMaxClaimState_StaleDateNotClaimedToday(t *testing.T) {
	conn, _, cleanup, err := dbtest.NewSchemaHandle("minimax_stale")
	if err != nil {
		t.Skipf("skipping database test (no test postgres): %v", err)
		return
	}
	defer cleanup()

	if err := EnsureCoreSchema(conn); err != nil {
		t.Fatalf("EnsureCoreSchema failed: %v", err)
	}
	if err := EnsureMinimaxClaimStateTable(conn); err != nil {
		t.Fatalf("EnsureMinimaxClaimStateTable failed: %v", err)
	}

	repo := NewRepo(conn)

	// Insert an old date record directly
	_, err = repo.Exec(`INSERT INTO minimaxClaimState (connectionId, claimDate, dayNo, points, updatedAt)
		VALUES (?, ?, ?, ?, ?)`,
		"conn-old", "2020-01-01", 3, 500, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		t.Fatalf("insert old date failed: %v", err)
	}

	claimed, _ := repo.MinimaxClaimedToday("conn-old")
	if claimed {
		t.Fatalf("expected stale date to NOT report claimed today")
	}
}

// The credits balance and the check-in ledger are two different facts
// about one account. Writing the balance must not disturb the claim
// columns — a balance read that claimed the account's daily reward (or
// reset its streak) would make the daily sweep skip it forever.
func TestMiniMaxCreditBalance_PreservesClaimFields(t *testing.T) {
	conn, _, cleanup, err := dbtest.NewSchemaHandle("minimax_credit")
	if err != nil {
		t.Skipf("skipping database test (no test postgres): %v", err)
		return
	}
	defer cleanup()

	if err := EnsureCoreSchema(conn); err != nil {
		t.Fatalf("EnsureCoreSchema failed: %v", err)
	}
	if err := EnsureMinimaxClaimStateTable(conn); err != nil {
		t.Fatalf("EnsureMinimaxClaimStateTable failed: %v", err)
	}

	repo := NewRepo(conn)

	// A claimed account: the ledger row carries today's claim date, the
	// streak day and the points.
	if err := repo.RecordMiniMaxClaimed("conn-claimed", 7, 800); err != nil {
		t.Fatalf("RecordMiniMaxClaimed failed: %v", err)
	}

	// The balance write lands on the same row.
	if err := repo.RecordMiniMaxCreditBalance("conn-claimed", 1234.5); err != nil {
		t.Fatalf("RecordMiniMaxCreditBalance failed: %v", err)
	}

	// The claim fields are untouched.
	claimed, dayNo, points := repo.MinimaxClaimedTodayWithPoints("conn-claimed")
	if !claimed {
		t.Fatalf("the claim record was lost by the balance write")
	}
	if dayNo != 7 || points != 800 {
		t.Fatalf("claim fields changed: dayNo=%d points=%d, want 7 and 800", dayNo, points)
	}

	// The balance is stored.
	var balance float64
	var at string
	err = repo.QueryRow(
		`SELECT creditBalance, creditBalanceAt FROM minimaxClaimState WHERE connectionId = ?`,
		"conn-claimed").Scan(&balance, &at)
	if err != nil {
		t.Fatalf("read back credit balance: %v", err)
	}
	if balance != 1234.5 {
		t.Fatalf("creditBalance = %v, want 1234.5", balance)
	}
	if at == "" {
		t.Fatalf("creditBalanceAt must record when the balance was observed")
	}

	// A second balance write replaces the balance and leaves the claim
	// fields alone again.
	if err := repo.RecordMiniMaxCreditBalance("conn-claimed", 42); err != nil {
		t.Fatalf("second RecordMiniMaxCreditBalance failed: %v", err)
	}
	claimed, dayNo, points = repo.MinimaxClaimedTodayWithPoints("conn-claimed")
	if !claimed || dayNo != 7 || points != 800 {
		t.Fatalf("claim fields changed on the second write: claimed=%v dayNo=%d points=%d", claimed, dayNo, points)
	}
	if err := repo.QueryRow(
		`SELECT creditBalance FROM minimaxClaimState WHERE connectionId = ?`,
		"conn-claimed").Scan(&balance); err != nil {
		t.Fatalf("read back credit balance: %v", err)
	}
	if balance != 42 {
		t.Fatalf("creditBalance = %v, want 42", balance)
	}
}

// A balance read on an account that never claimed anything must not make
// it look like it claimed: the ledger's claim date is NOT NULL, so the
// balance write has to supply a value, and today's date would be a lie
// that the daily sweep would act on.
func TestMiniMaxCreditBalance_DoesNotFakeAClaim(t *testing.T) {
	conn, _, cleanup, err := dbtest.NewSchemaHandle("minimax_credit_claim")
	if err != nil {
		t.Skipf("skipping database test (no test postgres): %v", err)
		return
	}
	defer cleanup()

	if err := EnsureCoreSchema(conn); err != nil {
		t.Fatalf("EnsureCoreSchema failed: %v", err)
	}
	if err := EnsureMinimaxClaimStateTable(conn); err != nil {
		t.Fatalf("EnsureMinimaxClaimStateTable failed: %v", err)
	}

	repo := NewRepo(conn)

	if err := repo.RecordMiniMaxCreditBalance("conn-fresh", 99); err != nil {
		t.Fatalf("RecordMiniMaxCreditBalance failed: %v", err)
	}

	claimed, dayNo := repo.MinimaxClaimedToday("conn-fresh")
	if claimed {
		t.Fatalf("a balance write must not report the account as claimed today")
	}
	if dayNo != 0 {
		t.Fatalf("dayNo = %d, want 0", dayNo)
	}
	if m := repo.MinimaxClaimedTodayMap(); len(m) != 0 {
		t.Fatalf("the claimed map must not list a balance-only row: %v", m)
	}
	if pts := repo.GetMinimaxClaimPoints("conn-fresh"); pts != 0 {
		t.Fatalf("points = %d, want 0", pts)
	}

	// A real claim afterwards still works, and the balance survives it.
	if err := repo.RecordMiniMaxClaimed("conn-fresh", 2, 300); err != nil {
		t.Fatalf("RecordMiniMaxClaimed failed: %v", err)
	}
	claimed, dayNo = repo.MinimaxClaimedToday("conn-fresh")
	if !claimed || dayNo != 2 {
		t.Fatalf("claimed=%v dayNo=%d, want true and 2", claimed, dayNo)
	}
	var balance float64
	if err := repo.QueryRow(
		`SELECT creditBalance FROM minimaxClaimState WHERE connectionId = ?`,
		"conn-fresh").Scan(&balance); err != nil {
		t.Fatalf("read back credit balance: %v", err)
	}
	if balance != 99 {
		t.Fatalf("creditBalance = %v, want 99", balance)
	}
}

// The batch reader answers the balances of one provider's connections in
// a single statement. An account whose balance was never read is absent
// from the map — unknown is not zero.
func TestMiniMaxCreditBalances_BatchRead(t *testing.T) {
	conn, _, cleanup, err := dbtest.NewSchemaHandle("minimax_credit_batch")
	if err != nil {
		t.Skipf("skipping database test (no test postgres): %v", err)
		return
	}
	defer cleanup()

	if err := EnsureCoreSchema(conn); err != nil {
		t.Fatalf("EnsureCoreSchema failed: %v", err)
	}
	if err := EnsureMinimaxClaimStateTable(conn); err != nil {
		t.Fatalf("EnsureMinimaxClaimStateTable failed: %v", err)
	}

	repo := NewRepo(conn)
	for _, seed := range []struct{ id, provider string }{
		{"cc-rich", "minimax-code-global"},
		{"cc-poor", "minimax-code-global"},
		{"cc-other", "codex"},
	} {
		if _, err := repo.Exec(
			`INSERT INTO providerConnections (id, provider, authType, name, data, isActive, createdAt, updatedAt)
			 VALUES (?, ?, 'oauth', ?, '{}'::jsonb, 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
			seed.id, seed.provider, seed.id); err != nil {
			t.Fatalf("seed %s: %v", seed.id, err)
		}
	}
	if err := repo.RecordMiniMaxCreditBalance("cc-rich", 5000); err != nil {
		t.Fatalf("RecordMiniMaxCreditBalance failed: %v", err)
	}
	if err := repo.RecordMiniMaxCreditBalance("cc-poor", 10); err != nil {
		t.Fatalf("RecordMiniMaxCreditBalance failed: %v", err)
	}
	if err := repo.RecordMiniMaxCreditBalance("cc-other", 99999); err != nil {
		t.Fatalf("RecordMiniMaxCreditBalance failed: %v", err)
	}

	balances := repo.MiniMaxCreditBalances("minimax-code-global")
	if len(balances) != 2 {
		t.Fatalf("balances = %v, want the two MiniMax accounts only", balances)
	}
	if balances["cc-rich"] != 5000 || balances["cc-poor"] != 10 {
		t.Fatalf("balances = %v, want cc-rich=5000 and cc-poor=10", balances)
	}
	if _, ok := balances["cc-unknown"]; ok {
		t.Fatalf("an account without a stored balance must be absent from the map")
	}
}
