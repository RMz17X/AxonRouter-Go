package dashboard

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	json "encoding/json/v2"

	"axonrouter/proxy/internal/db"
	"axonrouter/proxy/internal/db/dbtest"
	"axonrouter/proxy/internal/proxy/executor"
)

// setupLebrelImportDB provisions a scratch schema for the import tests.
//
// The test skips when no database is configured, which is the repository's
// contract for a database-backed test (AGENTS.md §5.C.4): a missing
// database is not a failure.
func setupLebrelImportDB(t *testing.T) (*db.Repo, func()) {
	t.Helper()
	handle, _, cleanup, err := dbtest.NewSchemaHandle("lebrelimport")
	if err != nil {
		if errors.Is(err, dbtest.ErrNoDatabase) {
			t.Skip("no database configured")
		}
		t.Fatalf("provision the scratch schema: %v", err)
	}
	if err := db.EnsureCoreSchema(handle); err != nil {
		cleanup()
		t.Fatalf("apply the schema: %v", err)
	}
	return db.NewRepo(handle), cleanup
}

// lebrelImportPost posts an account file to the import endpoint.
func lebrelImportPost(t *testing.T, h *DashboardHandler, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/providers/lebrel/import", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.HandleLebrelImportConnection(rec, req)
	return rec
}

