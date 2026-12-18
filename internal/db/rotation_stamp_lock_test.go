package db_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"axonrouter/proxy/internal/db"
	"axonrouter/proxy/internal/db/dbtest"
)

// The rotation stamp is bookkeeping: the selector already falls back to an
// in-memory stamp when the write is lost. It must therefore never be able to
// stall the request path.
//
// On 2026-12-18 it could: the stamp transaction took an EXCLUSIVE lock on
// providerConnections (which conflicts with the row-exclusive lock of every
// ordinary UPDATE), ran under context.Background() — no deadline — and the
// pooled connections carried statement_timeout=30000. A stamp queued behind a
// locked table therefore blocked its request for up to 30 s, and the requests
// stacking behind it held pool connections and handler goroutines until the
// gateway stopped answering.
//
// These tests run against a real PostgreSQL (internal/db/dbtest provisions a
// throwaway schema inside the database INTEGRATION_DATABASE_URL names): the
// behaviour under test IS the interaction between the stamp transaction and
// another transaction's table lock, and no mock reproduces that.
//
// The suite lives in the external db_test package because the provisioning
// helper (internal/db/dbtest) imports internal/db — an in-package test file
// could not import it without an import cycle.

// pgRotationRepo returns a repo whose tables come from the real schema
// bootstrap, plus the handle it runs on: the tests need a SECOND session on
// the same schema to hold the lock the stamp is about to ask for.
//
// When no database is configured the suite skips (owner rule, 2026-11-06): a
// test that needs a database is not a failure when CI provisions none.
func pgRotationRepo(t *testing.T) (*db.Repo, *sql.DB) {
	t.Helper()
	handle, _, cleanupDB, err := dbtest.NewSchemaHandle("rotation")
	if err != nil {
		if errors.Is(err, dbtest.ErrNoDatabase) {
			t.Skipf("skipping database-backed test: %v", err)
		}
		t.Fatalf("provision test database: %v", err)
	}
	t.Cleanup(cleanupDB)
	if err := db.EnsureCoreSchema(handle); err != nil {
		t.Fatalf("EnsureCoreSchema: %v", err)
	}
	repo := db.NewRepo(handle)
	if err := repo.CreateProviderConnection("conn-stamp-1", "stamp-provider", "apikey", "stamp-1", `{"apiKey":"sk-x"}`); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	return repo, handle
}

// pgLockHolder opens a SECOND session on the schema and takes the given table
// lock in it, holding it until the test ends. The lock is what the stamp
// transaction has to wait for.
func pgLockHolder(t *testing.T, handle *sql.DB, mode string) *sql.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	holder, err := handle.Conn(ctx)
	if err != nil {
		t.Fatalf("open lock holder session: %v", err)
	}
	t.Cleanup(func() { _ = holder.Close() })
	if _, err := holder.ExecContext(ctx, "BEGIN"); err != nil {
		t.Fatalf("begin lock holder transaction: %v", err)
	}
	if _, err := holder.ExecContext(ctx, "LOCK TABLE providerConnections IN "+mode+" MODE"); err != nil {
		t.Fatalf("take %s lock on providerConnections: %v", mode, err)
	}
	return holder
}

// TestTouchConnectionRotation_BoundedWhenTableLocked is the acceptance test of
// the 2026-12-18 brief: with providerConnections locked by another
// transaction, the stamp write must return an error quickly instead of
// blocking until the pool's 30 s statement timeout.
func TestTouchConnectionRotation_BoundedWhenTableLocked(t *testing.T) {
	repo, handle := pgRotationRepo(t)
	pgLockHolder(t, handle, "EXCLUSIVE")

	start := time.Now()
	_, err := repo.TouchConnectionRotation("conn-stamp-1", 1)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("TouchConnectionRotation succeeded while providerConnections was locked; want an error")
	}
	// The brief's bound: an error, and well under two seconds.
	if elapsed >= 2*time.Second {
		t.Fatalf("TouchConnectionRotation took %s while the table was locked; want < 2s", elapsed)
	}
	t.Logf("stamp refused in %s with: %v", elapsed, err)
}

