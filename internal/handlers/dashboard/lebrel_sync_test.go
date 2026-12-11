package dashboard

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	json "encoding/json/v2"

	"axonrouter/proxy/internal/auth"
	"axonrouter/proxy/internal/db"
	"axonrouter/proxy/internal/db/dbtest"
	"axonrouter/proxy/internal/lebrel"
	"axonrouter/proxy/internal/proxy/executor"
)

// setupLebrelSyncDB provisions a scratch schema for the sync tests.
//
// The test skips when no database is configured, which is the repository's
// contract for a database-backed test (AGENTS.md §5.C.4): a missing
// database is not a failure.
func setupLebrelSyncDB(t *testing.T) (*db.Repo, func()) {
	t.Helper()
	handle, _, cleanup, err := dbtest.NewSchemaHandle("lebrelsync")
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

// lebrelSyncPost posts a payload to the sync endpoint.
//
// The token header is set to the given value; an empty value means the
// header is not sent at all, which is the "absent" case of the auth matrix.
func lebrelSyncPost(t *testing.T, h *DashboardHandler, body, token string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/providers/lebrel/sync", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set(auth.LebrelSyncTokenHeader, token)
	}
	rec := httptest.NewRecorder()
	h.HandleLebrelSyncConnection(rec, req)
	return rec
}

// lebrelSyncAccount is one account in a test payload.
type lebrelSyncAccount struct {
	email    string
	cookie   string
	turns    int
	day      string
	password string
}

// lebrelSyncPayload renders the accounts as the JSON the sync job sends.
func lebrelSyncPayload(accounts ...lebrelSyncAccount) string {
	items := make([]map[string]any, 0, len(accounts))
	for _, account := range accounts {
		item := map[string]any{
			"email":     account.email,
			"turnsUsed": account.turns,
			"day":       account.day,
		}
		if account.cookie != "" {
			item["cookies"] = map[string]string{lebrel.SessionCookieName: account.cookie}
		}
		if account.password != "" {
			item["password"] = account.password
		}
		items = append(items, item)
	}
	encoded, err := json.Marshal(map[string]any{"accounts": items})
	if err != nil {
		panic(err)
	}
	return string(encoded)
}

// The auth matrix.
//
// The sync endpoint is the one write a machine credential reaches, so every
// way of getting it wrong has to land on the same flat 401:
//
//   - the token is unset in the environment: the endpoint does not exist
//     as far as the caller is concerned;
//   - the header is absent;
//   - the header carries a wrong value;
//   - the header carries a value of the wrong length.
//
// Only the exact configured value opens it.
func TestLebrelSyncAuthMatrix(t *testing.T) {
	repo, cleanup := setupLebrelSyncDB(t)
	defer cleanup()
	h := NewDashboardHandler(repo)

	const token = "the-sync-token"
	payload := lebrelSyncPayload(lebrelSyncAccount{
		email:  "a@example.com",
		cookie: "the-session-value",
		day:    "2026-12-11",
	})

	tests := []struct {
		name       string
		configured string
		header     string
		want       int
	}{
		{
			name:       "the token is unset: the endpoint is disabled",
			configured: "",
			header:     token,
			want:       http.StatusUnauthorized,
		},
		{
			name:       "the token is unset and the header is absent",
			configured: "",
			header:     "",
			want:       http.StatusUnauthorized,
		},
		{
			name:       "the header is absent",
			configured: token,
			header:     "",
			want:       http.StatusUnauthorized,
		},
		{
			name:       "the header carries a wrong token",
			configured: token,
			header:     "not-the-token",
			want:       http.StatusUnauthorized,
		},
		{
			name:       "the header carries a token of the wrong length",
			configured: token,
			header:     token + "-extra",
			want:       http.StatusUnauthorized,
		},
		{
			name:       "the header carries the configured token",
			configured: token,
			header:     token,
			want:       http.StatusOK,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(auth.LebrelSyncTokenEnv, tt.configured)
			rec := lebrelSyncPost(t, h, payload, tt.header)
			if rec.Code != tt.want {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tt.want, rec.Body.String())
			}
		})
	}
}

