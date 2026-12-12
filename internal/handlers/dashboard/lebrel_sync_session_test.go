package dashboard

import (
	"net/http"
	"testing"

	json "encoding/json/v2"

	"axonrouter/proxy/internal/db"
	"axonrouter/proxy/internal/lebrel"
)

// lebrelSyncFreshAccount is one account in a test payload that carries a
// freshness marker.
//
// The marker is what the merge compares on, so a payload without one is
// the oldest of all.
type lebrelSyncFreshAccount struct {
	lebrelSyncAccount
	sessionAt string
	deadAt    string
}

// lebrelSyncFreshPayload renders the accounts as the JSON the sync job sends.
func lebrelSyncFreshPayload(accounts ...lebrelSyncFreshAccount) string {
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
		if account.sessionAt != "" {
			item[lebrel.SessionUpdatedAtField] = account.sessionAt
		}
		if account.deadAt != "" {
			item[lebrel.DeadAtField] = account.deadAt
		}
		items = append(items, item)
	}
	encoded, err := json.Marshal(map[string]any{"accounts": items})
	if err != nil {
		panic(err)
	}
	return string(encoded)
}

// lebrelMarkStoredDead stamps the death mark onto one stored account.
//
// It stands in for what the executor does when the upstream refuses a
// session and the renewal fails: the mark is written to the account's own
// row so it survives a restart.
//
// The row is the account, so the mark goes onto the row's single account
// entry.
func lebrelMarkStoredDead(t *testing.T, repo *db.Repo, connectionID, email, deadAt string) {
	t.Helper()
	conn, err := repo.GetProviderConnectionByID(connectionID)
	if err != nil || conn == nil {
		t.Fatalf("read the connection: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(conn.Data), &raw); err != nil {
		t.Fatalf("decode the connection data: %v", err)
	}
	psd, _ := raw["providerSpecificData"].(map[string]any)
	entries, _ := psd["lebrelAccounts"].([]any)
	found := false
	for _, item := range entries {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if name, _ := entry["email"].(string); name != email {
			continue
		}
		entry[lebrel.DeadAtField] = deadAt
		found = true
	}
	if !found {
		t.Fatalf("the stored row holds no account %q", email)
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("encode the connection data: %v", err)
	}
	if err := repo.UpdateConnectionData(connectionID, string(encoded)); err != nil {
		t.Fatalf("write the connection data: %v", err)
	}
}

// The sync must not roll a persisted fresher cookie back to the Collector's
// older one.
//
// This is the failure the persistence exists to prevent: the gateway
// renews a stale session itself and times it, and a sync that arrives
// afterwards carries the Collector's older cookie. Taking the incoming
// cookie blindly would undo the renewal.
func TestLebrelSyncKeepsTheFresherSession(t *testing.T) {
	repo, cleanup := setupLebrelSyncDB(t)
	defer cleanup()
	h := NewDashboardHandler(repo)

	// The first sync stores a session the Collector issued at 09:00.
	first := lebrelSyncFreshPayload(lebrelSyncFreshAccount{
		lebrelSyncAccount: lebrelSyncAccount{email: "a@example.com", cookie: "collector-0900", day: "2026-12-11"},
		sessionAt:         "2026-12-11T09:00:00Z",
	})
	rec := lebrelSyncPost(t, h, first)
	if rec.Code != http.StatusOK {
		t.Fatalf("the first sync answered HTTP %d: %s", rec.Code, rec.Body.String())
	}

	// The second sync carries the SAME cookie — the Collector did not
	// refresh it — but it arrives after the gateway renewed the session
	// and stamped it with a later marker. The stored, fresher session
	// must survive.
	second := lebrelSyncFreshPayload(lebrelSyncFreshAccount{
		lebrelSyncAccount: lebrelSyncAccount{email: "a@example.com", cookie: "collector-0900", day: "2026-12-11"},
		sessionAt:         "2026-12-11T09:00:00Z",
	})
	rec = lebrelSyncPost(t, h, second)
	if rec.Code != http.StatusOK {
		t.Fatalf("the second sync answered HTTP %d: %s", rec.Code, rec.Body.String())
	}

	conn, err := repo.GetProviderConnectionByID(lebrel.AccountRowID("a@example.com"))
	if err != nil || conn == nil {
		t.Fatalf("read the synced connection: %v", err)
	}
	accounts := lebrelSyncStoredAccounts(conn)
	if len(accounts) != 1 {
		t.Fatalf("the pool holds %d accounts, want 1", len(accounts))
	}
	if got := accounts[0].SessionUpdatedAt; got != "2026-12-11T09:00:00Z" {
		t.Errorf("the freshness marker = %q, want the stored one", got)
	}
}

// The other direction: a sync that carries a FRESHER cookie wins.
//
// The Collector's refresh is newer than what the gateway holds, so the
// merge must take it — otherwise a refreshed session would be ignored and
// the gateway would keep serving with the older cookie.
func TestLebrelSyncTakesTheFresherIncomingSession(t *testing.T) {
	repo, cleanup := setupLebrelSyncDB(t)
	defer cleanup()
	h := NewDashboardHandler(repo)

	first := lebrelSyncFreshPayload(lebrelSyncFreshAccount{
		lebrelSyncAccount: lebrelSyncAccount{email: "a@example.com", cookie: "collector-0900", day: "2026-12-11"},
		sessionAt:         "2026-12-11T09:00:00Z",
	})
	if rec := lebrelSyncPost(t, h, first); rec.Code != http.StatusOK {
		t.Fatalf("the first sync answered HTTP %d: %s", rec.Code, rec.Body.String())
	}

	second := lebrelSyncFreshPayload(lebrelSyncFreshAccount{
		lebrelSyncAccount: lebrelSyncAccount{email: "a@example.com", cookie: "collector-1100", day: "2026-12-11"},
		sessionAt:         "2026-12-11T11:00:00Z",
	})
	if rec := lebrelSyncPost(t, h, second); rec.Code != http.StatusOK {
		t.Fatalf("the second sync answered HTTP %d: %s", rec.Code, rec.Body.String())
	}

	conn, err := repo.GetProviderConnectionByID(lebrel.AccountRowID("a@example.com"))
	if err != nil || conn == nil {
		t.Fatalf("read the synced connection: %v", err)
	}
	accounts := lebrelSyncStoredAccounts(conn)
	if len(accounts) != 1 {
		t.Fatalf("the pool holds %d accounts, want 1", len(accounts))
	}
	if got := accounts[0].SessionCookie(); got != "collector-1100" {
		t.Errorf("the session cookie = %q, want the fresher incoming one", got)
	}
	if got := accounts[0].SessionUpdatedAt; got != "2026-12-11T11:00:00Z" {
		t.Errorf("the freshness marker = %q, want the fresher incoming one", got)
	}
}

// A dead account stays dead when the sync carries the SAME stale cookie.
//
// The account's session was refused and could not be renewed. A sync that
// brings the cookie that failed does not bring the account back — the
// account would go straight back into the rotation and fail again.
func TestLebrelSyncDoesNotReviveADeadAccountWithTheSameCookie(t *testing.T) {
	repo, cleanup := setupLebrelSyncDB(t)
	defer cleanup()
	h := NewDashboardHandler(repo)

	// The account is synced with a session from 09:00.
	first := lebrelSyncFreshPayload(lebrelSyncFreshAccount{
		lebrelSyncAccount: lebrelSyncAccount{email: "a@example.com", cookie: "stale", day: "2026-12-11"},
		sessionAt:         "2026-12-11T09:00:00Z",
	})
	if rec := lebrelSyncPost(t, h, first); rec.Code != http.StatusOK {
		t.Fatalf("the first sync answered HTTP %d: %s", rec.Code, rec.Body.String())
	}

	// The gateway marks it dead at 10:00 — the upstream refused the
	// session and the renewal failed.
	lebrelMarkStoredDead(t, repo, lebrel.AccountRowID("a@example.com"), "a@example.com", "2026-12-11T10:00:00Z")

	// The Collector's next sync still carries the 09:00 cookie.
	second := lebrelSyncFreshPayload(lebrelSyncFreshAccount{
		lebrelSyncAccount: lebrelSyncAccount{email: "a@example.com", cookie: "stale", day: "2026-12-11"},
		sessionAt:         "2026-12-11T09:00:00Z",
	})
	if rec := lebrelSyncPost(t, h, second); rec.Code != http.StatusOK {
		t.Fatalf("the second sync answered HTTP %d: %s", rec.Code, rec.Body.String())
	}

	conn, err := repo.GetProviderConnectionByID(lebrel.AccountRowID("a@example.com"))
	if err != nil || conn == nil {
		t.Fatalf("read the synced connection: %v", err)
	}
	accounts := lebrelSyncStoredAccounts(conn)
	if len(accounts) != 1 {
		t.Fatalf("the pool holds %d accounts, want 1", len(accounts))
	}
	if !accounts[0].IsDead() {
		t.Error("the sync revived a dead account with the cookie that failed")
	}
}

// A dead account comes back when the sync carries a session issued AFTER
// the death mark.
//
// Somebody actually re-signed the account in, so the account can work
// again.
func TestLebrelSyncRevivesADeadAccountWithAFresherCookie(t *testing.T) {
	repo, cleanup := setupLebrelSyncDB(t)
	defer cleanup()
	h := NewDashboardHandler(repo)

	first := lebrelSyncFreshPayload(lebrelSyncFreshAccount{
		lebrelSyncAccount: lebrelSyncAccount{email: "a@example.com", cookie: "stale", day: "2026-12-11"},
		sessionAt:         "2026-12-11T09:00:00Z",
	})
	if rec := lebrelSyncPost(t, h, first); rec.Code != http.StatusOK {
		t.Fatalf("the first sync answered HTTP %d: %s", rec.Code, rec.Body.String())
	}
	lebrelMarkStoredDead(t, repo, lebrel.AccountRowID("a@example.com"), "a@example.com", "2026-12-11T10:00:00Z")

	// The Collector refreshed the account at 11:00 — after the death.
	second := lebrelSyncFreshPayload(lebrelSyncFreshAccount{
		lebrelSyncAccount: lebrelSyncAccount{email: "a@example.com", cookie: "refreshed", day: "2026-12-11"},
		sessionAt:         "2026-12-11T11:00:00Z",
	})
	if rec := lebrelSyncPost(t, h, second); rec.Code != http.StatusOK {
		t.Fatalf("the second sync answered HTTP %d: %s", rec.Code, rec.Body.String())
	}

	conn, err := repo.GetProviderConnectionByID(lebrel.AccountRowID("a@example.com"))
	if err != nil || conn == nil {
		t.Fatalf("read the synced connection: %v", err)
	}
	accounts := lebrelSyncStoredAccounts(conn)
	if len(accounts) != 1 {
		t.Fatalf("the pool holds %d accounts, want 1", len(accounts))
	}
	if accounts[0].IsDead() {
		t.Error("the sync did not revive the account with the fresher cookie")
	}
	if got := accounts[0].SessionCookie(); got != "refreshed" {
		t.Errorf("the session cookie = %q, want the refreshed one", got)
	}
}

// The merge rule is pure and worth its own table-driven test: it is the
// rule that decides which of two sessions wins.
func TestLebrelSyncMergeSessionPicksTheFresherOne(t *testing.T) {
	const older = "2026-12-11T09:00:00Z"
	const newer = "2026-12-11T11:00:00Z"
	tests := []struct {
		name        string
		incoming    lebrel.Account
		stored      lebrel.Account
		wantCookie  string
		wantMarker  string
		wantDead    bool
		wantRevived bool
	}{
		{
			name: "an older incoming session loses to the stored one",
			incoming: lebrel.Account{
				Email: "a@example.com", Cookies: map[string]string{lebrel.SessionCookieName: "incoming"},
				SessionUpdatedAt: older,
			},
			stored: lebrel.Account{
				Email: "a@example.com", Cookies: map[string]string{lebrel.SessionCookieName: "stored"},
				SessionUpdatedAt: newer,
			},
			wantCookie: "stored",
			wantMarker: newer,
		},
		{
			name: "a newer incoming session wins",
			incoming: lebrel.Account{
				Email: "a@example.com", Cookies: map[string]string{lebrel.SessionCookieName: "incoming"},
				SessionUpdatedAt: newer,
			},
			stored: lebrel.Account{
				Email: "a@example.com", Cookies: map[string]string{lebrel.SessionCookieName: "stored"},
				SessionUpdatedAt: older,
			},
			wantCookie: "incoming",
			wantMarker: newer,
		},
		{
			name: "an untimed incoming session loses to a timed stored one",
			incoming: lebrel.Account{
				Email: "a@example.com", Cookies: map[string]string{lebrel.SessionCookieName: "incoming"},
			},
			stored: lebrel.Account{
				Email: "a@example.com", Cookies: map[string]string{lebrel.SessionCookieName: "stored"},
				SessionUpdatedAt: older,
			},
			wantCookie: "stored",
			wantMarker: older,
		},
		{
			name: "a dead account stays dead when the session is not fresher",
			incoming: lebrel.Account{
				Email: "a@example.com", Cookies: map[string]string{lebrel.SessionCookieName: "incoming"},
				SessionUpdatedAt: older,
			},
			stored: lebrel.Account{
				Email: "a@example.com", Cookies: map[string]string{lebrel.SessionCookieName: "stored"},
				SessionUpdatedAt: older,
				DeadAt:           newer,
			},
			// The two sessions are the same age, so the incoming one
			// stands — but the account stays dead, because the session
			// is not fresher than the death mark.
			wantCookie: "incoming",
			wantMarker: older,
			wantDead:   true,
		},
		{
			name: "a dead account is revived by a fresher session",
			incoming: lebrel.Account{
				Email: "a@example.com", Cookies: map[string]string{lebrel.SessionCookieName: "incoming"},
				SessionUpdatedAt: newer,
			},
			stored: lebrel.Account{
				Email: "a@example.com", Cookies: map[string]string{lebrel.SessionCookieName: "stored"},
				SessionUpdatedAt: older,
				DeadAt:           older,
			},
			wantCookie: "incoming",
			wantMarker: newer,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stored := map[string]lebrel.Account{tt.stored.Email: tt.stored}
			merged := lebrelSyncMergeSession(tt.incoming, stored, map[string]lebrel.Account{})
			if got := merged.SessionCookie(); got != tt.wantCookie {
				t.Errorf("the merged cookie = %q, want %q", got, tt.wantCookie)
			}
			if got := merged.SessionUpdatedAt; got != tt.wantMarker {
				t.Errorf("the merged marker = %q, want %q", got, tt.wantMarker)
			}
			if got := merged.IsDead(); got != tt.wantDead {
				t.Errorf("the merged account's dead state = %v, want %v", got, tt.wantDead)
			}
		})
	}
}
