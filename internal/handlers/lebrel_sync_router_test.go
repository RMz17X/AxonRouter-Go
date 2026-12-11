package handlers

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"axonrouter/proxy/internal/auth"
	"axonrouter/proxy/internal/db"
	"axonrouter/proxy/internal/db/dbtest"
)

// The Lebrel machine sync on the PRODUCTION router.
//
// The dashboard package's own tests mount the handler directly, so they
// cannot see how the route is wired into the router the server actually
// serves. The wiring is where the security property lives: the sync route
// writes provider credentials into the gateway, so it must be reachable by
// an operator-class caller and by nothing else — not an engine API key,
// not an anonymous caller.
//
// These cases pin that on SetupServerRouter, which is the table production
// mounts.

// setupSyncRouterDB provisions a scratch schema and a repository for the
// router test.
func setupSyncRouterDB(t *testing.T) (*db.Repo, func()) {
	t.Helper()
	handle, _, cleanup, err := dbtest.NewSchemaHandle("lebrelsyncrouter")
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

// syncRouter boots the production router on a scratch database.
//
// The session cookie the cases present is signed with the secret the
// router's own auth.Secret() resolves, so the cookie is a real one.
func syncRouter(t *testing.T, repo *db.Repo) chi.Router {
	t.Helper()
	t.Setenv("JWT_SECRET", "lebrel-sync-router-test-secret")
	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)
	return r
}

// lebrelSyncBody is a payload the sync endpoint accepts.
const lebrelSyncBody = `{"accounts":[{"email":"a@example.com","cookies":{"__Secure-lebrel_identity.session_token":"cookie-a"},"turnsUsed":1,"day":"2026-12-11"}]}`

// lebrelSyncSession signs a dashboard session cookie for the router test.
func lebrelSyncSession(t *testing.T) *http.Cookie {
	t.Helper()
	token, err := auth.Sign(auth.Secret(), time.Now())
	if err != nil {
		t.Fatalf("sign the session token: %v", err)
	}
	return &http.Cookie{Name: auth.CookieName, Value: token}
}

// The route exists on the production router and an operator session opens
// it: the sync job logs in with the dashboard password and presents the
// session cookie, exactly like Petanian's other syncs do.
func TestLebrelSyncRouteAcceptsAnOperatorSession(t *testing.T) {
	repo, cleanup := setupSyncRouterDB(t)
	defer cleanup()
	r := syncRouter(t, repo)

	req := httptest.NewRequest(http.MethodPost, "/api/providers/lebrel/sync", bytes.NewBufferString(lebrelSyncBody))
	req.AddCookie(lebrelSyncSession(t))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code == http.StatusNotFound {
		t.Fatal("the sync route is not registered on the production router")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("the sync answered HTTP %d: %s", rec.Code, rec.Body.String())
	}
}

// The credential scoping.
//
// Every way of NOT being an operator answers the same flat 401: no
// credential at all, an engine API key, and a session cookie that is not
// signed (a forged cookie).
func TestLebrelSyncRouteRefusesEveryOtherCredential(t *testing.T) {
	repo, cleanup := setupSyncRouterDB(t)
	defer cleanup()
	r := syncRouter(t, repo)

	if err := repo.CreateApiKey("client-key", "the-client-key-value", "the client", ""); err != nil {
		t.Fatalf("seed an API key: %v", err)
	}

	tests := []struct {
		name  string
		apply func(*http.Request)
	}{
		{
			name:  "no credential at all",
			apply: func(*http.Request) {},
		},
		{
			name: "an engine API key",
			apply: func(req *http.Request) {
				req.Header.Set("Authorization", "Bearer the-client-key-value")
			},
		},
		{
			name: "a forged session cookie",
			apply: func(req *http.Request) {
				req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: "not-a-real-session"})
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/providers/lebrel/sync", bytes.NewBufferString(lebrelSyncBody))
			tt.apply(req)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401: %s", rec.Code, rec.Body.String())
			}
		})
	}
}

// A refused sync must not touch the database: a credential that was
// refused but still wrote the pool would be a write door, not a gate.
func TestLebrelSyncRefusalWritesNothing(t *testing.T) {
	repo, cleanup := setupSyncRouterDB(t)
	defer cleanup()
	r := syncRouter(t, repo)

	if err := repo.CreateApiKey("client-key", "the-client-key-value", "the client", ""); err != nil {
		t.Fatalf("seed an API key: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/providers/lebrel/sync", bytes.NewBufferString(lebrelSyncBody))
	req.Header.Set("Authorization", "Bearer the-client-key-value")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401: %s", rec.Code, rec.Body.String())
	}
	conn, err := repo.GetProviderConnectionByID("lebrel-petanian-sync")
	if err != nil {
		t.Fatalf("read the connection: %v", err)
	}
	if conn != nil {
		t.Fatal("a refused sync created a connection")
	}
}