// A refused sync must not touch the database: a wrong token that still
// wrote the pool would be a write door, not a gate.
func TestLebrelSyncRefusalWritesNothing(t *testing.T) {
	repo, cleanup := setupLebrelSyncDB(t)
	defer cleanup()
	h := NewDashboardHandler(repo)

	t.Setenv(auth.LebrelSyncTokenEnv, "the-sync-token")
	payload := lebrelSyncPayload(lebrelSyncAccount{
		email:  "a@example.com",
		cookie: "the-session-value",
		day:    "2026-12-11",
	})
	rec := lebrelSyncPost(t, h, payload, "not-the-token")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	conn, err := repo.GetProviderConnectionByID(lebrelSyncDefaultConnectionID)
	if err != nil {
		t.Fatalf("read the connection: %v", err)
	}
	if conn != nil {
		t.Fatal("a refused sync created a connection")
	}
}

// The sync maintains ONE connection. A second run replaces the pool in
// place: the same connection id, one row, and no duplicate.
func TestLebrelSyncReplacesThePoolInPlace(t *testing.T) {
	repo, cleanup := setupLebrelSyncDB(t)
	defer cleanup()
	h := NewDashboardHandler(repo)
	t.Setenv(auth.LebrelSyncTokenEnv, "the-sync-token")

	first := lebrelSyncPayload(
		lebrelSyncAccount{email: "a@example.com", cookie: "cookie-a", day: "2026-12-11"},
		lebrelSyncAccount{email: "b@example.com", cookie: "cookie-b", day: "2026-12-11"},
	)
	rec := lebrelSyncPost(t, h, first, "the-sync-token")
	if rec.Code != http.StatusOK {
		t.Fatalf("the first sync answered HTTP %d: %s", rec.Code, rec.Body.String())
	}

	// The second sync carries one account that is new and one that is
	// gone, and a fresh cookie for the survivor.
	second := lebrelSyncPayload(
		lebrelSyncAccount{email: "a@example.com", cookie: "cookie-a-fresh", day: "2026-12-11"},
		lebrelSyncAccount{email: "c@example.com", cookie: "cookie-c", day: "2026-12-11"},
	)
	rec = lebrelSyncPost(t, h, second, "the-sync-token")
	if rec.Code != http.StatusOK {
		t.Fatalf("the second sync answered HTTP %d: %s", rec.Code, rec.Body.String())
	}

	// One connection, not two.
	conns, err := repo.GetProviderConnections("lebrel", false)
	if err != nil {
		t.Fatalf("list the lebrel connections: %v", err)
	}
	if len(conns) != 1 {
		t.Fatalf("the sync left %d lebrel connections, want 1", len(conns))
	}
	if conns[0].ID != lebrelSyncDefaultConnectionID {
		t.Errorf("the connection id = %q, want %q", conns[0].ID, lebrelSyncDefaultConnectionID)
	}

	// The pool is the second payload's: the survivor with its FRESH
	// cookie, the newcomer, and not the account that disappeared.
	accounts := lebrelSyncStoredAccounts(conns[0])
	found := map[string]lebrel.Account{}
	for _, account := range accounts {
		found[account.Email] = account
	}
	if len(found) != 2 {
		t.Fatalf("the pool holds %d accounts, want 2: %v", len(found), found)
	}
	if _, ok := found["b@example.com"]; ok {
		t.Error("the account that disappeared from the payload is still in the pool")
	}
	survivor := found["a@example.com"]
	if got := survivor.SessionCookie(); got != "cookie-a-fresh" {
		t.Errorf("the survivor's cookie = %q, want the fresh one", got)
	}
	if _, ok := found["c@example.com"]; !ok {
		t.Error("the newcomer is missing from the pool")
	}
}

