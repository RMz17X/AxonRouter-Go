package handlers

import (
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	json "encoding/json/v2"

	"axonrouter/proxy/internal/db"
	"axonrouter/proxy/internal/db/dbtest"
	"axonrouter/proxy/internal/handlerutil"
)

// The end-to-end proof that "usage by API key" means the CALLER's key.
//
// The ledger stores two different keys per row: usageHistory.apiKey is the
// UPSTREAM provider credential, and usageHistory.clientKey is the AxonRouter
// key the client presented. The breakdown must group on the second one. When
// it grouped on the upstream credential, the dashboard's per-key table showed
// backend accounts and named them after masked provider credentials, which
// never resolve to a configured key's name.
//
// The suite runs against a real PostgreSQL schema (internal/db/dbtest), not a
// mock: the raw path reads the ledger through the production projection, and
// a mock would prove nothing about the query that actually runs.

// setupStatsEnv provisions a throwaway PostgreSQL schema with the real core
// schema and returns a repo over it plus the cleanup.
func setupStatsEnv(t *testing.T) (*sql.DB, *db.Repo) {
	t.Helper()
	// The raw-window aggregate is a process-global cache keyed on the window's
	// shape, so a window folded by one test is still served to the next one.
	// A cold cache per test is what the handler would see on a fresh process.
	resetUsageWindowCache()
	t.Cleanup(resetUsageWindowCache)
	conn, _, cleanup, err := dbtest.NewSchemaHandle("stats")
	if err != nil {
		if errors.Is(err, dbtest.ErrNoDatabase) {
			t.Skipf("skipping database-backed test: %v", err)
		}
		t.Fatalf("provision test database: %v", err)
	}
	t.Cleanup(cleanup)
	if err := db.EnsureCoreSchema(conn); err != nil {
		t.Fatalf("ensure core schema: %v", err)
	}
	return conn, db.NewRepo(conn)
}

// seedLedgerRow writes one usageHistory row with both keys: the upstream
// credential and the caller's key.
func seedLedgerRow(t *testing.T, repo *db.Repo, upstreamKey, clientKey, model, connID string, prompt, completion int) {
	t.Helper()
	if err := repo.InsertUsageHistory("openai", model, connID, upstreamKey, "/v1/chat/completions",
		prompt, completion, 0.5, "success", 0, "{}", "{}", clientKey); err != nil {
		t.Fatalf("insert usage history: %v", err)
	}
}

// statsByAPIKey reads the byApiKey breakdown out of a stats response.
func statsByAPIKey(t *testing.T, repo *db.Repo, period string) map[string]ApiKeyUsageItem {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/usage/stats?period="+period+"&views=provider,apiKey", nil)
	HandleUsageStats(repo)(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
	}
	var resp UsageStatsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return resp.ByApiKey
}

