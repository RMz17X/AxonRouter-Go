package db

import (
	json "encoding/json/v2"
	"testing"

	"axonrouter/proxy/internal/db/dbtest"
)

// A token refresh on a connection that AxonRouter had disabled must bring
// the row back into rotation.
//
// The bug: `replace: true` wrote the fresh token into the row but left
// `isActive = 0` and the old `lastError` ("token refresh rejected with
// status 400") in place. The re-auth that produced the token reported
// success, the Collector logged "oauth pushed (HTTP 200)", and the router
// still skipped the account. The re-auth succeeded and the account stayed
// dead.
//
// The failure state described the OLD credential, so a fresh credential has
// to clear it — the same reset SetConnectionStatus(id, true) performs.
func TestReplaceProviderConnectionPayload_ReenablesADisabledConnection(t *testing.T) {
	conn, _, cleanup, err := dbtest.NewSchemaHandle("replace_reenable")
	if err != nil {
		t.Skipf("skipping database test (no test postgres): %v", err)
		return
	}
	defer cleanup()
	if err := EnsureCoreSchema(conn); err != nil {
		t.Fatalf("EnsureCoreSchema failed: %v", err)
	}
	repo := NewRepo(conn)

	if _, err := conn.Exec(
		`INSERT INTO providerConnections (id, provider, authType, name, isActive, data, createdAt, updatedAt)
		 VALUES ('conn-1', 'minimax-code-global', 'oauth', 'conn-1', 0, $1, NOW(), NOW())`,
		`{"status":"disabled","testStatus":"disabled","lastError":"token refresh rejected with status 400","disabledReason":"invalid access token","oauthFailureCount":3}`,
	); err != nil {
		t.Fatalf("insert disabled connection: %v", err)
	}

	if err := repo.ReplaceProviderConnectionPayload("conn-1", "conn-1", `{"apiKey":"fresh"}`); err != nil {
		t.Fatalf("ReplaceProviderConnectionPayload: %v", err)
	}

	var isActive int
	if err := conn.QueryRow(`SELECT isActive FROM providerConnections WHERE id = 'conn-1'`).Scan(&isActive); err != nil {
		t.Fatalf("read isActive: %v", err)
	}
	if isActive != 1 {
		t.Errorf("isActive = %d, want 1: a fresh credential must re-enable the row", isActive)
	}

	var raw string
	if err := conn.QueryRow(`SELECT data FROM providerConnections WHERE id = 'conn-1'`).Scan(&raw); err != nil {
		t.Fatalf("read data: %v", err)
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(raw), &data); err != nil {
		t.Fatalf("decode data: %v", err)
	}
	if data["status"] != "active" {
		t.Errorf("status = %v, want active", data["status"])
	}
	if data["testStatus"] != "active" {
		t.Errorf("testStatus = %v, want active", data["testStatus"])
	}
	if data["lastError"] != nil {
		t.Errorf("lastError = %v, want it cleared", data["lastError"])
	}
	if data["disabledReason"] != nil {
		t.Errorf("disabledReason = %v, want it cleared", data["disabledReason"])
	}
	if got, ok := data["oauthFailureCount"].(float64); !ok || got != 0 {
		t.Errorf("oauthFailureCount = %v, want 0", data["oauthFailureCount"])
	}
}

// The new credential must actually land: a replace that only flipped
// isActive without writing the payload would re-enable a dead token.
func TestReplaceProviderConnectionPayload_WritesTheNewCredential(t *testing.T) {
	conn, _, cleanup, err := dbtest.NewSchemaHandle("replace_payload")
	if err != nil {
		t.Skipf("skipping database test (no test postgres): %v", err)
		return
	}
	defer cleanup()
	if err := EnsureCoreSchema(conn); err != nil {
		t.Fatalf("EnsureCoreSchema failed: %v", err)
	}
	repo := NewRepo(conn)

	if _, err := conn.Exec(
		`INSERT INTO providerConnections (id, provider, authType, name, isActive, data, createdAt, updatedAt)
		 VALUES ('conn-1', 'minimax-code-global', 'oauth', 'old-name', 1, '{}', NOW(), NOW())`,
	); err != nil {
		t.Fatalf("insert connection: %v", err)
	}

	if err := repo.ReplaceProviderConnectionPayload("conn-1", "renamed", `{"apiKey":"fresh-token"}`); err != nil {
		t.Fatalf("ReplaceProviderConnectionPayload: %v", err)
	}

	var name string
	if err := conn.QueryRow(`SELECT name FROM providerConnections WHERE id = 'conn-1'`).Scan(&name); err != nil {
		t.Fatalf("read name: %v", err)
	}
	if name != "renamed" {
		t.Errorf("name = %q, want renamed", name)
	}

	var raw string
	if err := conn.QueryRow(`SELECT data FROM providerConnections WHERE id = 'conn-1'`).Scan(&raw); err != nil {
		t.Fatalf("read data: %v", err)
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(raw), &data); err != nil {
		t.Fatalf("decode data: %v", err)
	}
	if data["apiKey"] != "fresh-token" {
		t.Errorf("apiKey = %v, want fresh-token", data["apiKey"])
	}
}

// A replace on a row that does not exist must fail loudly rather than
// silently succeed and report a healthy account.
func TestReplaceProviderConnectionPayload_UnknownIDFails(t *testing.T) {
	conn, _, cleanup, err := dbtest.NewSchemaHandle("replace_unknown")
	if err != nil {
		t.Skipf("skipping database test (no test postgres): %v", err)
		return
	}
	defer cleanup()
	if err := EnsureCoreSchema(conn); err != nil {
		t.Fatalf("EnsureCoreSchema failed: %v", err)
	}
	repo := NewRepo(conn)

	if err := repo.ReplaceProviderConnectionPayload("nope", "x", "{}"); err == nil {
		t.Fatal("expected an error for an unknown connection id")
	}
}
