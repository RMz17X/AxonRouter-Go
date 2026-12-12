package dashboard

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"axonrouter/proxy/internal/lebrel"
	"axonrouter/proxy/internal/models"
	"axonrouter/proxy/internal/providers"
)

// lebrelAccountJSON renders one session account the way the native lane
// stores it: only the counters and the session marker are read by the stats
// path.
func lebrelAccountJSON(email string, turnsUsed int, day string) string {
	return fmt.Sprintf(
		`{"email":%q,"password":"pw","cookies":{"__Secure-lebrel_identity.session_token":"tok"},"turnsUsed":%d,"day":%q}`,
		email, turnsUsed, day,
	)
}

// lebrelAccountRow builds one lebrel session account as its own connection
// row.
//
// The account is a row: the pool used to live in a single row, and the
// dashboard showed that row as "1 connection" for a pool of thirty-five
// accounts. One account, one row — the unit every other provider's accounts
// already used.
func lebrelAccountRow(id, email string, turnsUsed int, day string) *models.ProviderConnection {
	return &models.ProviderConnection{
		ID:       id,
		Provider: providers.LebrelID,
		AuthType: providers.AuthTypeSessions,
		IsActive: 1,
		Data: fmt.Sprintf(`{"providerSpecificData":{"lebrelAccounts":[%s]}}`,
			lebrelAccountJSON(email, turnsUsed, day)),
	}
}

// A native Lebrel connection is ONE session account, and the provider page
// must report every account as its own connection. The counters are read for
// the current UTC day, and nothing about an account's identity or session
// reaches the payload.
func TestProviderStatsLebrelCountsEachAccountRow(t *testing.T) {
	today := time.Now().UTC().Format("2006-01-02")
	yesterday := time.Now().UTC().AddDate(0, 0, -1).Format("2006-01-02")

	rows := []*models.ProviderConnection{
		lebrelAccountRow("lebrel-a", "a@example.com", 0, today),      // 20 left
		lebrelAccountRow("lebrel-b", "b@example.com", 19, today),     // 1 left
		lebrelAccountRow("lebrel-c", "c@example.com", 20, today),     // exhausted
		lebrelAccountRow("lebrel-d", "d@example.com", 20, yesterday), // counter rolled: 20 left
	}

	stats := computeProviderSummaryStats(rows)
	byAuth := stats[providers.LebrelID]
	if byAuth == nil {
		t.Fatalf("no stats for %q", providers.LebrelID)
	}
	// The bucket is the taxonomy's kind, never the legacy "apikey" spelling.
	stat := byAuth[providers.AuthTypeSessions]
	if stat == nil {
		t.Fatalf("no sessions stat: %+v", byAuth)
	}
	if _, legacy := byAuth[providers.AuthTypeAPIKey]; legacy {
		t.Errorf("the lebrel accounts landed in the apikey bucket: %+v", byAuth)
	}

	if stat.Total != 4 {
		t.Errorf("total = %d, want 4 (one per account row)", stat.Total)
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

// An account without a session cookie cannot spend the free allowance: it
// never enters the rotation, so it must not be counted as an account either.
func TestProviderStatsLebrelSkipsSessionlessAccounts(t *testing.T) {
	today := time.Now().UTC().Format("2006-01-02")
	rows := []*models.ProviderConnection{
		lebrelAccountRow("lebrel-a", "a@example.com", 0, today),
		{
			ID:       "lebrel-b",
			Provider: providers.LebrelID,
			AuthType: providers.AuthTypeSessions,
			IsActive: 1,
			Data:     `{"providerSpecificData":{"lebrelAccounts":[{"email":"b@example.com","apiKey":"leb_live_only"}]}}`,
		},
	}

	stat := computeProviderSummaryStats(rows)[providers.LebrelID][providers.AuthTypeSessions]
	if stat == nil {
		t.Fatal("no lebrel stat")
	}
	if stat.Total != 1 {
		t.Errorf("total = %d, want 1 (the sessionless account never enters the rotation)", stat.Total)
	}
	if stat.Connected != 1 {
		t.Errorf("connected = %d, want 1", stat.Connected)
	}
}

// A lebrel row that carries an apiKey and nothing else cannot serve a
// request: it must not add a phantom account to the provider's totals. A
// bridge row (a base URL) still counts as the one connection it is.
func TestProviderStatsLebrelIgnoresStaleRows(t *testing.T) {
	today := time.Now().UTC().Format("2006-01-02")
	account := lebrelAccountRow("lebrel-a", "a@example.com", 0, today)
	stale := &models.ProviderConnection{
		ID:       "conn-lebrel-stale",
		Provider: providers.LebrelID,
		AuthType: providers.AuthTypeSessions,
		IsActive: 1,
		Data:     `{"apiKey":"leb_live_old"}`,
	}
	bridge := &models.ProviderConnection{
		ID:       "conn-lebrel-bridge",
		Provider: providers.LebrelID,
		AuthType: providers.AuthTypeSessions,
		IsActive: 1,
		Data:     `{"baseUrl":"http://127.0.0.1:8897","apiKey":"bridge-key"}`,
	}
	other := &models.ProviderConnection{
		ID:       "conn-deepseek",
		Provider: "deepseek",
		AuthType: providers.AuthTypeAPIKey,
		IsActive: 1,
		Data:     `{}`,
	}

	stats := computeProviderSummaryStats([]*models.ProviderConnection{account, stale, bridge, other})

	lebrel := stats[providers.LebrelID][providers.AuthTypeSessions]
	if lebrel == nil {
		t.Fatal("no lebrel stat")
	}
	// 1 account row + 1 bridge connection; the apiKey-only row contributes 0.
	if lebrel.Total != 2 {
		t.Errorf("lebrel total = %d, want 2 (one account + one bridge)", lebrel.Total)
	}
	if lebrel.Connected != 2 {
		t.Errorf("lebrel connected = %d, want 2", lebrel.Connected)
	}

	// Another provider's stats are untouched by the lebrel special case.
	ds := stats["deepseek"][providers.AuthTypeAPIKey]
	if ds == nil {
		t.Fatal("no deepseek stat")
	}
	if ds.Total != 1 || ds.Connected != 1 {
		t.Errorf("deepseek stats = %+v, want one connected connection", ds)
	}
}

// An inactive account row takes that account offline, which reads as a
// disabled account rather than a phantom "one disabled connection".
func TestProviderStatsLebrelInactiveRowIsDisabled(t *testing.T) {
	today := time.Now().UTC().Format("2006-01-02")
	row := lebrelAccountRow("lebrel-a", "a@example.com", 0, today)
	row.IsActive = 0

	stat := computeProviderSummaryStats([]*models.ProviderConnection{row})[providers.LebrelID][providers.AuthTypeSessions]
	if stat == nil {
		t.Fatal("no lebrel stat")
	}
	if stat.Total != 1 || stat.Connected != 0 {
		t.Errorf("stat = %+v, want 1 total and 0 connected", stat)
	}
	if stat.States["disabled"] != 1 {
		t.Errorf("states = %v, want 1 disabled", stat.States)
	}
	if !stat.AllDisabled {
		t.Error("allDisabled = false, want true for an off account")
	}
}

// lebrelStatsConn builds a native lebrel connection whose row carries the
// given account.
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
		AuthType: providers.AuthTypeSessions,
		IsActive: 1,
		Data:     string(payload),
	}
}

