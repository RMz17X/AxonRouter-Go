package dashboard

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"axonrouter/proxy/internal/db"
	"axonrouter/proxy/internal/models"
	"axonrouter/proxy/internal/providers"
	"axonrouter/proxy/internal/proxy/oauth"
)

// MiniMax Code credential refresh for the claim lane.
//
// The claim path used to present the stored access token as-is: it read
// `accessToken` off the row and called the sign-in API with it. MiniMax Code
// access tokens live about an hour, and nothing on that path ever renewed one,
// so the nightly sweep kept presenting a token that had expired and every
// sweep ended in "MiniMax Code sign-in refused (HTTP 401)". The quota route
// was self-healing — it refreshes and retries — which is exactly why the
// tracker showed credits while the claim button sat there failing.
//
// This file ports the quota route's half to the claim lane: a refused sign-in
// triggers one refresh, the refresh's rotated token is persisted, and the
// call is retried once with the fresh token.
//
// Two properties of MiniMax Code make the naive port wrong, and both are
// handled here rather than at the call site:
//
//   - The refresh token is SINGLE-USE and rotates on every exchange. Spending
//     a stale one answers invalid_grant and signs the account out for good.
//     The refresh therefore re-reads the row first and spends the token the
//     provider last handed out.
//   - The refresh grant is per site. `minimax-code` and `minimax-code-global`
//     are different accounts on different hosts, so a refresh never crosses
//     between them (AGENTS.md §3.A).

// miniMaxClaimRefreshTimeout bounds one refresh exchange. The token endpoint
// is a form post to a single host; anything slower than this is a dead
// network, not a slow one.
const miniMaxClaimRefreshTimeout = 20 * time.Second

// miniMaxClaimStatus is one account's check-in state, as the sign-in status
// endpoint reports it.
type miniMaxClaimStatus struct {
	todayStatus int
	dayNo       int
	points      int
	days        []any
}

// miniMaxClaimRewardResult is what one successful claim returned.
type miniMaxClaimRewardResult struct {
	points int
	dayNo  int
}

// miniMaxClaimCredentials is the token material one connection row carries.
type miniMaxClaimCredentials struct {
	raw      map[string]any
	access   string
	provider string
}

// miniMaxClaimCredentialsOf decodes the token material a connection row
// carries. A blob that will not decode yields empty credentials, which the
// caller reads as "nothing to present".
func miniMaxClaimCredentialsOf(conn *models.ProviderConnection) miniMaxClaimCredentials {
	creds := miniMaxClaimCredentials{}
	if conn == nil {
		return creds
	}
	creds.provider = conn.Provider
	if conn.Data != "" {
		_ = json.Unmarshal([]byte(conn.Data), &creds.raw)
	}
	creds.access, _, _ = usageCreds(creds.raw)
	return creds
}

// refreshToken reports the refresh token to spend, or "" when the connection
// carries none.
func (c miniMaxClaimCredentials) refreshToken() string {
	s, _ := c.raw["refreshToken"].(string)
	return strings.TrimSpace(s)
}

// userID reports the account's own id, which the signed account API wants in
// the query string.
func (c miniMaxClaimCredentials) userID() string {
	_, _, psd := usageCreds(c.raw)
	return firstNonEmptyStr(psdStr(psd, "realUserID", "real_user_id"))
}

// expired reports whether the stored access token is inside its expiry
// window. An absent or unparseable expiresAt answers false: "no expiry to
// trust" is not the same as "expired", and refusing the claim on a row whose
// expiry was never written would be worse than trying the token we have.
func (c miniMaxClaimCredentials) expired() bool {
	expiresAt, _ := c.raw["expiresAt"].(string)
	expiresAt = strings.TrimSpace(expiresAt)
	if expiresAt == "" {
		return false
	}
	ts, err := time.Parse(time.RFC3339, expiresAt)
	if err != nil {
		return false
	}
	return time.Now().After(ts.Add(-providers.RefreshLead(c.provider)))
}

