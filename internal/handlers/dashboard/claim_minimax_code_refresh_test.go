package dashboard

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"axonrouter/proxy/internal/models"
	"axonrouter/proxy/internal/providers"
	"axonrouter/proxy/internal/proxy/oauth"

	"github.com/go-chi/chi/v5"
)

// The claim lane used to present the stored access token as-is and never
// renew it, while MiniMax Code access tokens live about an hour. A sweep
// that ran after the token aged out therefore always failed with a refused
// sign-in — the tracker showed credits (the quota path refreshes) while the
// nightly claim did nothing.
//
// These tests pin the repair: a refused sign-in is answered with one
// refresh, the rotated token is persisted, and the call is retried once.

// claimTestProvider is the synthetic provider the refresher is stubbed under.
// It is not a real provider id, so the stub can never shadow production.
const claimTestProvider = "minimax-claim-test"

// registerClaimStubRefresher installs a process-wide refresher for the
// synthetic provider and restores the previous registration afterwards.
func registerClaimStubRefresher(t *testing.T, fn oauth.Refresher) {
	t.Helper()
	previous := oauth.Get(claimTestProvider)
	oauth.Register(claimTestProvider, fn)
	t.Cleanup(func() {
		if previous != nil {
			oauth.Register(claimTestProvider, previous)
			return
		}
		oauth.Unregister(claimTestProvider)
	})
}

// claimTestConn builds a connection carrying the token material the claim
// lane reads.
func claimTestConn(raw map[string]any) *models.ProviderConnection {
	data := "{}"
	if raw != nil {
		encoded, err := json.Marshal(raw)
		if err != nil {
			return nil
		}
		data = string(encoded)
	}
	name := "claim-test"
	return &models.ProviderConnection{
		ID:       "claim-test-conn",
		Provider: claimTestProvider,
		AuthType: "oauth",
		Name:     &name,
		Data:     data,
	}
}

// stubMiniMaxClaimSite points one MiniMax Code site at a fake host and
// restores the previous value afterwards.
func stubMiniMaxClaimSite(t *testing.T, provider, host string) func() {
	t.Helper()
	previous, existed := miniMaxCodeSites[provider]
	miniMaxCodeSites[provider] = miniMaxCodeSite{agent: host, platform: host, lang: "en"}
	return func() {
		if existed {
			miniMaxCodeSites[provider] = previous
			return
		}
		delete(miniMaxCodeSites, provider)
	}
}

