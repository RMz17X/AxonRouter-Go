package dashboard

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"axonrouter/proxy/internal/db"
	"axonrouter/proxy/internal/db/dbtest"
	"axonrouter/proxy/internal/models"
	"axonrouter/proxy/internal/providers"
	"axonrouter/proxy/internal/proxy/oauth"
)

// The quota read used to exchange the refresh token OUTSIDE the per-connection
// refresh lock that chat, the claim sweep and the probe all take. The refresh
// token is single-use: two paths spending it concurrently spend it twice, the
// loser gets invalid_grant, and the loser then parked the account even though
// the stored token was alive.
//
// These tests pin the repair:
//   - the quota refresh exchanges under the lock, so a concurrent locked
//     refresh spends each token exactly once;
//   - an invalid_grant on a token another path already rotated retries with
//     the stored token instead of disabling the account;
//   - an invalid_grant on the stored token itself still disables the account;
//   - the persist writes onto the row's current blob, so a field a concurrent
//     writer added survives the refresh.
//
// The suite runs against a real PostgreSQL (internal/db/dbtest provisions a
// throwaway schema inside the database INTEGRATION_DATABASE_URL names). When
// no database is configured the suite skips.

// usageLockTestProvider is the synthetic provider the refresher is stubbed
// under. It is not a real provider id, so the stub can never shadow
// production.
const usageLockTestProvider = "usage-lock-test"

// pgUsageLockRepo provisions a throwaway schema with the core schema applied.
func pgUsageLockRepo(t *testing.T) *db.Repo {
	t.Helper()
	conn, _, cleanupDB, err := dbtest.NewSchemaHandle("usagelock")
	if err != nil {
		if errors.Is(err, dbtest.ErrNoDatabase) {
			t.Skipf("skipping database-backed test: %v", err)
		}
		t.Fatalf("provision test database: %v", err)
	}
	t.Cleanup(cleanupDB)
	if err := db.EnsureCoreSchema(conn); err != nil {
		t.Fatalf("EnsureCoreSchema: %v", err)
	}
	return db.NewRepo(conn)
}

// registerUsageLockRefresher installs a process-wide refresher for the
// synthetic provider and restores the previous registration afterwards.
func registerUsageLockRefresher(t *testing.T, fn oauth.Refresher) {
	t.Helper()
	previous := oauth.Get(usageLockTestProvider)
	oauth.Register(usageLockTestProvider, fn)
	t.Cleanup(func() {
		if previous != nil {
			oauth.Register(usageLockTestProvider, previous)
			return
		}
		oauth.Unregister(usageLockTestProvider)
	})
}

// deadGrantError is the refusal a provider answers a spent refresh token
// with: a 400 carrying invalid_grant.
func deadGrantError() error {
	return &providers.OAuthRefreshError{
		Status: http.StatusBadRequest,
		Body:   `{"error":"invalid_grant","error_description":"Invalid or unknown refresh token"}`,
	}
}

// expiredAt is the expiry a seeded connection carries: two hours in the past,
// so the row is due for a refresh.
func expiredAt() string {
	return time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339)
}

// seedUsageLockConnection writes one connection carrying token material.
func seedUsageLockConnection(t *testing.T, repo *db.Repo, id, data string) *models.ProviderConnection {
	t.Helper()
	if err := repo.CreateProviderConnectionFull(id, usageLockTestProvider, "oauth", "usage-lock", nil, data); err != nil {
		t.Fatalf("seed connection %s: %v", id, err)
	}
	conn, err := repo.GetProviderConnectionByID(id)
	if err != nil || conn == nil {
		t.Fatalf("read connection %s: %v", id, err)
	}
	return conn
}

// usageLockStoredData reads the token material the row currently carries.
func usageLockStoredData(t *testing.T, repo *db.Repo, id string) map[string]any {
	t.Helper()
	conn, err := repo.GetProviderConnectionByID(id)
	if err != nil || conn == nil {
		t.Fatalf("read connection %s: %v", id, err)
	}
	stored, err := latestStoredCredentials(conn)
	if err != nil {
		t.Fatalf("decode connection %s: %v", id, err)
	}
	return stored.raw
}