// The sync credential must not open a DIFFERENT write. The dashboard's
// connections write is the one that would put a credential of the
// caller's choosing into the gateway, so the engine key that is refused
// at the sync has to be refused there too.
func TestAnEngineAPIKeyDoesNotOpenOtherWrites(t *testing.T) {
	repo, cleanup := setupSyncRouterDB(t)
	defer cleanup()
	r := syncRouter(t, repo)

	if err := repo.CreateApiKey("client-key", "the-client-key-value", "the client", ""); err != nil {
		t.Fatalf("seed an API key: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/connections", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer the-client-key-value")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("the connections write answered HTTP %d, want 401: %s", rec.Code, rec.Body.String())
	}
}

// The sync and the import take the SAME credential: the operator session.
// That is the whole point of the switch — the sync is a dashboard-group
// write, not a lane of its own. One session opens both; the sync grants
// nothing the operator did not already have.
func TestLebrelSyncAndImportShareOneCredential(t *testing.T) {
	repo, cleanup := setupSyncRouterDB(t)
	defer cleanup()
	r := syncRouter(t, repo)

	session := lebrelSyncSession(t)

	syncReq := httptest.NewRequest(http.MethodPost, "/api/providers/lebrel/sync", bytes.NewBufferString(lebrelSyncBody))
	syncReq.AddCookie(session)
	syncRec := httptest.NewRecorder()
	r.ServeHTTP(syncRec, syncReq)
	if syncRec.Code != http.StatusOK {
		t.Fatalf("the sync answered HTTP %d: %s", syncRec.Code, syncRec.Body.String())
	}

	importBody := `{"accounts":"{\"email\":\"b@example.com\",\"cookies\":{\"__Secure-lebrel_identity.session_token\":\"cookie-b\"}}"}`
	importReq := httptest.NewRequest(http.MethodPost, "/api/providers/lebrel/import", strings.NewReader(importBody))
	importReq.AddCookie(session)
	importRec := httptest.NewRecorder()
	r.ServeHTTP(importRec, importReq)
	if importRec.Code != http.StatusOK {
		t.Fatalf("the import answered HTTP %d: %s", importRec.Code, importRec.Body.String())
	}
}

// The operator's import next to the sync stays operator-only. An engine
// API key must not reach it.
func TestLebrelImportStaysOperatorOnly(t *testing.T) {
	repo, cleanup := setupSyncRouterDB(t)
	defer cleanup()
	r := syncRouter(t, repo)

	if err := repo.CreateApiKey("client-key", "the-client-key-value", "the client", ""); err != nil {
		t.Fatalf("seed an API key: %v", err)
	}
	body := `{"accounts":"{\"email\":\"a@example.com\",\"cookies\":{\"__Secure-lebrel_identity.session_token\":\"cookie-a\"}}"}`
	req := httptest.NewRequest(http.MethodPost, "/api/providers/lebrel/import", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer the-client-key-value")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code == http.StatusOK {
		t.Fatal("an engine API key reached the operator-only import")
	}
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("the import answered HTTP %d, want 401: %s", rec.Code, rec.Body.String())
	}
}

// The sync is scoped to ONE method and ONE path: the session cookie that
// opened it must not open a sibling spelling of the same write.
func TestLebrelSyncIsScopedToOneMethodAndPath(t *testing.T) {
	repo, cleanup := setupSyncRouterDB(t)
	defer cleanup()
	r := syncRouter(t, repo)

	cases := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/providers/lebrel/sync"},
		{http.MethodPut, "/api/providers/lebrel/sync"},
		{http.MethodDelete, "/api/providers/lebrel/sync"},
		{http.MethodPost, "/api/providers/lebrel"},
	}
	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(lebrelSyncBody))
			req.AddCookie(lebrelSyncSession(t))
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if rec.Code == http.StatusOK {
				t.Fatalf("the sync credential opened %s %s", tc.method, tc.path)
			}
		})
	}
}

// The gateway must never echo a credential back to the sync caller: the
// sync job logs its answer, and a cookie in that answer is a cookie in the
// job's log file.
func TestLebrelSyncRouteDoesNotEchoTheCredentials(t *testing.T) {
	repo, cleanup := setupSyncRouterDB(t)
	defer cleanup()
	r := syncRouter(t, repo)

	req := httptest.NewRequest(http.MethodPost, "/api/providers/lebrel/sync", bytes.NewBufferString(lebrelSyncBody))
	req.AddCookie(lebrelSyncSession(t))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("the sync answered HTTP %d: %s", rec.Code, rec.Body.String())
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("cookie-a")) {
		t.Error("the answer echoed the session cookie")
	}
}
