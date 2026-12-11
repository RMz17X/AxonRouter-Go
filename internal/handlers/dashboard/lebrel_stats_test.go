package dashboard

import (
	"axonrouter/proxy/internal/lebrel"
	"axonrouter/proxy/internal/models"
	"axonrouter/proxy/internal/providers"
	json "encoding/json/v2"
	"fmt"
	"strings"
	"testing"
	"time"
)

// lebrelAccountJSON renders one pool account the way the native lane stores it:
// only the counters and the session marker are read by the stats path.
func lebrelAccountJSON(email string, turnsUsed int, day string) string {
	return fmt.Sprintf(
		`{"email":%q,"password":"pw","cookies":{"__Secure-lebrel_identity.session_token":"tok"},"turnsUsed":%d,"day":%q}`,
		email, turnsUsed, day,
	)
}

// A native Lebrel connection is a POOL: the provider page must report the
// accounts it holds, not the single connection row. The counters are read for
// the current UTC day, and nothing about an account's identity or session
// reaches the payload.
func TestProviderStatsLebrelPoolCountsAccounts(t *testing.T) {
	today := time.Now().UTC().Format("2006-01-02")
	yesterday := time.Now().UTC().AddDate(0, 0, -1).Format("2006-01-02")

	accounts := strings.Join([]string{
		lebrelAccountJSON("a@example.com", 0, today),      // 20 left
		lebrelAccountJSON("b@example.com", 19, today),     // 1 left
		lebrelAccountJSON("c@example.com", 20, today),     // exhausted
		lebrelAccountJSON("d@example.com", 20, yesterday), // counter rolled: 20 left
	}, ",")
	pool := &models.ProviderConnection{
		ID:       "conn-lebrel-native",
		Provider: providers.LebrelID,
		AuthType: "apikey",
		IsActive: 1,
		Data:     fmt.Sprintf(`{"providerSpecificData":{"lebrelAccounts":[%s]}}`, accounts),
	}

	stats := computeProviderSummaryStats([]*models.ProviderConnection{pool})
	byAuth := stats[providers.LebrelID]
	if byAuth == nil {
		t.Fatalf("no stats for %q", providers.LebrelID)
	}
	stat := byAuth["apikey"]
	if stat == nil {
		t.Fatalf("no apikey stat: %+v", byAuth)
	}

	if stat.Total != 4 {
		t.Errorf("total = %d, want 4 (one per account)", stat.Total)
	}
	if stat.Connected != 3 {
		t.Errorf("connected = %d, want 3 (the rolled day restores the allowance)", stat.Connected)
	}
	if stat.Exhausted != 1 {
		t.Errorf("exhausted = %d, want 1", stat.Exhausted)
	}
	if stat.States["active"] != 3 || stat.States["error"] != 1 {
		t.Errorf("states = %v, want active 3 / error 1", stat.States)
	}

	// No account identity or session cookie may reach the payload.
	encoded, err := json.Marshal(stats)
	if err != nil {
		t.Fatalf("marshal stats: %v", err)
	}
	for _, secret := range []string{"a@example.com", "session_token", "cookies", "password", "tok"} {
		if strings.Contains(string(encoded), secret) {
			t.Errorf("stats payload leaks %q: %s", secret, encoded)
		}
	}
}

// An account without a session cookie cannot spend the free allowance: the
// pool never admits it, so it must not be counted as an account either.
func TestProviderStatsLebrelPoolSkipsSessionlessAccounts(t *testing.T) {
	today := time.Now().UTC().Format("2006-01-02")
	accounts := strings.Join([]string{
		lebrelAccountJSON("a@example.com", 0, today),
		`{"email":"b@example.com","apiKey":"leb_live_only"}`,
	}, ",")
	pool := &models.ProviderConnection{
		ID:       "conn-lebrel-native",
		Provider: providers.LebrelID,
		AuthType: "apikey",
		IsActive: 1,
		Data:     fmt.Sprintf(`{"providerSpecificData":{"lebrelAccounts":[%s]}}`, accounts),
	}

	stat := computeProviderSummaryStats([]*models.ProviderConnection{pool})[providers.LebrelID]["apikey"]
	if stat == nil {
		t.Fatal("no lebrel stat")
	}
	if stat.Total != 1 {
		t.Errorf("total = %d, want 1 (the sessionless account never enters the pool)", stat.Total)
	}
	if stat.Connected != 1 {
		t.Errorf("connected = %d, want 1", stat.Connected)
	}
}

