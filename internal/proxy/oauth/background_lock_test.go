package oauth

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"axonrouter/proxy/internal/db"
	"axonrouter/proxy/internal/db/dbtest"
	"axonrouter/proxy/internal/providers"
)

// The background refresher used to exchange the refresh token OUTSIDE the
// per-connection refresh lock every other path takes. The refresh token is
// single-use: when the background tick and a request path spend it
// concurrently, the loser gets invalid_grant and the account is parked while
// its stored token is alive.
//
// These tests pin the repair:
//   - the background exchange runs under the connection's refresh lock;
//   - a tick whose snapshot was rotated by another path spends nothing;
//   - a tick whose credential was renewed by another path spends nothing;
//   - a tick that is still due spends the stored token and persists it.
//
// The suite runs against a real PostgreSQL (internal/db/dbtest provisions a
// throwaway schema inside the database INTEGRATION_DATABASE_URL names). When
// no database is configured the suite skips.

// bgLockTestProvider is the synthetic provider the refresher is stubbed
// under. It is not a real provider id, so the stub can never shadow
// production.
const bgLockTestProvider = "bg-lock-test"

// bgLockRepo provisions a throwaway schema with the core schema applied.
func bgLockRepo(t *testing.T) *db.Repo {
	t.Helper()
	conn, _, cleanupDB, err := dbtest.NewSchemaHandle("bglock")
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

// registerBgLockRefresher installs a process-wide refresher for the synthetic
// provider and restores the previous registration afterwards.
//
// The refresh cache is reset too: it keys on provider+token and lives for ten
// seconds, so a token reused by another test would be answered from the cache
// and the refresher would never run — the test would pass for the wrong
// reason.
func registerBgLockRefresher(t *testing.T, fn Refresher) {
	t.Helper()
	previous := Get(bgLockTestProvider)
	Register(bgLockTestProvider, fn)
	ResetRefreshCache()
	t.Cleanup(func() {
		if previous != nil {
			Register(bgLockTestProvider, previous)
			return
		}
		Unregister(bgLockTestProvider)
		ResetRefreshCache()
	})
}

// bgLockDeadGrant is the refusal a provider answers a spent refresh token
// with: a 400 carrying invalid_grant.
func bgLockDeadGrant() error {
	return &providers.OAuthRefreshError{
		Status: http.StatusBadRequest,
		Body:   `{"error":"invalid_grant"}`,
	}
}

// bgLockDueAt is an expiry inside the background refresh lead: due now.
func bgLockDueAt() string {
	return time.Now().Add(5 * time.Minute).UTC().Format(time.RFC3339)
}

// bgLockFreshAt is an expiry well outside the lead: not due.
func bgLockFreshAt() string {
	return time.Now().Add(4 * time.Hour).UTC().Format(time.RFC3339)
}

// seedBgLockConnection writes one connection carrying token material.
func seedBgLockConnection(t *testing.T, repo *db.Repo, id, data string) *db.Repo {
	t.Helper()
	if err := repo.CreateProviderConnectionFull(id, bgLockTestProvider, "oauth", "bg-lock", nil, data); err != nil {
		t.Fatalf("seed connection %s: %v", id, err)
	}
	return repo
}

// bgLockSnapshot builds the tick snapshot the background loop would carry.
func bgLockSnapshot(id, provider, refreshToken, accessToken string) ConnectionNeedingRefresh {
	return ConnectionNeedingRefresh{
		ID:           id,
		Provider:     provider,
		RefreshToken: refreshToken,
		AccessToken:  accessToken,
	}
}

// bgLockStoredToken reads the refresh token the row currently carries.
func bgLockStoredToken(t *testing.T, repo *db.Repo, id string) string {
	t.Helper()
	conn, err := repo.GetProviderConnectionByID(id)
	if err != nil || conn == nil {
		t.Fatalf("read connection %s: %v", id, err)
	}
	var data struct {
		RefreshToken string `json:"refreshToken"`
	}
	if conn.Data != "" {
		_ = json.Unmarshal([]byte(conn.Data), &data)
	}
	return data.RefreshToken
}

// TestBackgroundRefresh_SpendsTheStoredToken: a due tick spends the token the
// row carries and persists the rotated one.
func TestBackgroundRefresh_SpendsTheStoredToken(t *testing.T) {
	repo := bgLockRepo(t)

	var mu sync.Mutex
	var spent []string
	registerBgLockRefresher(t, func(_ context.Context, p *Params) (*TokenResult, error) {
		mu.Lock()
		spent = append(spent, p.RefreshToken)
		mu.Unlock()
		return &TokenResult{AccessToken: "at-new", RefreshToken: "rt-new", ExpiresIn: 3600}, nil
	})

	seedBgLockConnection(t, repo, "bg-due",
		`{"accessToken":"stale","refreshToken":"rt-stored-due","expiresAt":"`+bgLockDueAt()+`"}`)

	refreshBackgroundConnection(t.Context(), repo, bgLockSnapshot("bg-due", bgLockTestProvider, "rt-stored-due", "stale"))

	mu.Lock()
	got := append([]string(nil), spent...)
	mu.Unlock()
	if len(got) != 1 || got[0] != "rt-stored-due" {
		t.Errorf("spent %v, want exactly the stored token", got)
	}
	if stored := bgLockStoredToken(t, repo, "bg-due"); stored != "rt-new" {
		t.Errorf("stored refresh token = %q, want the rotated one", stored)
	}
}

// TestBackgroundRefresh_SkipsWhenTheTokenWasRotated: another path rotated the
// token while the tick was queued. The tick must spend nothing — presenting
// the token it already invalidated is what parks the account.
func TestBackgroundRefresh_SkipsWhenTheTokenWasRotated(t *testing.T) {
	repo := bgLockRepo(t)

	var mu sync.Mutex
	var spent []string
	registerBgLockRefresher(t, func(_ context.Context, p *Params) (*TokenResult, error) {
		mu.Lock()
		spent = append(spent, p.RefreshToken)
		mu.Unlock()
		return &TokenResult{AccessToken: "at-new", RefreshToken: "rt-new", ExpiresIn: 3600}, nil
	})

	// The row carries the rotated token; the tick's snapshot carries the old
	// one.
	seedBgLockConnection(t, repo, "bg-rotated",
		`{"accessToken":"stale","refreshToken":"rt-rotated-x","expiresAt":"`+bgLockDueAt()+`"}`)

	refreshBackgroundConnection(t.Context(), repo, bgLockSnapshot("bg-rotated", bgLockTestProvider, "rt-old-x", "stale"))

	mu.Lock()
	got := append([]string(nil), spent...)
	mu.Unlock()
	if len(got) != 0 {
		t.Errorf("spent %v, want nothing — the snapshot token was already rotated", got)
	}
}

// TestBackgroundRefresh_SkipsWhenNoLongerDue: another path renewed the
// credential while the tick was queued, so the row is no longer inside the
// refresh lead. The tick must spend nothing.
func TestBackgroundRefresh_SkipsWhenNoLongerDue(t *testing.T) {
	repo := bgLockRepo(t)

	var mu sync.Mutex
	var spent []string
	registerBgLockRefresher(t, func(_ context.Context, p *Params) (*TokenResult, error) {
		mu.Lock()
		spent = append(spent, p.RefreshToken)
		mu.Unlock()
		return &TokenResult{AccessToken: "at-new", RefreshToken: "rt-new", ExpiresIn: 3600}, nil
	})

	// The row was renewed: the same token, but the expiry moved out of the
	// lead window.
	seedBgLockConnection(t, repo, "bg-fresh",
		`{"accessToken":"renewed","refreshToken":"rt-stored-fresh","expiresAt":"`+bgLockFreshAt()+`"}`)

	refreshBackgroundConnection(t.Context(), repo, bgLockSnapshot("bg-fresh", bgLockTestProvider, "rt-stored-fresh", "stale"))

	mu.Lock()
	got := append([]string(nil), spent...)
	mu.Unlock()
	if len(got) != 0 {
		t.Errorf("spent %v, want nothing — the credential is no longer due", got)
	}
}

// TestBackgroundRefresh_ExchangeRunsUnderTheRefreshLock: the background
// exchange holds the connection's refresh lock, so a path that takes the same
// lock cannot read the row and spend the token the tick is spending.
//
// The row read is the probe: under the lock it cannot happen until the tick
// has persisted the rotated token, so it reads the rotated one. Without the
// lock it reads the row while the exchange is still in flight and sees the
// token that is about to be spent.
func TestBackgroundRefresh_ExchangeRunsUnderTheRefreshLock(t *testing.T) {
	repo := bgLockRepo(t)

	inExchange := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	registerBgLockRefresher(t, func(_ context.Context, p *Params) (*TokenResult, error) {
		once.Do(func() { close(inExchange) })
		<-release
		return &TokenResult{AccessToken: "at-new-lock", RefreshToken: "rt-new-lock", ExpiresIn: 3600}, nil
	})

	seedBgLockConnection(t, repo, "bg-lock",
		`{"accessToken":"stale","refreshToken":"rt-1-lock","expiresAt":"`+bgLockDueAt()+`"}`)

	go refreshBackgroundConnection(t.Context(), repo, bgLockSnapshot("bg-lock", bgLockTestProvider, "rt-1-lock", "stale"))
	<-inExchange

	// A path that takes the same lock — chat, the claim sweep, the probe, the
	// dashboard quota read.
	readToken := make(chan string, 1)
	lockedDone := make(chan error, 1)
	go func() {
		lockedDone <- WithRefreshLock("bg-lock", func() error {
			conn, err := repo.GetProviderConnectionByID("bg-lock")
			if err != nil {
				return err
			}
			var data struct {
				RefreshToken string `json:"refreshToken"`
			}
			if conn.Data != "" {
				_ = json.Unmarshal([]byte(conn.Data), &data)
			}
			readToken <- data.RefreshToken
			return nil
		})
	}()

	select {
	case token := <-readToken:
		t.Errorf("the locked path read the row (%q) while the background refresh was in flight: "+
			"the background exchange does not hold the lock", token)
	case <-time.After(200 * time.Millisecond):
		// Still waiting for the lock: correct.
	}

	close(release)

	select {
	case token := <-readToken:
		if token != "rt-new-lock" {
			t.Errorf("the locked path read %q, want the rotated token the refresh persisted", token)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the locked path never got the lock")
	}
	if err := <-lockedDone; err != nil {
		t.Errorf("locked path: %v", err)
	}
}

// TestBackgroundRefresh_DeadGrantStillParksTheAccount: the refusal is a real
// dead grant (the stored token IS the refused one), so the account is parked
// exactly as before.
func TestBackgroundRefresh_DeadGrantStillParksTheAccount(t *testing.T) {
	repo := bgLockRepo(t)

	registerBgLockRefresher(t, func(_ context.Context, _ *Params) (*TokenResult, error) {
		return nil, bgLockDeadGrant()
	})

	seedBgLockConnection(t, repo, "bg-dead",
		`{"accessToken":"stale","refreshToken":"rt-dead-x","expiresAt":"`+bgLockDueAt()+`"}`)

	refreshBackgroundConnection(t.Context(), repo, bgLockSnapshot("bg-dead", bgLockTestProvider, "rt-dead-x", "stale"))

	fresh, err := repo.GetProviderConnectionByID("bg-dead")
	if err != nil || fresh == nil {
		t.Fatalf("read connection: %v", err)
	}
	if fresh.IsActive != 0 {
		t.Error("a dead grant must disable the account")
	}
}
