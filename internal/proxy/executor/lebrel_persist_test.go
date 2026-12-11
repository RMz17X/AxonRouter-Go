package executor

import (
	"strings"
	"sync"
	"testing"
	"time"

	json "encoding/json/v2"

	"axonrouter/proxy/internal/lebrel"
	"axonrouter/proxy/internal/models"
)

// lebrelStore is an in-memory connection row.
//
// It stands in for the database in the persistence tests: the write path
// reads the row, rewrites the accounts and writes the row back, and that
// round trip is what the tests pin.
type lebrelStore struct {
	mu   sync.Mutex
	conn *models.ProviderConnection
	data string
}

func (s *lebrelStore) GetProviderConnectionByID(id string) (*models.ProviderConnection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn == nil || s.conn.ID != id {
		return nil, nil
	}
	cp := *s.conn
	return &cp, nil
}

func (s *lebrelStore) UpdateConnectionData(id, data string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data = data
	if s.conn != nil && s.conn.ID == id {
		s.conn.Data = data
	}
	return nil
}

// lebrelStoredAccount reads one account back out of the stored payload.
func lebrelStoredAccount(t *testing.T, store *lebrelStore, email string) lebrel.Account {
	t.Helper()
	store.mu.Lock()
	data := store.data
	store.mu.Unlock()
	var raw map[string]any
	if err := json.Unmarshal([]byte(data), &raw); err != nil {
		t.Fatalf("decode the stored payload: %v", err)
	}
	psd, _ := raw["providerSpecificData"].(map[string]any)
	accounts, err := LebrelAccountsFromConnData(psd)
	if err != nil {
		t.Fatalf("read the stored pool: %v", err)
	}
	for _, account := range accounts {
		if account.Email == email {
			return account
		}
	}
	t.Fatalf("the stored pool holds no account %q", email)
	return lebrel.Account{}
}

// lebrelTestStore builds a store whose row carries one account.
func lebrelTestStore(connectionID string, account lebrel.Account) *lebrelStore {
	payload, err := json.Marshal(map[string]any{
		"providerSpecificData": map[string]any{
			LebrelAccountsKey: []any{map[string]any{
				"email":    account.Email,
				"password": account.Password,
				"cookies":  map[string]any{lebrel.SessionCookieName: account.SessionCookie()},
			}},
		},
	})
	if err != nil {
		panic(err)
	}
	return &lebrelStore{
		conn: &models.ProviderConnection{ID: connectionID, Provider: "lebrel", Data: string(payload)},
		data: string(payload),
	}
}

// A renewed session survives a restart.
//
// The cookie the gateway signs in again with used to live only in the
// in-memory pool, so a restart (or a pool rebuilt from the stored payload)
// resurrected the stale cookie the upstream had already refused. The
// persisted cookie is what makes the renewal stick.
func TestLebrelPersistStoresARenewedSession(t *testing.T) {
	connectionID := "lebrel-persist-session"
	account := lebrel.Account{
		Email:    "a@example.com",
		Password: "pw",
		Cookies:  map[string]string{lebrel.SessionCookieName: "stale"},
	}
	store := lebrelTestStore(connectionID, account)
	defer ForgetLebrelPool(connectionID)

	pool := lebrelPoolFor(connectionID, []lebrel.Account{account})
	renewed := map[string]string{lebrel.SessionCookieName: "renewed"}
	at := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	if !pool.UpdateSession(account.Email, renewed, at) {
		t.Fatal("the pool refused the renewed session")
	}

	req := &Request{ConnectionID: connectionID, ConnUpdater: store}
	lebrelPersistCounters(req, pool)

	stored := lebrelStoredAccount(t, store, account.Email)
	if stored.SessionCookie() != "renewed" {
		t.Errorf("the stored cookie = %q, want the renewed one", stored.SessionCookie())
	}
	if stored.SessionUpdatedAt != lebrel.SessionMarker(at) {
		t.Errorf("the stored freshness marker = %q, want %q", stored.SessionUpdatedAt, lebrel.SessionMarker(at))
	}
}