// A stale lebrel row that carries an apiKey and nothing else cannot serve a
// request: it must not add a phantom account to the provider's totals. A
// bridge row (a base URL) still counts as the one connection it is.
func TestProviderStatsLebrelIgnoresStaleRows(t *testing.T) {
	pool := &models.ProviderConnection{
		ID:       "conn-lebrel-native",
		Provider: providers.LebrelID,
		AuthType: "apikey",
		IsActive: 1,
		Data: fmt.Sprintf(`{"providerSpecificData":{"lebrelAccounts":[%s]}}`,
			lebrelAccountJSON("a@example.com", 0, time.Now().UTC().Format("2006-01-02"))),
	}
	stale := &models.ProviderConnection{
		ID:       "conn-lebrel-stale",
		Provider: providers.LebrelID,
		AuthType: "apikey",
		IsActive: 1,
		Data:     `{"apiKey":"leb_live_old"}`,
	}
	bridge := &models.ProviderConnection{
		ID:       "conn-lebrel-bridge",
		Provider: providers.LebrelID,
		AuthType: "apikey",
		IsActive: 1,
		Data:     `{"baseUrl":"http://127.0.0.1:8897","apiKey":"bridge-key"}`,
	}
	other := &models.ProviderConnection{
		ID:       "conn-deepseek",
		Provider: "deepseek",
		AuthType: "apikey",
		IsActive: 1,
		Data:     `{}`,
	}

	stats := computeProviderSummaryStats([]*models.ProviderConnection{pool, stale, bridge, other})

	lebrel := stats[providers.LebrelID]["apikey"]
	if lebrel == nil {
		t.Fatal("no lebrel stat")
	}
	// 1 pool account + 1 bridge connection; the apiKey-only row contributes 0.
	if lebrel.Total != 2 {
		t.Errorf("lebrel total = %d, want 2 (one account + one bridge)", lebrel.Total)
	}
	if lebrel.Connected != 2 {
		t.Errorf("lebrel connected = %d, want 2", lebrel.Connected)
	}

	// Another provider's stats are untouched by the lebrel special case.
	ds := stats["deepseek"]["apikey"]
	if ds == nil {
		t.Fatal("no deepseek stat")
	}
	if ds.Total != 1 || ds.Connected != 1 {
		t.Errorf("deepseek stats = %+v, want one connected connection", ds)
	}
}

// An inactive pool connection takes its whole pool offline, which reads as
// disabled accounts rather than a phantom "one disabled connection".
func TestProviderStatsLebrelInactivePoolIsDisabled(t *testing.T) {
	today := time.Now().UTC().Format("2006-01-02")
	pool := &models.ProviderConnection{
		ID:       "conn-lebrel-off",
		Provider: providers.LebrelID,
		AuthType: "apikey",
		IsActive: 0,
		Data: fmt.Sprintf(`{"providerSpecificData":{"lebrelAccounts":[%s,%s]}}`,
			lebrelAccountJSON("a@example.com", 0, today),
			lebrelAccountJSON("b@example.com", 0, today)),
	}

	stat := computeProviderSummaryStats([]*models.ProviderConnection{pool})[providers.LebrelID]["apikey"]
	if stat == nil {
		t.Fatal("no lebrel stat")
	}
	if stat.Total != 2 || stat.Connected != 0 {
		t.Errorf("stat = %+v, want 2 total and 0 connected", stat)
	}
	if stat.States["disabled"] != 2 {
		t.Errorf("states = %v, want 2 disabled", stat.States)
	}
	if !stat.AllDisabled {
		t.Error("allDisabled = false, want true for an off pool")
	}
}