// miniMaxClaimAuth presents the account API with an access token that is
// renewed when the sign-in is refused.
//
// MiniMax Code access tokens live about an hour, and the claim lane was the
// one path that presented a stored token without ever renewing it — so a
// sweep that ran more than an hour after the last renewal always failed with
// a refused sign-in. The authenticator closes that: a refusal triggers one
// exchange, the rotated token is persisted, and the call is retried once.
type miniMaxClaimAuth struct {
	repo  *db.Repo
	conn  *models.ProviderConnection
	creds miniMaxClaimCredentials
	// access is the token the next call presents.
	access string
	// renewalAttempted records that a renewal was already tried, so a
	// second refusal is reported rather than answered with another
	// exchange. One renewal per claim attempt is the budget: the refresh
	// token is single-use, and a second exchange of the same grant is
	// exactly what signs the account out.
	renewalAttempted bool
}

// newMiniMaxClaimAuth reads the connection's current token material.
func newMiniMaxClaimAuth(repo *db.Repo, conn *models.ProviderConnection) *miniMaxClaimAuth {
	auth := &miniMaxClaimAuth{repo: repo, conn: conn}
	if conn == nil {
		return auth
	}
	auth.creds = miniMaxClaimCredentialsOf(conn)
	auth.access = auth.creds.access
	return auth
}

// accessToken reports the token the next call presents.
func (a *miniMaxClaimAuth) accessToken() string { return a.access }

// userID reports the account's own id.
func (a *miniMaxClaimAuth) userID() string { return a.creds.userID() }

// prepare renews the token up front when the row says it is inside its
// expiry window.
//
// This is the cheap half of the repair: a MiniMax Code token is spent after
// about an hour and the sweep runs every twelve, so the pre-read refresh is
// the normal case, and it saves the account a wasted 401 round trip. The
// refusal retry in call() is the safety net for the rows whose expiry stamp
// was never written — which is exactly the state a row imported before the
// expiry was persisted sits in.
func (a *miniMaxClaimAuth) prepare(ctx context.Context) {
	if a.conn == nil || !a.creds.expired() {
		return
	}
	if err := a.renew(ctx); err != nil {
		log.Printf("[minimax-claim] Account %s (%s): pre-claim refresh failed: %v", a.conn.ID, a.conn.ID, err)
	}
}

// call runs fn with a live access token. A refused sign-in is answered with
// one refresh and one retry.
//
// The retry is once: a second refusal after a fresh token means the grant
// itself is gone, and spending the refresh token again would only tell us
// the same thing.
func miniMaxClaimCall[T any](ctx context.Context, a *miniMaxClaimAuth, fn func(access string) (T, error)) (T, error) {
	result, err := fn(a.accessToken())
	if err == nil || !accountRefused(err) || a.renewalAttempted {
		return result, err
	}
	if renewErr := a.renew(ctx); renewErr != nil {
		// The original refusal is the more useful error: it says what
		// upstream actually answered, while the refresh failure only says
		// why the retry did not happen.
		return result, err
	}
	return fn(a.accessToken())
}

// renew exchanges the connection's refresh token and writes the new access
// token, refresh token and expiry back to the row.
//
// The row is re-read immediately before the exchange: the refresh token is
// single-use, so a snapshot taken before a concurrent refresh (the quota
// panel, the background refresher) would spend a token the provider already
// consumed and get invalid_grant — which signs the account out rather than
// failing a request.
//
// The exchange runs under the connection's refresh lock, so the quota panel
// and the claim sweep cannot spend the same single-use token in one process.
func (a *miniMaxClaimAuth) renew(ctx context.Context) error {
	if a.repo == nil || a.conn == nil {
		return errors.New("no repository")
	}
	provider := providers.ResolveAlias(a.conn.Provider)
	if oauth.Get(provider) == nil {
		return fmt.Errorf("no refresher for %s", a.conn.Provider)
	}

	var access string
	err := oauth.WithRefreshLock(a.conn.ID, func() error {
		latest, err := a.repo.GetProviderConnectionByID(a.conn.ID)
		if err != nil {
			return fmt.Errorf("read connection %s: %w", a.conn.ID, err)
		}
		if latest == nil {
			return fmt.Errorf("connection %s not found", a.conn.ID)
		}
		stored := miniMaxClaimCredentialsOf(latest)
		refreshToken := stored.refreshToken()
		if refreshToken == "" {
			refreshToken = a.creds.refreshToken()
		}
		if refreshToken == "" {
			return fmt.Errorf("connection %s carries no refresh token", a.conn.ID)
		}

		result, err := oauth.Refresh(ctx, &oauth.Params{
			Client:       &http.Client{Timeout: miniMaxClaimRefreshTimeout},
			Provider:     provider,
			RefreshToken: refreshToken,
			AccessToken:  stored.access,
			Force:        true,
		})
		if err != nil {
			a.parkDeadGrant(err)
			return fmt.Errorf("refresh %s credentials: %w", a.conn.Provider, err)
		}
		if result == nil || result.AccessToken == "" {
			return fmt.Errorf("refresh %s credentials: no token returned", a.conn.Provider)
		}

		a.persist(stored.raw, result)
		access = result.AccessToken
		return nil
	})
	if err != nil {
		return err
	}
	a.access = access
	a.renewalAttempted = true
	return nil
}