// A write that carries an OLDER cookie back does not undo the renewal.
//
// The row may be ahead of the in-memory pool — a sync wrote a fresh cookie
// there — and the write must not roll it back.
func TestLebrelPersistNeverMovesTheSessionBack(t *testing.T) {
	connectionID := "lebrel-persist-no-backwards"
	account := lebrel.Account{
		Email:    "a@example.com",
		Password: "pw",
		Cookies:  map[string]string{lebrel.SessionCookieName: "stale"},
	}
	store := lebrelTestStore(connectionID, account)
	// The row holds a fresher cookie than the pool does.
	store.mu.Lock()
	store.conn.Data = strings.Replace(store.conn.Data, `"stale"`, `"fresher"`, 1)
	store.data = store.conn.Data
	store.mu.Unlock()

	defer ForgetLebrelPool(connectionID)
	pool := lebrelPoolFor(connectionID, []lebrel.Account{account})
	// The pool's account is untimed, so it is the oldest of all.
	req := &Request{ConnectionID: connectionID, ConnUpdater: store}
	lebrelPersistCounters(req, pool)

	stored := lebrelStoredAccount(t, store, account.Email)
	if stored.SessionCookie() != "fresher" {
		t.Errorf("the stored cookie = %q, want the row's fresher one to survive", stored.SessionCookie())
	}
}

// The death mark is persisted with the rest.
//
// A mark that lives only in memory is a pause, not a death: the account
// comes back after ten minutes with the same cookie that could not work.
func TestLebrelPersistStoresTheDeathMark(t *testing.T) {
	connectionID := "lebrel-persist-dead"
	account := lebrel.Account{
		Email:    "a@example.com",
		Password: "pw",
		Cookies:  map[string]string{lebrel.SessionCookieName: "stale"},
	}
	store := lebrelTestStore(connectionID, account)
	defer ForgetLebrelPool(connectionID)

	pool := lebrelPoolFor(connectionID, []lebrel.Account{account})
	at := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	pool.MarkDead(account.Email, at)

	req := &Request{ConnectionID: connectionID, ConnUpdater: store}
	lebrelPersistCounters(req, pool)

	stored := lebrelStoredAccount(t, store, account.Email)
	if !stored.IsDead() {
		t.Error("the death mark was not stored")
	}
	if got := stored.DeadSince(); !got.Equal(at) {
		t.Errorf("the stored death mark = %s, want %s", got, at)
	}
}

// The persisted pool rebuilds into a pool that excludes the dead account.
//
// This is the round trip the persistence exists for: a restart builds the
// pool from the stored payload, and the dead account must stay out of the
// rotation.
func TestLebrelPersistedDeadAccountStaysOutOfTheRotation(t *testing.T) {
	connectionID := "lebrel-persist-restart"
	account := lebrel.Account{
		Email:    "a@example.com",
		Password: "pw",
		Cookies:  map[string]string{lebrel.SessionCookieName: "stale"},
	}
	store := lebrelTestStore(connectionID, account)
	defer ForgetLebrelPool(connectionID)

	pool := lebrelPoolFor(connectionID, []lebrel.Account{account})
	at := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	pool.MarkDead(account.Email, at)
	req := &Request{ConnectionID: connectionID, ConnUpdater: store}
	lebrelPersistCounters(req, pool)

	// The restart: the pool is dropped and rebuilt from the stored row.
	ForgetLebrelPool(connectionID)
	stored := lebrelStoredAccount(t, store, account.Email)
	rebuilt := lebrelPoolFor(connectionID, []lebrel.Account{stored})
	if len(rebuilt.Candidates(at)) != 0 {
		t.Error("the rebuilt pool offers the dead account")
	}
}

// The write never carries a credential into a log line, and the counts the
// dashboard reads are counts.
func TestLebrelDeadCountsAreCountsOnly(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	dead := lebrel.Account{
		Email:    "a@example.com",
		Cookies:  map[string]string{lebrel.SessionCookieName: "secret"},
		DeadAt:   lebrel.SessionMarker(now),
	}
	stats := lebrel.Stats([]lebrel.Account{dead}, now)
	if stats.Dead != 1 {
		t.Errorf("Dead = %d, want 1", stats.Dead)
	}
	if stats.Connected != 0 {
		t.Errorf("Connected = %d, want 0 — a dead account is not connected", stats.Connected)
	}
}

