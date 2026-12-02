//go:build integration

package integration

import (
	"errors"
	"testing"
	"time"

	"axonrouter/proxy/internal/db"
	"axonrouter/proxy/internal/db/dbtest"
)

// The stale-while-revalidate read path behind GET /api/connections: after a
// writer invalidates the snapshot, the listing accessor must keep serving the
// previous generation instead of re-reading tens of thousands of rows
// synchronously, while the background refresh it kicks restores freshness.
// The strict accessor keeps its fresh-or-reload contract throughout.
//
// Lives under the integration tag because dbtest imports db (the cycle rule);
// it uses the dbtest helper directly and does not boot the fx app.
func TestProviderConnectionsStaleWhileRevalidate(t *testing.T) {
	conn, _, cleanupDB, err := dbtest.NewSchemaHandle("swrtest")
	if err != nil {
		if errors.Is(err, dbtest.ErrNoDatabase) {
			t.Skipf("skipping database-backed test: %v", err)
		}
		t.Fatalf("provision scratch schema: %v", err)
	}
	t.Cleanup(cleanupDB)
	if err := db.EnsureCoreSchema(conn); err != nil {
		t.Fatalf("ensure core schema: %v", err)
	}
	r := db.NewRepo(conn)

	if err := r.CreateProviderConnection("swr-one-id", "swrprov", "bearer", "swr-one", "k"); err != nil {
		t.Fatalf("CreateProviderConnection: %v", err)
	}

	// Warm the snapshot, then write: the write invalidates, and the strict
	// accessor must reload synchronously and see both rows.
	if _, err := r.GetProviderConnections("swrprov", false); err != nil {
		t.Fatalf("warm GetProviderConnections: %v", err)
	}
	if err := r.CreateProviderConnection("swr-two-id", "swrprov", "bearer", "swr-two", "k2"); err != nil {
		t.Fatalf("CreateProviderConnection (second): %v", err)
	}
	fresh, err := r.GetProviderConnections("swrprov", false)
	if err != nil {
		t.Fatalf("strict read after invalidate: %v", err)
	}
	if len(fresh) != 2 {
		t.Fatalf("strict read after invalidate returned %d rows, want 2 (fresh-or-reload contract)", len(fresh))
	}

	// Stale generation: warm again, then a third write invalidates. The SWR
	// accessor serves the held two-row generation — the new row is NOT in it
	// — instead of reloading synchronously.
	if _, err := r.GetProviderConnections("swrprov", false); err != nil {
		t.Fatalf("rewarm: %v", err)
	}
	if err := r.CreateProviderConnection("swr-three-id", "swrprov", "bearer", "swr-three", "k3"); err != nil {
		t.Fatalf("CreateProviderConnection (third): %v", err)
	}
	stale, err := r.GetProviderConnectionsStaleWhileRevalidate("swrprov", false)
	if err != nil {
		t.Fatalf("SWR read: %v", err)
	}
	if len(stale) != 2 {
		t.Fatalf("SWR read returned %d rows, want the stale generation's 2", len(stale))
	}

	// Freshness is restored by the kicked background refresh; poll briefly
	// rather than sleeping a fixed budget.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if rows, ok := r.CachedProviderConnections("swrprov", false); ok && len(rows) == 3 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("snapshot did not return to fresh (3 rows) within 5s of the SWR kick")
}