// lebrelStatsConn builds a native lebrel connection whose pool carries the
// given accounts.
func lebrelStatsConn(accounts []lebrel.Account) *models.ProviderConnection {
	entries := make([]any, 0, len(accounts))
	for _, account := range accounts {
		entry := map[string]any{
			"email": account.Email,
			"cookies": map[string]any{
				lebrel.SessionCookieName: account.SessionCookie(),
			},
		}
		if account.DeadAt != "" {
			entry[lebrel.DeadAtField] = account.DeadAt
		}
		if account.SessionUpdatedAt != "" {
			entry[lebrel.SessionUpdatedAtField] = account.SessionUpdatedAt
		}
		entries = append(entries, entry)
	}
	payload, err := json.Marshal(map[string]any{
		"providerSpecificData": map[string]any{
			"lebrelAccounts": entries,
		},
	})
	if err != nil {
		panic(err)
	}
	return &models.ProviderConnection{
		ID:       "lebrel-stats",
		Provider: "lebrel",
		AuthType: "apikey",
		IsActive: 1,
		Data:     string(payload),
	}
}

// A native lebrel pool whose accounts are all dead is not a connected
// connection.
//
// The rows are the accounts, so counting a pool of dead accounts as
// connected tells the operator a pool that answers nothing is a working
// pool.
func TestLebrelDeadPoolIsNotCountedAsConnected(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	dead := lebrel.Account{
		Email:   "a@example.com",
		Cookies: map[string]string{lebrel.SessionCookieName: "stale"},
		DeadAt:  lebrel.SessionMarker(now),
	}
	conn := lebrelStatsConn([]lebrel.Account{dead})

	stats := computeProviderSummaryStats([]*models.ProviderConnection{conn})
	stat := stats["lebrel"]["apikey"]
	if stat == nil {
		t.Fatal("the lebrel provider has no stat")
	}
	if stat.Connected != 0 {
		t.Errorf("Connected = %d, want 0 — a dead pool is not connected", stat.Connected)
	}
	if stat.Error != 1 {
		t.Errorf("Error = %d, want 1 — a dead pool is an error", stat.Error)
	}
}

// A pool with a working account is still connected.
//
// The rule is about the accounts that cannot serve, not about the pool
// having one bad apple in it.
func TestLebrelPoolWithAWorkingAccountIsConnected(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	accounts := []lebrel.Account{
		{
			Email:   "dead@example.com",
			Cookies: map[string]string{lebrel.SessionCookieName: "stale"},
			DeadAt:  lebrel.SessionMarker(now),
		},
		{
			Email:   "live@example.com",
			Cookies: map[string]string{lebrel.SessionCookieName: "good"},
		},
	}
	conn := lebrelStatsConn(accounts)

	stats := computeProviderSummaryStats([]*models.ProviderConnection{conn})
	stat := stats["lebrel"]["apikey"]
	if stat == nil {
		t.Fatal("the lebrel provider has no stat")
	}
	if stat.Connected != 1 {
		t.Errorf("Connected = %d, want 1 — the pool still has a working account", stat.Connected)
	}
}

// The counts the dashboard reads are counts: no account, no email, no
// cookie.
func TestLebrelPoolStatsAreCountsOnly(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	accounts := []lebrel.Account{
		{
			Email:   "dead@example.com",
			Cookies: map[string]string{lebrel.SessionCookieName: "secret-cookie"},
			DeadAt:  lebrel.SessionMarker(now),
		},
		{
			Email:   "live@example.com",
			Cookies: map[string]string{lebrel.SessionCookieName: "another-secret"},
		},
	}
	stats := lebrelPoolStats(lebrelStatsConn(accounts), now)
	if stats.Total != 2 {
		t.Errorf("Total = %d, want 2", stats.Total)
	}
	if stats.Dead != 1 {
		t.Errorf("Dead = %d, want 1", stats.Dead)
	}
	if stats.Connected != 1 {
		t.Errorf("Connected = %d, want 1", stats.Connected)
	}
}