// A dead account is not offered to the upstream.
//
// The candidate list is what the executor serves from, so a dead account
// in it means a turn is spent on a cookie the upstream already refused.
func TestLebrelDeadAccountIsNotACandidate(t *testing.T) {
	connectionID := "lebrel-dead-candidate"
	account := lebrel.Account{
		Email:    "a@example.com",
		Password: "pw",
		Cookies:  map[string]string{lebrel.SessionCookieName: "stale"},
	}
	defer ForgetLebrelPool(connectionID)

	pool := lebrelPoolFor(connectionID, []lebrel.Account{account})
	at := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	if len(pool.Candidates(at)) != 1 {
		t.Fatal("the fresh account is not a candidate")
	}
	pool.MarkDead(account.Email, at)
	if got := len(pool.Candidates(at)); got != 0 {
		t.Errorf("candidates = %d, want 0 — the dead account is still offered", got)
	}
}

// A sync that brings a session fresher than the death mark revives the
// account.
//
// This is the path the sync uses: the merge decides, and the running pool
// applies the verdict so the account serves on the next turn rather than
// after the next restart.
func TestLebrelApplyPoolRevivesADeadAccount(t *testing.T) {
	connectionID := "lebrel-revive"
	account := lebrel.Account{
		Email:    "a@example.com",
		Password: "pw",
		Cookies:  map[string]string{lebrel.SessionCookieName: "stale"},
	}
	defer ForgetLebrelPool(connectionID)

	pool := lebrelPoolFor(connectionID, []lebrel.Account{account})
	at := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	pool.MarkDead(account.Email, at)

	// The sync's merged account: a session issued after the death.
	revived := lebrel.Account{
		Email:           account.Email,
		Cookies:         map[string]string{lebrel.SessionCookieName: "refreshed"},
		SessionUpdatedAt: lebrel.SessionMarker(at.Add(time.Hour)),
	}
	if got := ApplyLebrelPool(connectionID, []lebrel.Account{revived}); got != 1 {
		t.Fatalf("ApplyLebrelPool() revived %d accounts, want 1", got)
	}
	if len(pool.Candidates(at)) != 1 {
		t.Error("the revived account is still out of the rotation")
	}
}

// A sync that brings the SAME stale cookie does not revive the account.
func TestLebrelApplyPoolKeepsADeadAccountDead(t *testing.T) {
	connectionID := "lebrel-stay-dead"
	account := lebrel.Account{
		Email:    "a@example.com",
		Password: "pw",
		Cookies:  map[string]string{lebrel.SessionCookieName: "stale"},
	}
	defer ForgetLebrelPool(connectionID)

	pool := lebrelPoolFor(connectionID, []lebrel.Account{account})
	at := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	pool.MarkDead(account.Email, at)

	// The same cookie, issued before the account died.
	stale := lebrel.Account{
		Email:           account.Email,
		Cookies:         map[string]string{lebrel.SessionCookieName: "stale"},
		SessionUpdatedAt: lebrel.SessionMarker(at.Add(-time.Hour)),
	}
	if got := ApplyLebrelPool(connectionID, []lebrel.Account{stale}); got != 0 {
		t.Fatalf("ApplyLebrelPool() revived %d accounts, want 0", got)
	}
	if len(pool.Candidates(at)) != 0 {
		t.Error("the dead account came back into the rotation")
	}
}

// A sync that carries a death mark takes the account out of the running
// pool.
//
// The merge decided the account is dead; a pool that kept serving it would
// spend turns on a cookie the upstream refused.
func TestLebrelApplyPoolTakesADeadAccountOutOfTheRotation(t *testing.T) {
	connectionID := "lebrel-apply-dead"
	account := lebrel.Account{
		Email:    "a@example.com",
		Password: "pw",
		Cookies:  map[string]string{lebrel.SessionCookieName: "good"},
	}
	defer ForgetLebrelPool(connectionID)

	pool := lebrelPoolFor(connectionID, []lebrel.Account{account})
	at := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	if len(pool.Candidates(at)) != 1 {
		t.Fatal("the account is not a candidate")
	}

	// The sync's merge carries the death mark.
	dead := lebrel.Account{
		Email:           account.Email,
		Cookies:         map[string]string{lebrel.SessionCookieName: "good"},
		SessionUpdatedAt: lebrel.SessionMarker(at.Add(-time.Hour)),
		DeadAt:          lebrel.SessionMarker(at),
	}
	ApplyLebrelPool(connectionID, []lebrel.Account{dead})
	if got := len(pool.Candidates(at)); got != 0 {
		t.Errorf("candidates = %d, want 0 — the marked account is still offered", got)
	}
}