// A dead lebrel account is not a connected connection.
//
// The row IS the account, so counting a dead account as connected tells the
// operator an account that answers nothing is a working one.
func TestLebrelDeadAccountIsNotCountedAsConnected(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	dead := lebrel.Account{
		Email:   "a@example.com",
		Cookies: map[string]string{lebrel.SessionCookieName: "stale"},
		DeadAt:  lebrel.SessionMarker(now),
	}
	conn := lebrelStatsConn([]lebrel.Account{dead})

	stats := computeProviderSummaryStats([]*models.ProviderConnection{conn})
	stat := stats["lebrel"][providers.AuthTypeSessions]
	if stat == nil {
		t.Fatal("the lebrel provider has no stat")
	}
	if stat.Connected != 0 {
		t.Errorf("Connected = %d, want 0 — a dead account is not connected", stat.Connected)
	}
	if stat.Error != 1 {
		t.Errorf("Error = %d, want 1 — a dead account is an error", stat.Error)
	}
}

// A working account is connected.
//
// The rule is about the account that cannot serve, not about the pool having
// one bad apple in it.
func TestLebrelWorkingAccountIsConnected(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	dead := lebrel.Account{
		Email:   "dead@example.com",
		Cookies: map[string]string{lebrel.SessionCookieName: "stale"},
		DeadAt:  lebrel.SessionMarker(now),
	}
	live := lebrel.Account{
		Email:   "live@example.com",
		Cookies: map[string]string{lebrel.SessionCookieName: "good"},
	}
	rows := []*models.ProviderConnection{
		lebrelStatsConn([]lebrel.Account{dead}),
		lebrelStatsConn([]lebrel.Account{live}),
	}
	rows[0].ID = "lebrel-dead"
	rows[1].ID = "lebrel-live"

	stats := computeProviderSummaryStats(rows)
	stat := stats["lebrel"][providers.AuthTypeSessions]
	if stat == nil {
		t.Fatal("the lebrel provider has no stat")
	}
	if stat.Connected != 1 {
		t.Errorf("Connected = %d, want 1 — the pool still has a working account", stat.Connected)
	}
}

// The counts the dashboard reads are counts: no account, no email, no
// cookie.
func TestLebrelRowStatsAreCountsOnly(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	dead := lebrel.Account{
		Email:   "dead@example.com",
		Cookies: map[string]string{lebrel.SessionCookieName: "secret-cookie"},
		DeadAt:  lebrel.SessionMarker(now),
	}
	live := lebrel.Account{
		Email:   "live@example.com",
		Cookies: map[string]string{lebrel.SessionCookieName: "another-secret"},
	}
	stats := lebrelRowStats(lebrelStatsConn([]lebrel.Account{dead}), now)
	if stats.Total != 1 {
		t.Errorf("Total = %d, want 1", stats.Total)
	}
	if stats.Dead != 1 {
		t.Errorf("Dead = %d, want 1", stats.Dead)
	}
	stats = lebrelRowStats(lebrelStatsConn([]lebrel.Account{live}), now)
	if stats.Total != 1 {
		t.Errorf("Total = %d, want 1", stats.Total)
	}
	if stats.Connected != 1 {
		t.Errorf("Connected = %d, want 1", stats.Connected)
	}
}