// TestMiniMaxClaimCallRefreshesOnRefusal pins the core repair: a refused
// sign-in triggers exactly one refresh and one retry.
func TestMiniMaxClaimCallRefreshesOnRefusal(t *testing.T) {
	repo := pgConnRepo(t)

	tests := []struct {
		name string
		// refreshErr is the failure the stubbed refresh reports, if any.
		refreshErr error
		// firstErr is the error the first call answers with.
		firstErr error
		// secondErr is the error the retry answers with. A nil value means
		// the retry succeeds.
		secondErr error
		// refreshedToken is the access token the refresh hands back.
		refreshedToken string
		wantCalls      int
		wantRefreshes  int
		wantErr        bool
		wantToken      string
	}{
		{
			name:           "a refused sign-in is answered with a refresh and one retry",
			firstErr:       errMiniMaxCodeRefused,
			refreshedToken: "fresh-token",
			wantCalls:      2,
			wantRefreshes:  1,
			wantToken:      "fresh-token",
		},
		{
			name:          "a call that succeeds never refreshes",
			wantCalls:     1,
			wantRefreshes: 0,
			wantToken:     "stored-token",
		},
		{
			// A failure that is not a refused sign-in is a real answer from
			// upstream, not an expired token: retrying it would only spend
			// the single-use refresh token for nothing.
			name:          "a non-refusal failure is not retried",
			firstErr:      errors.New("upstream is busy"),
			wantCalls:     1,
			wantRefreshes: 0,
			wantErr:       true,
		},
		{
			// The refresh token is single-use: a second exchange of the same
			// grant is what signs the account out, so the retry happens once.
			name:           "a second refusal after the refresh is not retried again",
			firstErr:       errMiniMaxCodeRefused,
			secondErr:      errMiniMaxCodeRefused,
			refreshedToken: "fresh-token",
			wantCalls:      2,
			wantRefreshes:  1,
			wantErr:        true,
		},
		{
			// The original refusal says what upstream actually answered;
			// the refresh failure only says why the retry did not happen.
			name:          "a failed refresh reports the original refusal",
			firstErr:      errMiniMaxCodeRefused,
			refreshErr:    errors.New("token endpoint unreachable"),
			wantCalls:     1,
			wantRefreshes: 1,
			wantErr:       true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var refreshes atomic.Int32
			registerClaimStubRefresher(t, func(_ context.Context, p *oauth.Params) (*oauth.TokenResult, error) {
				refreshes.Add(1)
				if tt.refreshErr != nil {
					return nil, tt.refreshErr
				}
				return &oauth.TokenResult{AccessToken: tt.refreshedToken, ExpiresIn: 3600}, nil
			})

			connID := "claim-call-" + strings.ReplaceAll(tt.name, " ", "-")
			data := `{"accessToken":"stored-token","refreshToken":"stored-refresh"}`
			if err := repo.CreateProviderConnectionFull(connID, claimTestProvider, "oauth", "user@example.com", nil, data); err != nil {
				t.Fatalf("seed connection: %v", err)
			}
			conn, err := repo.GetProviderConnectionByID(connID)
			if err != nil || conn == nil {
				t.Fatalf("read connection: %v", err)
			}

			auth := newMiniMaxClaimAuth(repo, conn)

			calls := 0
			_, err = miniMaxClaimCall(t.Context(), auth, func(access string) (string, error) {
				calls++
				switch calls {
				case 1:
					if tt.firstErr != nil {
						return "", tt.firstErr
					}
				case 2:
					if tt.secondErr != nil {
						return "", tt.secondErr
					}
				}
				return access, nil
			})

			if calls != tt.wantCalls {
				t.Errorf("calls = %d, want %d", calls, tt.wantCalls)
			}
			if got := int(refreshes.Load()); got != tt.wantRefreshes {
				t.Errorf("refreshes = %d, want %d", got, tt.wantRefreshes)
			}
			if (err != nil) != tt.wantErr {
				t.Errorf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && auth.accessToken() != tt.wantToken {
				t.Errorf("access token = %q, want %q", auth.accessToken(), tt.wantToken)
			}
		})
	}
}