// Two requests with the SAME caller key but DIFFERENT upstream accounts
// aggregate under ONE byApiKey row, named after that caller key. The upstream
// credential appears nowhere in the dimension.
func TestUsageStats_ByApiKeyAggregatesOnCallerKey(t *testing.T) {
	_, repo := setupStatsEnv(t)

	const keyA = "sk-8b71f86e0a1f2fb5-nhz496-cfa1c800"
	const keyB = "sk-8b71f86e0a1f2fb5-s59ir7-9362e34f"
	const upstreamA = "sk-upstream-aaaaaaaaaaaa-bbbb"
	const upstreamB = "sk-upstream-bbbbbbbbbbbb-cccc"

	if err := repo.CreateApiKey("id-a", keyA, "Laptop", "machine-1"); err != nil {
		t.Fatalf("create api key A: %v", err)
	}
	if err := repo.CreateApiKey("id-b", keyB, "Desktop", "machine-1"); err != nil {
		t.Fatalf("create api key B: %v", err)
	}

	maskA := handlerutil.MaskAPIKey(keyA)
	maskB := handlerutil.MaskAPIKey(keyB)

	// Two upstream accounts, one caller key: one bucket.
	seedLedgerRow(t, repo, upstreamA, maskA, "gpt-5.5", "conn-1", 10, 5)
	seedLedgerRow(t, repo, upstreamB, maskA, "gpt-5.5", "conn-2", 20, 6)
	// A second caller key on the SAME upstream account: a second bucket.
	seedLedgerRow(t, repo, upstreamA, maskB, "gpt-5.5", "conn-1", 30, 7)
	// A keyless request: the keyless bucket.
	seedLedgerRow(t, repo, upstreamA, "", "gpt-5.5", "conn-1", 40, 8)

	buckets := statsByAPIKey(t, repo, "24h")
	if len(buckets) != 3 {
		t.Fatalf("byApiKey buckets = %d, want 3 (keyA, keyB, no-key): %+v", len(buckets), buckets)
	}

	byName := map[string]ApiKeyUsageItem{}
	for _, item := range buckets {
		byName[item.KeyName] = item
	}

	// The two requests under keyA are ONE row, named after keyA.
	laptop, ok := byName["Laptop"]
	if !ok {
		t.Fatalf("no bucket named Laptop (have %v)", byName)
	}
	if laptop.Requests != 2 {
		t.Errorf("Laptop requests = %d, want 2: two upstream accounts under one caller key are one row", laptop.Requests)
	}
	if laptop.PromptTokens != 30 {
		t.Errorf("Laptop promptTokens = %d, want 30", laptop.PromptTokens)
	}

	desktop, ok := byName["Desktop"]
	if !ok {
		t.Fatalf("no bucket named Desktop (have %v)", byName)
	}
	if desktop.Requests != 1 {
		t.Errorf("Desktop requests = %d, want 1", desktop.Requests)
	}

	local, ok := byName["Local (No Key)"]
	if !ok {
		t.Fatalf("no bucket named Local (No Key) (have %v)", byName)
	}
	if local.Requests != 1 {
		t.Errorf("Local (No Key) requests = %d, want 1", local.Requests)
	}

	// No upstream credential may appear anywhere in the dimension.
	for key, item := range buckets {
		if item.ApiKeyMasked == upstreamA || item.ApiKeyMasked == upstreamB {
			t.Errorf("bucket %q exposes the upstream credential as ApiKeyMasked", key)
		}
		if item.KeyName == upstreamA || item.KeyName == upstreamB {
			t.Errorf("bucket %q exposes the upstream credential as KeyName", key)
		}
	}
}

// The account dimension states the account's name and its provider. One
// account serving two models shows both models, each in its own row.
func TestUsageStats_ByAccountKeepsBothModelsOfOneAccount(t *testing.T) {
	_, repo := setupStatsEnv(t)

	const upstream = "sk-upstream-aaaaaaaaaaaa-bbbb"
	const clientKey = "sk-8b71f86e0a1f2fb5-nhz496-cfa1c800"
	masked := handlerutil.MaskAPIKey(clientKey)

	seedLedgerRow(t, repo, upstream, masked, "gpt-5.5", "conn-1", 10, 5)
	seedLedgerRow(t, repo, upstream, masked, "claude-3-5-sonnet", "conn-1", 20, 6)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/usage/stats?period=24h&views=provider,account", nil)
	HandleUsageStats(repo)(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
	}
	var resp UsageStatsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}

	if len(resp.ByAccount) != 2 {
		t.Fatalf("byAccount buckets = %d, want 2 (one per model): %+v", len(resp.ByAccount), resp.ByAccount)
	}
	models := map[string]bool{}
	for _, item := range resp.ByAccount {
		models[item.RawModel] = true
		if item.Provider != "openai" {
			t.Errorf("account %q provider = %q, want openai", item.RawModel, item.Provider)
		}
		if item.ConnectionID != "conn-1" {
			t.Errorf("account %q connectionId = %q, want conn-1", item.RawModel, item.ConnectionID)
		}
	}
	if !models["gpt-5.5"] || !models["claude-3-5-sonnet"] {
		t.Errorf("byAccount models = %v, want both gpt-5.5 and claude-3-5-sonnet", models)
	}
}