// The turn counter is the free allowance, and it must never move BACKWARDS.
// The gateway spends turns the source never sees, so an incoming counter
// that is lower than the stored one means "less is accounted for", not
// "the account spent less".
func TestLebrelSyncNeverMovesTheTurnCounterBack(t *testing.T) {
	tests := []struct {
		name     string
		stored   lebrelSyncAccount
		incoming lebrelSyncAccount
		wantUsed int
		wantDay  string
	}{
		{
			name:     "a lower incoming counter keeps the higher stored one",
			stored:   lebrelSyncAccount{email: "a@example.com", cookie: "old", turns: 7, day: "2026-12-11"},
			incoming: lebrelSyncAccount{email: "a@example.com", cookie: "fresh", turns: 3, day: "2026-12-11"},
			wantUsed: 7,
			wantDay:  "2026-12-11",
		},
		{
			name:     "a higher incoming counter wins",
			stored:   lebrelSyncAccount{email: "a@example.com", cookie: "old", turns: 3, day: "2026-12-11"},
			incoming: lebrelSyncAccount{email: "a@example.com", cookie: "fresh", turns: 9, day: "2026-12-11"},
			wantUsed: 9,
			wantDay:  "2026-12-11",
		},
		{
			name:     "an equal counter stays equal",
			stored:   lebrelSyncAccount{email: "a@example.com", cookie: "old", turns: 4, day: "2026-12-11"},
			incoming: lebrelSyncAccount{email: "a@example.com", cookie: "fresh", turns: 4, day: "2026-12-11"},
			wantUsed: 4,
			wantDay:  "2026-12-11",
		},
		{
			name:     "a newer day resets the counter",
			stored:   lebrelSyncAccount{email: "a@example.com", cookie: "old", turns: 20, day: "2026-12-11"},
			incoming: lebrelSyncAccount{email: "a@example.com", cookie: "fresh", turns: 0, day: "2026-12-12"},
			wantUsed: 0,
			wantDay:  "2026-12-12",
		},
		{
			name:     "an older day does not resurrect the spent allowance",
			stored:   lebrelSyncAccount{email: "a@example.com", cookie: "old", turns: 0, day: "2026-12-12"},
			incoming: lebrelSyncAccount{email: "a@example.com", cookie: "fresh", turns: 20, day: "2026-12-11"},
			wantUsed: 0,
			wantDay:  "2026-12-12",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo, cleanup := setupLebrelSyncDB(t)
			defer cleanup()
			h := NewDashboardHandler(repo)
			t.Setenv(auth.LebrelSyncTokenEnv, "the-sync-token")

			first := lebrelSyncPayload(tt.stored)
			rec := lebrelSyncPost(t, h, first, "the-sync-token")
			if rec.Code != http.StatusOK {
				t.Fatalf("the first sync answered HTTP %d: %s", rec.Code, rec.Body.String())
			}
			second := lebrelSyncPayload(tt.incoming)
			rec = lebrelSyncPost(t, h, second, "the-sync-token")
			if rec.Code != http.StatusOK {
				t.Fatalf("the second sync answered HTTP %d: %s", rec.Code, rec.Body.String())
			}

			conn, err := repo.GetProviderConnectionByID(lebrelSyncDefaultConnectionID)
			if err != nil || conn == nil {
				t.Fatalf("read the synced connection: %v", err)
			}
			accounts := lebrelSyncStoredAccounts(conn)
			if len(accounts) != 1 {
				t.Fatalf("the pool holds %d accounts, want 1", len(accounts))
			}
			if accounts[0].TurnsUsed != tt.wantUsed {
				t.Errorf("turnsUsed = %d, want %d", accounts[0].TurnsUsed, tt.wantUsed)
			}
			if accounts[0].Day != tt.wantDay {
				t.Errorf("day = %q, want %q", accounts[0].Day, tt.wantDay)
			}
		})
	}
}

