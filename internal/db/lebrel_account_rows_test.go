package db

import (
	"database/sql"
	"errors"
	"testing"

	"axonrouter/proxy/internal/db/dbtest"
	"axonrouter/proxy/internal/lebrel"
	"axonrouter/proxy/internal/providers"
)

// setupLebrelMigrationDB provisions a scratch schema for the migration test.
//
// The test skips when no database is configured, which is the repository's
// contract for a database-backed test (AGENTS.md §5.C.4): a missing database
// is not a failure.
func setupLebrelMigrationDB(t *testing.T) (*sql.DB, func()) {
	t.Helper()
	handle, _, cleanup, err := dbtest.NewSchemaHandle("lebrelmigrate")
	if err != nil {
		if errors.Is(err, dbtest.ErrNoDatabase) {
			t.Skip("no database configured")
		}
		t.Fatalf("provision the scratch schema: %v", err)
	}
	if err := EnsureCoreSchema(handle); err != nil {
		cleanup()
		t.Fatalf("apply the schema: %v", err)
	}
	return handle, cleanup
}

// The pool row becomes one row per account.
//
// The pool used to live in a single connection row, and the dashboard showed
// that row as "1 connection" while the operator owned three accounts. The
// migration is what turns the old shape into the new one on an existing
// installation — without it, an operator who never re-imports keeps seeing
// one connection for a pool of accounts.
func TestMigrateLebrelPoolToPerAccountRows(t *testing.T) {
	conn, cleanup := setupLebrelMigrationDB(t)
	defer cleanup()

	// The pool row, in the shape the pool era wrote: EVERY account in ONE
	// row. It is built by hand rather than through EncodeRowData, which
	// writes one account per row.
	poolData := `{"providerSpecificData":{"lebrelAccounts":[` +
		`{"email":"a@example.com","cookies":{"__Secure-lebrel_identity.session_token":"cookie-a"},"turnsUsed":1,"day":"2026-12-11"},` +
		`{"email":"b@example.com","cookies":{"__Secure-lebrel_identity.session_token":"cookie-b"},"turnsUsed":2,"day":"2026-12-11"},` +
		`{"email":"c@example.com","cookies":{"__Secure-lebrel_identity.session_token":"cookie-c"}}` +
		`]}}`
	if _, err := conn.Exec(rebindQuery(
		`INSERT INTO providerConnections (id, provider, authType, name, isActive, data, createdAt, updatedAt)
		 VALUES (?, ?, ?, ?, 1, ?, ?, ?)`),
		"lebrel-pool", providers.LebrelID, providers.AuthTypeAPIKey, "Lebrel pool",
		poolData, "2026-12-11T00:00:00Z", "2026-12-11T00:00:00Z"); err != nil {
		t.Fatalf("seed the pool row: %v", err)
	}

	if err := MigrateLebrelPoolToPerAccountRows(conn); err != nil {
		t.Fatalf("migrate the pool: %v", err)
	}

	// One row per account, with the taxonomy's session kind.
	rows, err := conn.Query(rebindQuery(
		`SELECT id, authType, data FROM providerConnections WHERE provider = ? ORDER BY id`),
		providers.LebrelID)
	if err != nil {
		t.Fatalf("read the migrated rows: %v", err)
	}
	defer func() { _ = rows.Close() }()
	type migrated struct {
		id       string
		authType string
		data     string
	}
	var got []migrated
	for rows.Next() {
		var row migrated
		if err := rows.Scan(&row.id, &row.authType, &row.data); err != nil {
			t.Fatalf("scan a migrated row: %v", err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the migrated rows: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("the migration left %d rows, want 3 (one per account)", len(got))
	}
	for _, row := range got {
		if row.authType != providers.AuthTypeSessions {
			t.Errorf("the row %q has authType %q, want %q", row.id, row.authType, providers.AuthTypeSessions)
		}
		account, ok := lebrel.DecodeRowAccount(row.data)
		if !ok {
			t.Errorf("the row %q carries no readable account", row.id)
			continue
		}
		if account.SessionCookie() == "" {
			t.Errorf("the row %q lost the session cookie", row.id)
		}
	}

	// The pool row is gone: its accounts are rows now.
	var poolCount int
	if err := conn.QueryRow(rebindQuery(
		`SELECT COUNT(*) FROM providerConnections WHERE id = ?`), "lebrel-pool").Scan(&poolCount); err != nil {
		t.Fatalf("count the pool rows: %v", err)
	}
	if poolCount != 0 {
		t.Error("the pool row survived the migration")
	}
}

// The migration is idempotent: a second run leaves the split alone.
//
// It runs on every boot, so a run that duplicated or dropped rows would
// quietly damage the operator's accounts.
func TestMigrateLebrelPoolToPerAccountRowsIsIdempotent(t *testing.T) {
	conn, cleanup := setupLebrelMigrationDB(t)
	defer cleanup()

	poolData := `{"providerSpecificData":{"lebrelAccounts":[` +
		`{"email":"a@example.com","cookies":{"__Secure-lebrel_identity.session_token":"cookie-a"}},` +
		`{"email":"b@example.com","cookies":{"__Secure-lebrel_identity.session_token":"cookie-b"}}` +
		`]}}`
	if _, err := conn.Exec(rebindQuery(
		`INSERT INTO providerConnections (id, provider, authType, name, isActive, data, createdAt, updatedAt)
		 VALUES (?, ?, ?, ?, 1, ?, ?, ?)`),
		"lebrel-pool", providers.LebrelID, providers.AuthTypeAPIKey, "Lebrel pool",
		poolData, "2026-12-11T00:00:00Z", "2026-12-11T00:00:00Z"); err != nil {
		t.Fatalf("seed the pool row: %v", err)
	}

	for i := 0; i < 3; i++ {
		if err := MigrateLebrelPoolToPerAccountRows(conn); err != nil {
			t.Fatalf("migrate the pool (run %d): %v", i+1, err)
		}
	}

	var count int
	if err := conn.QueryRow(rebindQuery(
		`SELECT COUNT(*) FROM providerConnections WHERE provider = ?`), providers.LebrelID).Scan(&count); err != nil {
		t.Fatalf("count the lebrel rows: %v", err)
	}
	if count != 2 {
		t.Errorf("the migration left %d rows after three runs, want 2", count)
	}
}

// A BRIDGE connection is not a pool: the operator runs it themselves, with
// its own URL and key.
//
// The migration must leave it alone — it holds no account, and there is
// nothing to split.
func TestMigrateLebrelPoolLeavesABridgeConnectionAlone(t *testing.T) {
	conn, cleanup := setupLebrelMigrationDB(t)
	defer cleanup()

	bridgeData := `{"baseUrl":"http://127.0.0.1:8897","apiKey":"bridge-key"}`
	if _, err := conn.Exec(rebindQuery(
		`INSERT INTO providerConnections (id, provider, authType, name, isActive, data, createdAt, updatedAt)
		 VALUES (?, ?, ?, ?, 1, ?, ?, ?)`),
		"lebrel-bridge", providers.LebrelID, providers.AuthTypeAPIKey, "Lebrel bridge",
		bridgeData, "2026-12-11T00:00:00Z", "2026-12-11T00:00:00Z"); err != nil {
		t.Fatalf("seed the bridge row: %v", err)
	}

	if err := MigrateLebrelPoolToPerAccountRows(conn); err != nil {
		t.Fatalf("migrate the pool: %v", err)
	}

	var count int
	if err := conn.QueryRow(rebindQuery(
		`SELECT COUNT(*) FROM providerConnections WHERE id = ?`), "lebrel-bridge").Scan(&count); err != nil {
		t.Fatalf("count the bridge rows: %v", err)
	}
	if count != 1 {
		t.Error("the migration dropped the operator's bridge connection")
	}
}