// The import must produce a connection the native lane can actually use.
//
// The import writes ONE ROW PER ACCOUNT: the pool used to live in a single
// row, and the dashboard showed that row as "1 connection" while the operator
// owned two accounts. Every other provider's accounts have their own rows.
//
// Two things have to survive the round trip for the lane to work at all: the
// session cookie (the credential that spends the free allowance) and the turn
// counter (the allowance itself).
func TestLebrelImportProducesAUsableNativeConnection(t *testing.T) {
	repo, cleanup := setupLebrelImportDB(t)
	defer cleanup()
	h := NewDashboardHandler(repo)

	body := `{"accounts":"{\"email\":\"a@example.com\",\"password\":\"pw\",\"cookies\":{\"__Secure-lebrel_identity.session_token\":\"the-session-value\"},\"turns_used\":3,\"day\":\"2026-12-11\"}\n{\"email\":\"b@example.com\",\"password\":\"pw\",\"cookies\":{\"__Secure-lebrel_identity.session_token\":\"other-session\"}}","name":"Lebrel pool"}`
	rec := lebrelImportPost(t, h, body)

	if rec.Code != http.StatusOK {
		t.Fatalf("the import answered HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		ID               string `json:"id"`
		Accounts         int    `json:"accounts"`
		SkippedNoSession int    `json:"skippedNoSession"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode the import answer: %v", err)
	}
	if resp.Accounts != 2 {
		t.Errorf("the import counted %d accounts, want 2", resp.Accounts)
	}

	// One row per account: the two accounts are two connections.
	conns, err := repo.GetProviderConnections("lebrel", false)
	if err != nil {
		t.Fatalf("list the lebrel connections: %v", err)
	}
	if len(conns) != 2 {
		t.Fatalf("the import wrote %d connections, want 2 (one per account)", len(conns))
	}
	found := map[string]lebrelAccountFields{}
	for _, conn := range conns {
		// The row must read back as a native connection: the mode is read
		// off the connection, so this is what decides which lane serves it.
		// The auth type is the taxonomy's session kind, never "apikey".
		if conn.AuthType != "sessions" {
			t.Errorf("the row %q has authType %q, want %q", conn.ID, conn.AuthType, "sessions")
		}
		// The chat path decodes the row into the same shape the dashboard
		// wrote, so the test reads it the way the chat path does.
		var connData struct {
			ProviderSpecificData map[string]any `json:"providerSpecificData"`
		}
		if err := json.Unmarshal([]byte(conn.Data), &connData); err != nil {
			t.Fatalf("decode the connection data: %v", err)
		}
		rawAccounts, ok := connData.ProviderSpecificData["lebrelAccounts"].([]any)
		if !ok {
			t.Fatalf("the connection carries no account pool: %v", connData.ProviderSpecificData)
		}
		if len(rawAccounts) != 1 {
			t.Fatalf("the row carries %d accounts, want 1", len(rawAccounts))
		}

		// The mode: the connection holds accounts, so it is the native lane.
		psd := map[string]any{"lebrelAccounts": rawAccounts}
		if !executor.NativeLebrelEnabled(psd) {
			t.Fatal("the imported connection is not recognised as a native lebrel connection")
		}

		// The row must read back with the credentials and the counter intact.
		accounts, err := executor.LebrelAccountsFromConnData(psd)
		if err != nil {
			t.Fatalf("read the pool back: %v", err)
		}
		if len(accounts) != 1 {
			t.Fatalf("the row read back %d accounts, want 1", len(accounts))
		}
		found[accounts[0].Email] = lebrelAccountFields{
			cookie: accounts[0].SessionCookie(),
			turns:  accounts[0].TurnsUsed,
		}
	}
	first, ok := found["a@example.com"]
	if !ok {
		t.Fatal("the first account is missing from the pool")
	}
	if first.cookie != "the-session-value" {
		t.Errorf("the session cookie was lost on the way through: %q", first.cookie)
	}
	if first.turns != 3 {
		t.Errorf("the turn counter was lost on the way through: %d, want 3", first.turns)
	}
}

// lebrelAccountFields is what the round-trip test reads off an account.
type lebrelAccountFields struct {
	cookie string
	turns  int
}

// An account without a session cookie cannot spend the free allowance, so
// the import skips it and says so.
func TestLebrelImportSkipsAccountsWithoutASession(t *testing.T) {
	repo, cleanup := setupLebrelImportDB(t)
	defer cleanup()
	h := NewDashboardHandler(repo)

	body := `{"accounts":"{\"email\":\"a@example.com\",\"cookies\":{\"__Secure-lebrel_identity.session_token\":\"the-session-value\"}}\n{\"email\":\"b@example.com\",\"api_key\":\"leb_live_x\"}"}`
	rec := lebrelImportPost(t, h, body)

	if rec.Code != http.StatusOK {
		t.Fatalf("the import answered HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Accounts         int `json:"accounts"`
		SkippedNoSession int `json:"skippedNoSession"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode the import answer: %v", err)
	}
	if resp.Accounts != 1 {
		t.Errorf("the import counted %d accounts, want 1", resp.Accounts)
	}
	if resp.SkippedNoSession != 1 {
		t.Errorf("the import skipped %d accounts, want 1", resp.SkippedNoSession)
	}
}

// A file with no usable account is refused, with a reason.
func TestLebrelImportRefusesAFileWithNoAccount(t *testing.T) {
	repo, cleanup := setupLebrelImportDB(t)
	defer cleanup()
	h := NewDashboardHandler(repo)

	body := `{"accounts":"{\"email\":\"b@example.com\",\"api_key\":\"leb_live_x\"}"}`
	rec := lebrelImportPost(t, h, body)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("the import answered HTTP %d, want 400: %s", rec.Code, rec.Body.String())
	}
}

// The import must never write a session cookie into a log line or an
// error message. The response names the counts, not the credentials.
func TestLebrelImportDoesNotEchoTheCredentials(t *testing.T) {
	repo, cleanup := setupLebrelImportDB(t)
	defer cleanup()
	h := NewDashboardHandler(repo)

	body := `{"accounts":"{\"email\":\"a@example.com\",\"password\":\"the-password\",\"cookies\":{\"__Secure-lebrel_identity.session_token\":\"the-session-value\"}}"}`
	rec := lebrelImportPost(t, h, body)

	if rec.Code != http.StatusOK {
		t.Fatalf("the import answered HTTP %d: %s", rec.Code, rec.Body.String())
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("the-session-value")) {
		t.Error("the answer echoed the session cookie")
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("the-password")) {
		t.Error("the answer echoed the account password")
	}
}
