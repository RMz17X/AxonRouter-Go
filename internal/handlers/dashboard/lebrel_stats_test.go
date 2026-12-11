package dashboard

import (
	"testing"
	"time"

	json "encoding/json/v2"

	"axonrouter/proxy/internal/lebrel"
	"axonrouter/proxy/internal/models"
)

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
		Email:    "a@example.com",
		Cookies:  map[string]string{lebrel.SessionCookieName: "stale"},
		DeadAt:   lebrel.SessionMarker(now),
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
			Email:    "dead@example.com",
			Cookies:  map[string]string{lebrel.SessionCookieName: "stale"},
			DeadAt:   lebrel.SessionMarker(now),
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
			Email:    "dead@example.com",
			Cookies:  map[string]string{lebrel.SessionCookieName: "secret-cookie"},
			DeadAt:   lebrel.SessionMarker(now),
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