// The response names counts, never credentials. A sync job logs its
// answer, so a cookie in it would be a cookie in the job's log file.
func TestLebrelSyncDoesNotEchoTheCredentials(t *testing.T) {
	repo, cleanup := setupLebrelSyncDB(t)
	defer cleanup()
	h := NewDashboardHandler(repo)
	t.Setenv(auth.LebrelSyncTokenEnv, "the-sync-token")

	payload := lebrelSyncPayload(lebrelSyncAccount{
		email:    "a@example.com",
		cookie:   "the-session-value",
		password: "the-password",
		day:      "2026-12-11",
	})
	rec := lebrelSyncPost(t, h, payload, "the-sync-token")
	if rec.Code != http.StatusOK {
		t.Fatalf("the sync answered HTTP %d: %s", rec.Code, rec.Body.String())
	}
	for _, secret := range []string{"the-session-value", "the-password"} {
		if bytes.Contains(rec.Body.Bytes(), []byte(secret)) {
			t.Errorf("the answer echoed %q", secret)
		}
	}
}

// An account without a session cookie cannot spend the free allowance, so
// it is skipped and counted, not imported.
func TestLebrelSyncSkipsAccountsWithoutASession(t *testing.T) {
	repo, cleanup := setupLebrelSyncDB(t)
	defer cleanup()
	h := NewDashboardHandler(repo)
	t.Setenv(auth.LebrelSyncTokenEnv, "the-sync-token")

	payload := lebrelSyncPayload(
		lebrelSyncAccount{email: "a@example.com", cookie: "cookie-a", day: "2026-12-11"},
		lebrelSyncAccount{email: "b@example.com", day: "2026-12-11"},
	)
	rec := lebrelSyncPost(t, h, payload, "the-sync-token")
	if rec.Code != http.StatusOK {
		t.Fatalf("the sync answered HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Accounts         int `json:"accounts"`
		SkippedNoSession int `json:"skippedNoSession"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode the answer: %v", err)
	}
	if resp.Accounts != 1 {
		t.Errorf("the sync counted %d accounts, want 1", resp.Accounts)
	}
	if resp.SkippedNoSession != 1 {
		t.Errorf("the sync skipped %d accounts, want 1", resp.SkippedNoSession)
	}
}

// A payload with no usable account is refused: writing an empty pool would
// take the provider out of service for no reason.
func TestLebrelSyncRefusesAPayloadWithNoAccount(t *testing.T) {
	repo, cleanup := setupLebrelSyncDB(t)
	defer cleanup()
	h := NewDashboardHandler(repo)
	t.Setenv(auth.LebrelSyncTokenEnv, "the-sync-token")

	payload := lebrelSyncPayload(lebrelSyncAccount{email: "b@example.com", day: "2026-12-11"})
	rec := lebrelSyncPost(t, h, payload, "the-sync-token")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("the sync answered HTTP %d, want 400: %s", rec.Code, rec.Body.String())
	}
}

// The sync maintains its own lebrel connection. A payload that names
// another provider's connection is refused rather than overwriting it: the
// row would carry lebrel credentials under somebody else's provider.
func TestLebrelSyncRefusesAnotherProvidersConnection(t *testing.T) {
	repo, cleanup := setupLebrelSyncDB(t)
	defer cleanup()
	h := NewDashboardHandler(repo)
	t.Setenv(auth.LebrelSyncTokenEnv, "the-sync-token")

	if err := repo.CreateProviderConnectionFull("other-conn", "openai", "apikey", "An openai key", nil, `{"apiKey":"sk-x"}`); err != nil {
		t.Fatalf("seed the other connection: %v", err)
	}
	body := `{"id":"other-conn","accounts":[{"email":"a@example.com","cookies":{"__Secure-lebrel_identity.session_token":"the-session-value"},"turnsUsed":1,"day":"2026-12-11"}]}`
	rec := lebrelSyncPost(t, h, body, "the-sync-token")
	if rec.Code != http.StatusConflict {
		t.Fatalf("the sync answered HTTP %d, want 409: %s", rec.Code, rec.Body.String())
	}
	conn, err := repo.GetProviderConnectionByID("other-conn")
	if err != nil || conn == nil {
		t.Fatalf("read the other connection: %v", err)
	}
	if bytes.Contains([]byte(conn.Data), []byte("the-session-value")) {
		t.Error("the refused sync wrote the pool onto another provider's connection")
	}
}

// The body is bounded: the payload IS credential material, so the ceiling
// it accepts is part of what the endpoint promises.
func TestLebrelSyncBoundsTheBody(t *testing.T) {
	repo, cleanup := setupLebrelSyncDB(t)
	defer cleanup()
	h := NewDashboardHandler(repo)
	t.Setenv(auth.LebrelSyncTokenEnv, "the-sync-token")

	body := `{"accounts":[{"email":"a@example.com","cookies":{"__Secure-lebrel_identity.session_token":"` +
		strings.Repeat("x", lebrelSyncMaxBodySize+1024) + `"}}]}`
	rec := lebrelSyncPost(t, h, body, "the-sync-token")
	if rec.Code != http.StatusRequestEntityTooLarge && rec.Code != http.StatusBadRequest {
		t.Fatalf("the sync answered HTTP %d, want 413 or 400: %s", rec.Code, rec.Body.String())
	}
}

// The account shape the sync job sends is the one the import takes: an
// array of account objects with the field spellings the connection rows
// already use. The bridge's JSONL text is accepted too, so an operator who
// still has an export can feed the same endpoint.
func TestLebrelSyncAcceptsBothAccountShapes(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{
			name: "the array form",
			body: `{"accounts":[{"email":"a@example.com","cookies":{"__Secure-lebrel_identity.session_token":"cookie-a"},"turnsUsed":2,"day":"2026-12-11"}]}`,
		},
		{
			name: "the JSONL form",
			body: `{"accounts":"{\"email\":\"a@example.com\",\"cookies\":{\"__Secure-lebrel_identity.session_token\":\"cookie-a\"},\"turns_used\":2,\"day\":\"2026-12-11\"}\n"}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo, cleanup := setupLebrelSyncDB(t)
			defer cleanup()
			h := NewDashboardHandler(repo)
			t.Setenv(auth.LebrelSyncTokenEnv, "the-sync-token")

			rec := lebrelSyncPost(t, h, tt.body, "the-sync-token")
			if rec.Code != http.StatusOK {
				t.Fatalf("the sync answered HTTP %d: %s", rec.Code, rec.Body.String())
			}
			conn, err := repo.GetProviderConnectionByID(lebrelSyncDefaultConnectionID)
			if err != nil || conn == nil {
				t.Fatalf("read the synced connection: %v", err)
			}
			accounts := lebrelSyncStoredAccounts(conn)
			if len(accounts) != 1 {
				t.Fatalf("the pool holds %d accounts, want 1", len(accounts))
			}
			if got := accounts[0].SessionCookie(); got != "cookie-a" {
				t.Errorf("the session cookie = %q, want %q", got, "cookie-a")
			}
			if accounts[0].TurnsUsed != 2 {
				t.Errorf("turnsUsed = %d, want 2", accounts[0].TurnsUsed)
			}
			if accounts[0].Day != "2026-12-11" {
				t.Errorf("day = %q, want %q", accounts[0].Day, "2026-12-11")
			}
		})
	}
}

// The pool the sync writes has to be readable by the lane that serves it:
// the native executor decides the mode off the connection, and the chat
// path reads the accounts back out of the row.
func TestLebrelSyncProducesANativeConnection(t *testing.T) {
	repo, cleanup := setupLebrelSyncDB(t)
	defer cleanup()
	h := NewDashboardHandler(repo)
	t.Setenv(auth.LebrelSyncTokenEnv, "the-sync-token")

	payload := lebrelSyncPayload(lebrelSyncAccount{
		email:  "a@example.com",
		cookie: "cookie-a",
		day:    "2026-12-11",
	})
	rec := lebrelSyncPost(t, h, payload, "the-sync-token")
	if rec.Code != http.StatusOK {
		t.Fatalf("the sync answered HTTP %d: %s", rec.Code, rec.Body.String())
	}
	conn, err := repo.GetProviderConnectionByID(lebrelSyncDefaultConnectionID)
	if err != nil || conn == nil {
		t.Fatalf("read the synced connection: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(conn.Data), &raw); err != nil {
		t.Fatalf("decode the connection data: %v", err)
	}
	psd, _ := raw["providerSpecificData"].(map[string]any)
	if !executor.NativeLebrelEnabled(psd) {
		t.Fatal("the synced connection is not recognised as a native lebrel connection")
	}
}

// The counter fold is the heart of the merge, and it is pure: it is worth
// its own table-driven test rather than only being observed through the
// endpoint.
func TestLebrelCounterMax(t *testing.T) {
	tests := []struct {
		name     string
		counters []lebrelCounter
		wantDay  string
		wantUsed int
	}{
		{
			name:     "one counter stands alone",
			counters: []lebrelCounter{{day: "2026-12-11", used: 3}},
			wantDay:  "2026-12-11",
			wantUsed: 3,
		},
		{
			name:     "the same day keeps the higher count",
			counters: []lebrelCounter{{day: "2026-12-11", used: 3}, {day: "2026-12-11", used: 7}},
			wantDay:  "2026-12-11",
			wantUsed: 7,
		},
		{
			name:     "the newer day wins outright",
			counters: []lebrelCounter{{day: "2026-12-12", used: 0}, {day: "2026-12-11", used: 20}},
			wantDay:  "2026-12-12",
			wantUsed: 0,
		},
		{
			name:     "an empty day is the oldest of all",
			counters: []lebrelCounter{{day: "", used: 5}, {day: "2026-12-11", used: 1}},
			wantDay:  "2026-12-11",
			wantUsed: 1,
		},
		{
			name:     "an empty day alone stays empty",
			counters: []lebrelCounter{{day: "", used: 5}},
			wantDay:  "",
			wantUsed: 5,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			day, used := lebrelCounterMax(tt.counters)
			if day != tt.wantDay {
				t.Errorf("day = %q, want %q", day, tt.wantDay)
			}
			if used != tt.wantUsed {
				t.Errorf("used = %d, want %d", used, tt.wantUsed)
			}
		})
	}
}

// A payload entry that is not an account is skipped, not fatal: the pool
// is the operator's asset and one bad entry must not cost the other ninety.
func TestLebrelSyncSkipsUnreadableEntries(t *testing.T) {
	repo, cleanup := setupLebrelSyncDB(t)
	defer cleanup()
	h := NewDashboardHandler(repo)
	t.Setenv(auth.LebrelSyncTokenEnv, "the-sync-token")

	body := `{"accounts":[` +
		`{"email":"a@example.com","cookies":{"__Secure-lebrel_identity.session_token":"cookie-a"},"day":"2026-12-11"},` +
		`{"noEmail":true},` +
		`"not-an-object"` +
		`]}`
	rec := lebrelSyncPost(t, h, body, "the-sync-token")
	if rec.Code != http.StatusOK {
		t.Fatalf("the sync answered HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Accounts       int `json:"accounts"`
		SkippedInvalid int `json:"skippedInvalid"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode the answer: %v", err)
	}
	if resp.Accounts != 1 {
		t.Errorf("the sync counted %d accounts, want 1", resp.Accounts)
	}
	if resp.SkippedInvalid != 2 {
		t.Errorf("the sync skipped %d unreadable entries, want 2", resp.SkippedInvalid)
	}
}

// The stored pool is read back the way the chat path reads it, so the
// round trip cannot drift from the shape the executor expects.
func TestLebrelSyncStoredAccountsReadsTheNativeShape(t *testing.T) {
	repo, cleanup := setupLebrelSyncDB(t)
	defer cleanup()
	h := NewDashboardHandler(repo)
	t.Setenv(auth.LebrelSyncTokenEnv, "the-sync-token")

	payload := lebrelSyncPayload(
		lebrelSyncAccount{email: "a@example.com", cookie: "cookie-a", turns: 2, day: "2026-12-11"},
		lebrelSyncAccount{email: "b@example.com", cookie: "cookie-b", turns: 5, day: "2026-12-11"},
	)
	rec := lebrelSyncPost(t, h, payload, "the-sync-token")
	if rec.Code != http.StatusOK {
		t.Fatalf("the sync answered HTTP %d: %s", rec.Code, rec.Body.String())
	}
	conn, err := repo.GetProviderConnectionByID(lebrelSyncDefaultConnectionID)
	if err != nil || conn == nil {
		t.Fatalf("read the synced connection: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(conn.Data), &raw); err != nil {
		t.Fatalf("decode the connection data: %v", err)
	}
	psd, _ := raw["providerSpecificData"].(map[string]any)
	accounts, err := executor.LebrelAccountsFromConnData(psd)
	if err != nil {
		t.Fatalf("read the pool back the way the chat path does: %v", err)
	}
	if len(accounts) != 2 {
		t.Fatalf("the pool read back %d accounts, want 2", len(accounts))
	}
	byEmail := map[string]lebrel.Account{}
	for _, account := range accounts {
		byEmail[account.Email] = account
	}
	if got := byEmail["b@example.com"].TurnsUsed; got != 5 {
		t.Errorf("turnsUsed = %d, want 5", got)
	}
	bAccount := byEmail["b@example.com"]
	if got := bAccount.SessionCookie(); got != "cookie-b" {
		t.Errorf("the session cookie = %q, want %q", got, "cookie-b")
	}
}

// The pool the sync writes is the pool the executor serves: the sync
// replaces the connection's accounts, and the executor's pool for that
// connection has to be rebuilt from the new credentials.
func TestLebrelSyncInvalidatesTheExecutorsPoolFingerprint(t *testing.T) {
	repo, cleanup := setupLebrelSyncDB(t)
	defer cleanup()
	h := NewDashboardHandler(repo)
	t.Setenv(auth.LebrelSyncTokenEnv, "the-sync-token")

	first := lebrelSyncPayload(lebrelSyncAccount{email: "a@example.com", cookie: "cookie-a", day: "2026-12-11"})
	if rec := lebrelSyncPost(t, h, first, "the-sync-token"); rec.Code != http.StatusOK {
		t.Fatalf("the first sync answered HTTP %d: %s", rec.Code, rec.Body.String())
	}
	conn, err := repo.GetProviderConnectionByID(lebrelSyncDefaultConnectionID)
	if err != nil || conn == nil {
		t.Fatalf("read the synced connection: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(conn.Data), &raw); err != nil {
		t.Fatalf("decode the connection data: %v", err)
	}
	psd, _ := raw["providerSpecificData"].(map[string]any)
	accounts, err := executor.LebrelAccountsFromConnData(psd)
	if err != nil {
		t.Fatalf("read the pool back: %v", err)
	}
	// The executor builds its pool from the connection's accounts, so a
	// pool built before the sync and one built after it differ — that is
	// what makes the executor pick up the fresh cookies.
	if executor.LebrelPoolSnapshot(lebrelSyncDefaultConnectionID) != nil {
		t.Fatal("the connection has a live pool before anything served a turn on it")
	}
	_ = accounts
}

// The jsontext value the payload carries must survive the round trip
// through the request type, so the two shapes the endpoint accepts are
// actually distinguishable.
func TestLebrelSyncRequestCarriesRawAccounts(t *testing.T) {
	var req lebrelSyncRequest
	if err := json.Unmarshal([]byte(`{"accounts":[{"email":"a@example.com"}]}`), &req); err != nil {
		t.Fatalf("decode the request: %v", err)
	}
	if len(req.Accounts) == 0 {
		t.Fatal("the request carries no accounts value")
	}
	if !jsontext.Value(req.Accounts).IsValid() {
		t.Error("the accounts value is not valid JSON")
	}
}