// TestUsageRefreshLock_SpendsEachTokenOnce: the quota refresh holds the
// connection's refresh lock across the whole read → exchange → persist
// sequence, so a locked path can never read the row and spend the token the
// quota path is about to spend.
//
// The interleaving is forced rather than hoped for: the quota path enters the
// exchange first and is held there, while the locked path tries to run. The
// locked path's ROW READ is the probe: under the lock it cannot happen until
// the quota path has persisted the rotated token, so it reads the rotated one.
// Without the lock it reads the row while the exchange is still in flight and
// sees the token that is about to be spent.
func TestUsageRefreshLock_SpendsEachTokenOnce(t *testing.T) {
	repo := pgUsageLockRepo(t)

	var mu sync.Mutex
	spent := map[string]int{}
	inExchange := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	registerUsageLockRefresher(t, func(_ context.Context, p *oauth.Params) (*oauth.TokenResult, error) {
		mu.Lock()
		spent[p.RefreshToken]++
		count := spent[p.RefreshToken]
		mu.Unlock()
		if count == 1 {
			// The first attempt is the quota path: hold it inside the
			// exchange until the test releases it.
			once.Do(func() { close(inExchange) })
			<-release
		}
		return &oauth.TokenResult{
			AccessToken:  "at-" + p.RefreshToken,
			RefreshToken: "rotated-" + p.RefreshToken,
			ExpiresIn:    3600,
		}, nil
	})

	expired := expiredAt()
	conn := seedUsageLockConnection(t, repo, "usage-lock-race",
		`{"accessToken":"stale","refreshToken":"rt-1","expiresAt":"`+expired+`"}`)

	h := &DashboardHandler{Repo: repo}
	snapshot := map[string]any{"accessToken": "stale", "refreshToken": "rt-1", "expiresAt": expired}

	// The quota read.
	go h.runUsageRefresh(t.Context(), conn, usageCredentials{raw: snapshot, provider: usageLockTestProvider})
	<-inExchange

	// A locked path (chat, claim sweep, probe): it re-reads the row inside the
	// lock and spends the token the row carries.
	readToken := make(chan string, 1)
	lockedDone := make(chan error, 1)
	go func() {
		lockedDone <- oauth.WithRefreshLock(conn.ID, func() error {
			latest, rerr := repo.GetProviderConnectionByID(conn.ID)
			if rerr != nil {
				return rerr
			}
			stored, derr := latestStoredCredentials(latest)
			if derr != nil {
				return derr
			}
			readToken <- stored.refreshToken()
			result, rerr := oauth.Refresh(t.Context(), &oauth.Params{
				Provider:     usageLockTestProvider,
				RefreshToken: stored.refreshToken(),
				AccessToken:  stored.accessToken(),
				Force:        true,
			})
			if rerr != nil {
				return rerr
			}
			h.persistUsageTokens(conn, stored.raw, result)
			return nil
		})
	}()

	// While the quota path holds the lock, the locked path must not be able to
	// read the row: that read is what lets it spend a token the quota path is
	// about to spend.
	select {
	case token := <-readToken:
		t.Errorf("the locked path read the row (%q) while the refresh was in flight: "+
			"the lock does not cover the quota refresh", token)
	case <-time.After(200 * time.Millisecond):
		// Still waiting for the lock: correct.
	}

	close(release)

	// The locked path now runs and must see the rotated token.
	select {
	case token := <-readToken:
		if token != "rotated-rt-1" {
			t.Errorf("the locked path read %q, want the rotated token the refresh persisted", token)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the locked path never got the lock")
	}
	if err := <-lockedDone; err != nil {
		t.Errorf("locked refresh: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	// Every token is single-use: no token may be spent twice. The second
	// caller must adopt the rotated token instead of spending the spent one.
	for token, count := range spent {
		if count > 1 {
			t.Errorf("refresh token %s spent %d times, want exactly 1", token, count)
		}
	}
	// The account must not be parked: no refresh was refused.
	stored := usageLockStoredData(t, repo, "usage-lock-race")
	if status, _ := stored["status"].(string); status == "disabled" {
		t.Error("the account was disabled by a refresh race")
	}
}

// TestUsageRefreshDeadGrant_RetriesWithRotatedStoredToken: the exchange is
// refused with invalid_grant, but the row now carries a DIFFERENT token —
// another path rotated it while the exchange was in flight. The account is
// alive, so the refresh retries once with the stored token and the account is
// not disabled.
//
// The rotation is modelled inside the refresher: the stub persists the
// rotated token on the row and then refuses the call, which is exactly what
// the background refresher (internal/proxy/oauth/background.go, which does not
// take the per-connection lock) does to a concurrent quota read.
func TestUsageRefreshDeadGrant_RetriesWithRotatedStoredToken(t *testing.T) {
	repo := pgUsageLockRepo(t)

	var mu sync.Mutex
	var spent []string
	registerUsageLockRefresher(t, func(_ context.Context, p *oauth.Params) (*oauth.TokenResult, error) {
		mu.Lock()
		spent = append(spent, p.RefreshToken)
		mu.Unlock()
		if p.RefreshToken == "rt-stale" {
			// Another path rotated the token and persisted it while this
			// exchange was in flight; this one is refused as already spent.
			if err := repo.UpdateConnectionData("usage-lock-retry",
				`{"accessToken":"stale","refreshToken":"rt-rotated","expiresAt":"`+expiredAt()+`"}`); err != nil {
				return nil, err
			}
			return nil, deadGrantError()
		}
		return &oauth.TokenResult{AccessToken: "at-fresh", RefreshToken: "rt-fresh", ExpiresIn: 3600}, nil
	})

	expired := expiredAt()
	conn := seedUsageLockConnection(t, repo, "usage-lock-retry",
		`{"accessToken":"stale","refreshToken":"rt-stale","expiresAt":"`+expired+`"}`)

	h := &DashboardHandler{Repo: repo}
	snapshot := map[string]any{"accessToken": "stale", "refreshToken": "rt-stale", "expiresAt": expired}
	outcome := h.runUsageRefresh(t.Context(), conn, usageCredentials{raw: snapshot, provider: usageLockTestProvider})

	if outcome.err != nil {
		t.Fatalf("runUsageRefresh: %v", outcome.err)
	}
	if !outcome.refreshed {
		t.Error("the retry with the stored token must report a refreshed credential")
	}
	mu.Lock()
	got := append([]string(nil), spent...)
	mu.Unlock()
	if len(got) != 2 || got[0] != "rt-stale" || got[1] != "rt-rotated" {
		t.Errorf("spent %v, want the refused token then the stored one", got)
	}
	stored := usageLockStoredData(t, repo, "usage-lock-retry")
	if stored["accessToken"] != "at-fresh" {
		t.Errorf("stored accessToken = %v, want the retried token", stored["accessToken"])
	}
	if status, _ := stored["status"].(string); status == "disabled" {
		t.Error("the account must not be disabled when the stored token is alive")
	}
}

// TestUsageRefreshDeadGrant_StoredTokenStillParksTheAccount: the exchange is
// refused with invalid_grant AND the stored token IS the refused one. The
// grant is genuinely dead, so the account is parked exactly as before.
func TestUsageRefreshDeadGrant_StoredTokenStillParksTheAccount(t *testing.T) {
	repo := pgUsageLockRepo(t)

	var mu sync.Mutex
	var spent []string
	registerUsageLockRefresher(t, func(_ context.Context, p *oauth.Params) (*oauth.TokenResult, error) {
		mu.Lock()
		spent = append(spent, p.RefreshToken)
		mu.Unlock()
		return nil, deadGrantError()
	})

	expired := time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339)
	conn := seedUsageLockConnection(t, repo, "usage-lock-dead",
		`{"accessToken":"stale","refreshToken":"rt-dead","expiresAt":"`+expired+`"}`)

	h := &DashboardHandler{Repo: repo}
	snapshot := map[string]any{"accessToken": "stale", "refreshToken": "rt-dead", "expiresAt": expired}
	outcome := h.runUsageRefresh(t.Context(), conn, usageCredentials{raw: snapshot, provider: usageLockTestProvider})

	if outcome.err == nil {
		t.Fatal("a dead grant must surface the refusal")
	}
	mu.Lock()
	got := append([]string(nil), spent...)
	mu.Unlock()
	if len(got) != 1 {
		t.Errorf("spent %v, want exactly one attempt — the stored token is the refused one", got)
	}
	// The account is parked: the connection is deactivated.
	fresh, err := repo.GetProviderConnectionByID("usage-lock-dead")
	if err != nil || fresh == nil {
		t.Fatalf("read connection: %v", err)
	}
	if fresh.IsActive != 0 {
		t.Error("a dead grant must disable the account")
	}
}

// TestUsageRefreshPersist_KeepsAFieldWrittenConcurrently: the persist used to
// rewrite the row from the caller's stale snapshot, which dropped every field
// a concurrent writer had added. The rotated token is now written onto the
// row's current blob.
func TestUsageRefreshPersist_KeepsAFieldWrittenConcurrently(t *testing.T) {
	repo := pgUsageLockRepo(t)

	registerUsageLockRefresher(t, func(_ context.Context, p *oauth.Params) (*oauth.TokenResult, error) {
		return &oauth.TokenResult{AccessToken: "at-new", RefreshToken: "rt-new", ExpiresIn: 3600}, nil
	})

	expired := time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339)
	conn := seedUsageLockConnection(t, repo, "usage-lock-persist",
		`{"accessToken":"stale","refreshToken":"rt-old","expiresAt":"`+expired+`"}`)

	// A concurrent writer adds a field the caller's snapshot never saw.
	if err := repo.UpdateConnectionData("usage-lock-persist",
		`{"accessToken":"stale","refreshToken":"rt-old","expiresAt":"`+expired+`","quotaNote":"written-by-another-path"}`); err != nil {
		t.Fatalf("concurrent write: %v", err)
	}

	h := &DashboardHandler{Repo: repo}
	snapshot := map[string]any{"accessToken": "stale", "refreshToken": "rt-old", "expiresAt": expired}
	outcome := h.runUsageRefresh(t.Context(), conn, usageCredentials{raw: snapshot, provider: usageLockTestProvider})
	if outcome.err != nil {
		t.Fatalf("runUsageRefresh: %v", outcome.err)
	}

	stored := usageLockStoredData(t, repo, "usage-lock-persist")
	if stored["quotaNote"] != "written-by-another-path" {
		t.Errorf("the concurrent write was clobbered: quotaNote = %v", stored["quotaNote"])
	}
	if stored["accessToken"] != "at-new" {
		t.Errorf("stored accessToken = %v, want the rotated token", stored["accessToken"])
	}
	if stored["refreshToken"] != "rt-new" {
		t.Errorf("stored refreshToken = %v, want the rotated token", stored["refreshToken"])
	}
}

// TestUsageRefresh_NoRefresherIsANoOp: a provider with no registered refresher
// is not an error and spends no exchange.
func TestUsageRefresh_NoRefresherIsANoOp(t *testing.T) {
	repo := pgUsageLockRepo(t)

	expired := time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339)
	conn := seedUsageLockConnection(t, repo, "usage-lock-norefresher",
		`{"accessToken":"stale","refreshToken":"rt-x","expiresAt":"`+expired+`"}`)

	h := &DashboardHandler{Repo: repo}
	outcome := h.runUsageRefresh(t.Context(), conn, usageCredentials{
		raw:      map[string]any{"accessToken": "stale", "refreshToken": "rt-x", "expiresAt": expired},
		provider: "usage-lock-no-refresher",
	})
	if outcome.attempted || outcome.err != nil {
		t.Errorf("outcome = %+v, want a no-op", outcome)
	}
}
