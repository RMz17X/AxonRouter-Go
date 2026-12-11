package handlers

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
// has to be reachable by exactly one credential (the sync token) and by
// nothing else — not an engine API key, not a dashboard session, not the
// operator's import endpoint next to it.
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
func syncRouter(t *testing.T, repo *db.Repo) chi.Router {
	t.Helper()
	t.Setenv("JWT_SECRET", "lebrel-sync-router-test-secret")
	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)
	return r
}

// lebrelSyncBody is a payload the sync endpoint accepts.
const lebrelSyncBody = `{"accounts":[{"email":"a@example.com","cookies":{"__Secure-lebrel_identity.session_token":"cookie-a"},"turnsUsed":1,"day":"2026-12-11"}]}`

// The route exists and the token opens it.
func TestLebrelSyncRouteIsMountedOnTheProductionRouter(t *testing.T) {
	repo, cleanup := setupSyncRouterDB(t)
	defer cleanup()
	r := syncRouter(t, repo)

	t.Setenv(auth.LebrelSyncTokenEnv, "the-sync-token")
	req := httptest.NewRequest(http.MethodPost, "/api/providers/lebrel/sync", bytes.NewBufferString(lebrelSyncBody))
	req.Header.Set(auth.LebrelSyncTokenHeader, "the-sync-token")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code == http.StatusNotFound {
		t.Fatal("the sync route is not registered on the production router")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("the sync answered HTTP %d: %s", rec.Code, rec.Body.String())
	}
}

// The route's credential scoping.
//
// Every way of being an unauthorised caller answers the same flat 401:
// the token is unset, the header is absent, the header carries a wrong
// value, the header carries a value of the wrong length, and the caller
// presents an engine API key instead.
func TestLebrelSyncRouteRefusesEveryOtherCredential(t *testing.T) {
	repo, cleanup := setupSyncRouterDB(t)
	defer cleanup()
	r := syncRouter(t, repo)

	tests := []struct {
		name       string
		configured string
		header     string
	}{
		{
			name:       "the token is unset",
			configured: "",
			header:     "the-sync-token",
		},
		{
			name:       "the header is absent",
			configured: "the-sync-token",
			header:     "",
		},
		{
			name:       "the header carries a wrong token",
			configured: "the-sync-token",
			header:     "not-the-token",
		},
		{
			name:       "the header carries a token of the wrong length",
			configured: "the-sync-token",
			header:     "the-sync-token-extra",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(auth.LebrelSyncTokenEnv, tt.configured)
			req := httptest.NewRequest(http.MethodPost, "/api/providers/lebrel/sync", bytes.NewBufferString(lebrelSyncBody))
			if tt.header != "" {
				req.Header.Set(auth.LebrelSyncTokenHeader, tt.header)
			}
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401: %s", rec.Code, rec.Body.String())
			}
		})
	}
}

// An engine API key is the LOWEST-trust principal in the system: it exists
// for spending on the data plane. It must not reach the endpoint that
// writes provider credentials, even though it reaches the dashboard group
// (the dashboard's own gate admits it).
func TestLebrelSyncRouteRefusesAnEngineAPIKey(t *testing.T) {
	repo, cleanup := setupSyncRouterDB(t)
	defer cleanup()
	r := syncRouter(t, repo)

	t.Setenv(auth.LebrelSyncTokenEnv, "the-sync-token")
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
}

// The sync token must not open a DIFFERENT write. The dashboard's
// connections write is the one that would put a credential of the
// caller's choosing into the gateway, so the token has to leave it shut.
func TestLebrelSyncTokenDoesNotOpenOtherWrites(t *testing.T) {
	repo, cleanup := setupSyncRouterDB(t)
	defer cleanup()
	r := syncRouter(t, repo)

	t.Setenv(auth.LebrelSyncTokenEnv, "the-sync-token")
	req := httptest.NewRequest(http.MethodPost, "/api/connections", strings.NewReader(`{}`))
	req.Header.Set(auth.LebrelSyncTokenHeader, "the-sync-token")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("the connections write answered HTTP %d, want 401: %s", rec.Code, rec.Body.String())
	}
}

// The operator's import next to the sync stays operator-only. A sync token
// must not reach it, and an engine API key must not either.
func TestLebrelImportStaysOperatorOnly(t *testing.T) {
	repo, cleanup := setupSyncRouterDB(t)
	defer cleanup()
	r := syncRouter(t, repo)

	t.Setenv(auth.LebrelSyncTokenEnv, "the-sync-token")
	body := `{"accounts":"{\"email\":\"a@example.com\",\"cookies\":{\"__Secure-lebrel_identity.session_token\":\"cookie-a\"}}"}`
	req := httptest.NewRequest(http.MethodPost, "/api/providers/lebrel/import", strings.NewReader(body))
	req.Header.Set(auth.LebrelSyncTokenHeader, "the-sync-token")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code == http.StatusOK {
		t.Fatal("the sync token reached the operator-only import")
	}
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("the import answered HTTP %d, want 401: %s", rec.Code, rec.Body.String())
	}
}

// The sync token must not open the import on a route the token header
// could be replayed into either: the token is scoped to ONE method and
// ONE path.
func TestLebrelSyncTokenIsScopedToOneMethodAndPath(t *testing.T) {
	repo, cleanup := setupSyncRouterDB(t)
	defer cleanup()
	r := syncRouter(t, repo)

	t.Setenv(auth.LebrelSyncTokenEnv, "the-sync-token")
	cases := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/providers/lebrel/sync"},
		{http.MethodPut, "/api/providers/lebrel/sync"},
		{http.MethodDelete, "/api/providers/lebrel/sync"},
		{http.MethodPost, "/api/providers/lebrel/import"},
		{http.MethodPost, "/api/providers/lebrel"},
	}
	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(lebrelSyncBody))
			req.Header.Set(auth.LebrelSyncTokenHeader, "the-sync-token")
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if rec.Code == http.StatusOK {
				t.Fatalf("the sync token opened %s %s", tc.method, tc.path)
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

	t.Setenv(auth.LebrelSyncTokenEnv, "the-sync-token")
	req := httptest.NewRequest(http.MethodPost, "/api/providers/lebrel/sync", bytes.NewBufferString(lebrelSyncBody))
	req.Header.Set(auth.LebrelSyncTokenHeader, "the-sync-token")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("the sync answered HTTP %d: %s", rec.Code, rec.Body.String())
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("cookie-a")) {
		t.Error("the answer echoed the session cookie")
	}
}