// TestMiniMaxClaimCredentialsExpired pins the expiry reading. A row whose
// expiry was never written must not be treated as expired: the refusal
// retry is the safety net for exactly those rows.
func TestMiniMaxClaimCredentialsExpired(t *testing.T) {
	tests := []struct {
		name string
		raw  map[string]any
		want bool
	}{
		{
			name: "an expiry long past counts as expired",
			raw:  map[string]any{"expiresAt": time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339)},
			want: true,
		},
		{
			name: "an expiry inside the refresh lead counts as expired",
			raw:  map[string]any{"expiresAt": time.Now().Add(time.Minute).UTC().Format(time.RFC3339)},
			want: true,
		},
		{
			name: "an expiry far in the future does not count as expired",
			raw:  map[string]any{"expiresAt": time.Now().Add(6 * time.Hour).UTC().Format(time.RFC3339)},
			want: false,
		},
		{
			name: "an absent expiry does not count as expired",
			raw:  map[string]any{},
			want: false,
		},
		{
			name: "an unparseable expiry does not count as expired",
			raw:  map[string]any{"expiresAt": "2026-10-02 07:12:32 +0000 UTC"},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			creds := miniMaxClaimCredentials{raw: tt.raw, provider: claimTestProvider}
			if got := creds.expired(); got != tt.want {
				t.Errorf("expired() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestMiniMaxClaimCredentialsUserID pins the account id the signed account
// API wants.
func TestMiniMaxClaimCredentialsUserID(t *testing.T) {
	tests := []struct {
		name string
		raw  map[string]any
		want string
	}{
		{
			name: "the camelCase spelling is read",
			raw:  map[string]any{"providerSpecificData": map[string]any{"realUserID": "u-1"}},
			want: "u-1",
		},
		{
			name: "the snake_case spelling is read",
			raw:  map[string]any{"providerSpecificData": map[string]any{"real_user_id": "u-2"}},
			want: "u-2",
		},
		{
			name: "an absent id reads as empty",
			raw:  map[string]any{},
			want: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			creds := miniMaxClaimCredentials{raw: tt.raw}
			if got := creds.userID(); got != tt.want {
				t.Errorf("userID() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestResolveMiniMaxSiteExcludesAPIKeyProvider pins the provider isolation:
// the `minimax` provider is an API-key lane with no check-in streak, and
// resolving it to the Code sign-in API sent its connections to a site they
// do not belong to (AGENTS.md §3.A).
func TestResolveMiniMaxSiteExcludesAPIKeyProvider(t *testing.T) {
	tests := []struct {
		name     string
		provider string
		wantOK   bool
	}{
		{name: "the global Code provider resolves", provider: "minimax-code-global", wantOK: true},
		{name: "the China Code provider resolves", provider: "minimax-code", wantOK: true},
		{name: "the API-key provider does not resolve", provider: "minimax", wantOK: false},
		{name: "the China API-key provider does not resolve", provider: "minimax-cn", wantOK: false},
		{name: "another provider does not resolve", provider: "deepseek", wantOK: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, ok := resolveMiniMaxSite(tt.provider)
			if ok != tt.wantOK {
				t.Errorf("resolveMiniMaxSite(%q) ok = %v, want %v", tt.provider, ok, tt.wantOK)
			}
		})
	}
}

// TestMiniMaxClaimAuthRenewPersistsRotatedToken pins the persistence half:
// the rotated access token, the rotated refresh token and the expiry all
// land on the row, because a row whose expiry disagrees with its token is
// what the background refresher skips forever.
func TestMiniMaxClaimAuthRenewPersistsRotatedToken(t *testing.T) {
	repo := pgConnRepo(t)

	connID := "claim-refresh-persist"
	data := `{"accessToken":"old-access","apiKey":"old-access","refreshToken":"old-refresh"}`
	if err := repo.CreateProviderConnectionFull(connID, claimTestProvider, "oauth", "user@example.com", nil, data); err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	registerClaimStubRefresher(t, func(_ context.Context, p *oauth.Params) (*oauth.TokenResult, error) {
		if p.RefreshToken != "old-refresh" {
			t.Errorf("refresh token = %q, want the stored one", p.RefreshToken)
		}
		return &oauth.TokenResult{
			AccessToken:  "new-access",
			RefreshToken: "new-refresh",
			ExpiresIn:    43200,
		}, nil
	})

	conn, err := repo.GetProviderConnectionByID(connID)
	if err != nil || conn == nil {
		t.Fatalf("read connection: %v", err)
	}

	auth := newMiniMaxClaimAuth(repo, conn)
	if err := auth.renew(t.Context()); err != nil {
		t.Fatalf("renew: %v", err)
	}
	if got := auth.accessToken(); got != "new-access" {
		t.Errorf("access token = %q, want the refreshed one", got)
	}

	stored, err := repo.GetProviderConnectionByID(connID)
	if err != nil || stored == nil {
		t.Fatalf("re-read connection: %v", err)
	}
	raw := map[string]any{}
	if err := json.Unmarshal([]byte(stored.Data), &raw); err != nil {
		t.Fatalf("decode stored data: %v", err)
	}

	if got, _ := raw["accessToken"].(string); got != "new-access" {
		t.Errorf("stored accessToken = %q, want the refreshed one", got)
	}
	if got, _ := raw["refreshToken"].(string); got != "new-refresh" {
		t.Errorf("stored refreshToken = %q, want the rotated one", got)
	}
	if got, _ := raw["apiKey"].(string); got != "new-access" {
		t.Errorf("stored apiKey = %q, want the mirrored access token", got)
	}
	if got, _ := raw["expiresIn"].(float64); got != 43200 {
		t.Errorf("stored expiresIn = %v, want 43200", got)
	}
	expiresAt, _ := raw["expiresAt"].(string)
	if expiresAt == "" {
		t.Fatal("stored expiresAt is empty: the background refresher would skip this row forever")
	}
	parsed, err := time.Parse(time.RFC3339, expiresAt)
	if err != nil {
		t.Fatalf("stored expiresAt %q does not parse: %v", expiresAt, err)
	}
	if parsed.Before(time.Now().Add(31 * time.Minute)) {
		t.Errorf("stored expiresAt = %q, want roughly the 12h lifetime", expiresAt)
	}
}

// TestMiniMaxClaimAuthRenewAdoptsRotatedRefreshToken pins the single-use
// refresh token rule: the exchange spends the token the provider last handed
// out, not the one the caller's snapshot carried.
func TestMiniMaxClaimAuthRenewAdoptsRotatedRefreshToken(t *testing.T) {
	repo := pgConnRepo(t)

	connID := "claim-refresh-rotated"
	data := `{"accessToken":"old-access","refreshToken":"old-refresh"}`
	if err := repo.CreateProviderConnectionFull(connID, claimTestProvider, "oauth", "user@example.com", nil, data); err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	// A concurrent writer rotated the refresh token on the row after the
	// caller's snapshot was taken.
	rotated := `{"accessToken":"old-access","refreshToken":"newest-refresh"}`
	if err := repo.UpdateConnectionData(connID, rotated); err != nil {
		t.Fatalf("rotate the stored refresh token: %v", err)
	}

	registerClaimStubRefresher(t, func(_ context.Context, p *oauth.Params) (*oauth.TokenResult, error) {
		if p.RefreshToken != "newest-refresh" {
			t.Errorf("refresh token = %q, want the rotated one on the row", p.RefreshToken)
		}
		return &oauth.TokenResult{AccessToken: "new-access", ExpiresIn: 3600}, nil
	})

	conn, err := repo.GetProviderConnectionByID(connID)
	if err != nil || conn == nil {
		t.Fatalf("read connection: %v", err)
	}

	auth := newMiniMaxClaimAuth(repo, conn)
	// The snapshot deliberately carries the stale token.
	auth.creds = miniMaxClaimCredentials{raw: map[string]any{"refreshToken": "old-refresh"}}
	if err := auth.renew(t.Context()); err != nil {
		t.Fatalf("renew: %v", err)
	}
}

// TestMiniMaxClaimAuthRenewWithoutRefreshToken pins the refusal to spend a
// refresh that does not exist: there is nothing to exchange, and the caller
// must learn that rather than seeing an empty token.
func TestMiniMaxClaimAuthRenewWithoutRefreshToken(t *testing.T) {
	repo := pgConnRepo(t)

	connID := "claim-refresh-missing"
	data := `{"accessToken":"old-access"}`
	if err := repo.CreateProviderConnectionFull(connID, claimTestProvider, "oauth", "user@example.com", nil, data); err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	registerClaimStubRefresher(t, func(_ context.Context, _ *oauth.Params) (*oauth.TokenResult, error) {
		return &oauth.TokenResult{AccessToken: "new-access"}, nil
	})

	conn, err := repo.GetProviderConnectionByID(connID)
	if err != nil || conn == nil {
		t.Fatalf("read connection: %v", err)
	}

	auth := newMiniMaxClaimAuth(repo, conn)
	err = auth.renew(t.Context())
	if err == nil {
		t.Fatal("renew without a refresh token must fail")
	}
	if !strings.Contains(err.Error(), "refresh token") {
		t.Errorf("error = %v, want it to name the missing refresh token", err)
	}
}

// TestMiniMaxClaimAuthParkDeadGrant pins the terminal case: a grant the
// provider refuses for good parks the account, so the sweep stops spending
// a call on it and the dashboard shows that a re-login is needed.
func TestMiniMaxClaimAuthParkDeadGrant(t *testing.T) {
	repo := pgConnRepo(t)

	connID := "claim-refresh-dead"
	data := `{"accessToken":"old-access","refreshToken":"old-refresh"}`
	if err := repo.CreateProviderConnectionFull(connID, claimTestProvider, "oauth", "user@example.com", nil, data); err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	conn, err := repo.GetProviderConnectionByID(connID)
	if err != nil || conn == nil {
		t.Fatalf("read connection: %v", err)
	}

	auth := newMiniMaxClaimAuth(repo, conn)
	auth.parkDeadGrant(&providers.OAuthRefreshError{Status: http.StatusUnauthorized})

	stored, err := repo.GetProviderConnectionByID(connID)
	if err != nil || stored == nil {
		t.Fatalf("re-read connection: %v", err)
	}
	if stored.IsActive != 0 {
		t.Error("a dead grant must disable the account")
	}
}

// TestMiniMaxClaimAuthPrepareRefreshesExpiredToken pins the pre-read
// renewal: a row inside its expiry window is refreshed before the first
// call, so the account does not spend a refused round trip.
func TestMiniMaxClaimAuthPrepareRefreshesExpiredToken(t *testing.T) {
	repo := pgConnRepo(t)

	connID := "claim-refresh-prepare"
	expired := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	data := `{"accessToken":"old-access","refreshToken":"old-refresh","expiresAt":"` + expired + `"}`
	if err := repo.CreateProviderConnectionFull(connID, claimTestProvider, "oauth", "user@example.com", nil, data); err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	var refreshes atomic.Int32
	registerClaimStubRefresher(t, func(_ context.Context, _ *oauth.Params) (*oauth.TokenResult, error) {
		refreshes.Add(1)
		return &oauth.TokenResult{AccessToken: "new-access", ExpiresIn: 3600}, nil
	})

	conn, err := repo.GetProviderConnectionByID(connID)
	if err != nil || conn == nil {
		t.Fatalf("read connection: %v", err)
	}

	auth := newMiniMaxClaimAuth(repo, conn)
	auth.prepare(t.Context())

	if got := refreshes.Load(); got != 1 {
		t.Errorf("refreshes = %d, want 1", got)
	}
	if got := auth.accessToken(); got != "new-access" {
		t.Errorf("access token = %q, want the refreshed one", got)
	}
}

// TestMiniMaxClaimAuthPrepareSkipsLiveToken pins the other half: a token
// that is not inside its expiry window is not renewed, so the common case
// spends no refresh call.
func TestMiniMaxClaimAuthPrepareSkipsLiveToken(t *testing.T) {
	repo := pgConnRepo(t)

	connID := "claim-refresh-live"
	live := time.Now().Add(6 * time.Hour).UTC().Format(time.RFC3339)
	data := `{"accessToken":"old-access","refreshToken":"old-refresh","expiresAt":"` + live + `"}`
	if err := repo.CreateProviderConnectionFull(connID, claimTestProvider, "oauth", "user@example.com", nil, data); err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	var refreshes atomic.Int32
	registerClaimStubRefresher(t, func(_ context.Context, _ *oauth.Params) (*oauth.TokenResult, error) {
		refreshes.Add(1)
		return &oauth.TokenResult{AccessToken: "new-access", ExpiresIn: 3600}, nil
	})

	conn, err := repo.GetProviderConnectionByID(connID)
	if err != nil || conn == nil {
		t.Fatalf("read connection: %v", err)
	}

	auth := newMiniMaxClaimAuth(repo, conn)
	auth.prepare(t.Context())

	if got := refreshes.Load(); got != 0 {
		t.Errorf("refreshes = %d, want 0", got)
	}
	if got := auth.accessToken(); got != "old-access" {
		t.Errorf("access token = %q, want the stored one", got)
	}
}

// TestMiniMaxClaimStatusHandlerRefreshesRefusedSignIn pins the handler half:
// the tracker's status read renews a refused sign-in and answers with the
// real status, so the row stops offering a Claim button the claim path
// cannot reach.
func TestMiniMaxClaimStatusHandlerRefreshesRefusedSignIn(t *testing.T) {
	repo := pgConnRepo(t)

	connID := "claim-status-refresh"
	data := `{"accessToken":"old-access","refreshToken":"old-refresh","providerSpecificData":{"realUserID":"u-1"}}`
	if err := repo.CreateProviderConnectionFull(connID, "minimax-code-global", "oauth", "user@example.com", nil, data); err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	var refreshes atomic.Int32
	// The refresher is stubbed under the real provider id: the claim lane
	// resolves the provider through the alias table before asking the
	// registry for a refresher.
	previous := oauth.Get("minimax-code-global")
	oauth.Register("minimax-code-global", func(_ context.Context, _ *oauth.Params) (*oauth.TokenResult, error) {
		refreshes.Add(1)
		return &oauth.TokenResult{AccessToken: "new-access", ExpiresIn: 3600}, nil
	})
	t.Cleanup(func() {
		if previous != nil {
			oauth.Register("minimax-code-global", previous)
			return
		}
		oauth.Unregister("minimax-code-global")
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer new-access" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"statusInfo":{"code":0},"data":{"days":[{"is_today":true,"status":2,"day_no":2,"points":400}]}}`))
	}))
	t.Cleanup(srv.Close)

	restore := stubMiniMaxClaimSite(t, "minimax-code-global", srv.URL)
	defer restore()

	h := &DashboardHandler{Repo: repo}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/usage/"+connID+"/minimax-claim", nil)
	// The handler reads the connection id off the chi route context.
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("connectionId", connID)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))

	h.HandleGetMiniMaxClaimStatus(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", rec.Code, rec.Body.String())
	}
	if got := refreshes.Load(); got != 1 {
		t.Errorf("refreshes = %d, want 1", got)
	}
	if !strings.Contains(rec.Body.String(), `"todayStatus":2`) {
		t.Errorf("body = %s, want the ready-to-claim status", rec.Body.String())
	}
}