// TestTouchConnectionRotation_BoundedWhenStampLockHeld pins the same bound for
// the case the lock mode change has to preserve: another STAMP writer holding
// the table. The stamp writers must still exclude each other — that exclusion
// is what keeps the MAX read and the UPDATE atomic, and therefore what keeps
// two processes from minting the same stamp — but the loser must now fail in
// milliseconds rather than queue for 30 s.
func TestTouchConnectionRotation_BoundedWhenStampLockHeld(t *testing.T) {
	repo, handle := pgRotationRepo(t)
	pgLockHolder(t, handle, "SHARE UPDATE EXCLUSIVE")

	start := time.Now()
	_, err := repo.TouchConnectionRotation("conn-stamp-1", 1)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("TouchConnectionRotation succeeded while another stamp writer held the lock; want an error")
	}
	if elapsed >= 2*time.Second {
		t.Fatalf("TouchConnectionRotation took %s while the stamp lock was held; want < 2s", elapsed)
	}
	t.Logf("stamp refused in %s with: %v", elapsed, err)
}

// TestTouchConnectionRotation_StampLockDoesNotBlockRowWriters pins the other
// half of the lock-mode change: the stamp writer must no longer block the
// ordinary writers of the table. The holder below takes exactly the lock mode
// the stamp takes, and while the stamp waits on it an ordinary UPDATE of the
// same table must still land.
func TestTouchConnectionRotation_StampLockDoesNotBlockRowWriters(t *testing.T) {
	repo, handle := pgRotationRepo(t)
	pgLockHolder(t, handle, "SHARE UPDATE EXCLUSIVE")

	stampDone := make(chan error, 1)
	go func() {
		_, err := repo.TouchConnectionRotation("conn-stamp-1", 1)
		stampDone <- err
	}()

	// Give the stamp time to reach its lock statement and start waiting.
	time.Sleep(50 * time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	writer, err := handle.Conn(ctx)
	if err != nil {
		t.Fatalf("open row writer session: %v", err)
	}
	defer func() { _ = writer.Close() }()

	start := time.Now()
	if _, err := writer.ExecContext(ctx, "UPDATE providerConnections SET name = 'renamed' WHERE id = 'conn-stamp-1'"); err != nil {
		t.Fatalf("ordinary row writer blocked by the stamp lock: %v", err)
	}
	elapsed := time.Since(start)
	if elapsed >= time.Second {
		t.Fatalf("ordinary row writer took %s; the stamp lock must not block it", elapsed)
	}

	if err := <-stampDone; err == nil {
		t.Fatal("TouchConnectionRotation succeeded while the stamp lock was held; want an error")
	}
}

// TestTouchConnectionRotation_RecoversAfterRefusedStamp pins that a refused
// stamp leaves nothing behind: the transaction is rolled back and the pooled
// connection comes back healthy, so the NEXT stamp lands normally. A stamp
// that timed out without a rollback would leave the connection stuck inside an
// open transaction and take the pool down with it.
func TestTouchConnectionRotation_RecoversAfterRefusedStamp(t *testing.T) {
	repo, handle := pgRotationRepo(t)
	holder := pgLockHolder(t, handle, "EXCLUSIVE")

	if _, err := repo.TouchConnectionRotation("conn-stamp-1", 1); err == nil {
		t.Fatal("TouchConnectionRotation succeeded while the table was locked; want an error")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := holder.ExecContext(ctx, "ROLLBACK"); err != nil {
		t.Fatalf("release lock holder: %v", err)
	}

	stamp, err := repo.TouchConnectionRotation("conn-stamp-1", 1)
	if err != nil {
		t.Fatalf("TouchConnectionRotation after a refused stamp failed: %v", err)
	}
	if stamp == "" {
		t.Fatal("TouchConnectionRotation returned an empty stamp")
	}
	t.Logf("stamp landed after recovery: %s", stamp)
}

// TestTouchConnectionRotation_StampOrderingPreserved pins the guarantee the
// lock exists for: every stamp that lands sorts strictly after every stamp
// already stored, so the selector can always tell which row was used last.
// Two stamps of two rows must not collide.
func TestTouchConnectionRotation_StampOrderingPreserved(t *testing.T) {
	repo, _ := pgRotationRepo(t)
	if err := repo.CreateProviderConnection("conn-stamp-2", "stamp-provider", "apikey", "stamp-2", `{"apiKey":"sk-x"}`); err != nil {
		t.Fatalf("seed second connection: %v", err)
	}

	first, err := repo.TouchConnectionRotation("conn-stamp-1", 1)
	if err != nil {
		t.Fatalf("first stamp: %v", err)
	}
	second, err := repo.TouchConnectionRotation("conn-stamp-2", 1)
	if err != nil {
		t.Fatalf("second stamp: %v", err)
	}
	if first == second {
		t.Fatalf("two stamps minted the same value %q; the ordering guarantee is broken", first)
	}
	if !(first < second) {
		t.Fatalf("stamp %q does not sort before stamp %q; the ordering guarantee is broken", first, second)
	}
}