// persist writes the rotated token material back to the row.
//
// The whole blob is rewritten rather than patched, so the row keeps the
// access token, the refresh token and the expiry in one write — a row whose
// expiry disagrees with its token is what makes the background refresher
// skip it forever.
//
// The apiKey is written too, and not only when it still equals the token we
// replaced: MiniMax Code's login writes the access token into BOTH fields,
// and the chat path presents apiKey (extractAPIKey prefers it). A row whose
// apiKey has drifted therefore keeps sending the dead token on every chat
// request — the claim lane is the one path that holds the fresh token, so it
// is the one path that can heal the copy.
func (a *miniMaxClaimAuth) persist(raw map[string]any, result *oauth.TokenResult) {
	if raw == nil {
		raw = map[string]any{}
	}
	prevAccess, _ := raw["accessToken"].(string)
	oauth.SyncMirroredAPIKey(raw, a.conn.Provider, prevAccess, result.AccessToken)
	raw["accessToken"] = result.AccessToken
	if result.RefreshToken != "" {
		raw["refreshToken"] = result.RefreshToken
	}
	if result.ExpiresIn > 0 {
		raw["expiresIn"] = result.ExpiresIn
		raw["expiresAt"] = time.Now().Add(time.Duration(result.ExpiresIn) * time.Second).UTC().Format(time.RFC3339)
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		log.Printf("[minimax-claim] Account %s (%s): marshal refreshed credentials failed: %v", a.conn.ID, a.conn.ID, err)
		return
	}
	if err := a.repo.UpdateConnectionData(a.conn.ID, string(encoded)); err != nil {
		log.Printf("[minimax-claim] Account %s (%s): persist refreshed credentials failed: %v", a.conn.ID, a.conn.ID, err)
	}
}

// parkDeadGrant disables an account whose refresh grant the provider refuses
// for good, so the sweep stops spending a call on it and the dashboard shows
// that a re-login is needed.
//
// Only a grant-dead failure parks the account. A 5xx or a transport blip
// leaves the connection active: nothing about it proves the sign-in is gone.
func (a *miniMaxClaimAuth) parkDeadGrant(refreshErr error) {
	if a.repo == nil || a.conn == nil || !providers.IsRefreshGrantDead(refreshErr) {
		return
	}
	status := 0
	var refreshErrType *providers.OAuthRefreshError
	if errors.As(refreshErr, &refreshErrType) {
		status = refreshErrType.Status
	}
	until, failures, err := a.repo.RecordConnectionOAuthFailure(a.conn.ID, status, refreshErr.Error())
	if err != nil {
		log.Printf("[minimax-claim] Account %s (%s): record dead oauth grant failed: %v", a.conn.ID, a.conn.ID, err)
		return
	}
	_ = a.repo.SetConnectionStatus(a.conn.ID, false)
	log.Printf("[minimax-claim] Account %s (%s): oauth grant dead, account disabled until %s (failures %d)",
		a.conn.ID, a.conn.ID, until.Format(time.RFC3339), failures)
}
