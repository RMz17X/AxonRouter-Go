package dashboard

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"axonrouter/proxy/internal/log"
	"axonrouter/proxy/internal/models"
	"axonrouter/proxy/internal/providers"
	"axonrouter/proxy/internal/proxy/oauth"
)

// Credential refresh for GET /api/usage/{connectionId}, ported from upstream
// src/app/api/usage/[connectionId]/route.js (refreshAndUpdateCredentials + GET).
//
// Without it a connection whose access token aged out answers the quota API
// with 401/403 while chat traffic — which refreshes on its own path — keeps
// working. That is the report in #78 item 4: "quota API rejected the current
// token. Chat may still work." Upstream refreshes before the read and retries
// once when the provider reports an auth-expired message; this file ports both
// halves.
//
// Two deliberate differences from upstream:
//
//   - Upstream returns HTTP 401 with `Credential refresh failed: …` when the
//     pre-read refresh throws. The dashboard's request() helper treats a 401 as
//     a session logout, so a recoverable refresh failure would bounce the user
//     to the login page over a quota panel. The failure is surfaced as a quota
//     message on a 200 instead: the reading is empty either way, the page
//     renders, and the row states why.
//   - Upstream re-reads the row before refreshing because OpenAI rotates the
//     refresh token on every call and reusing a stale snapshot revokes the
//     session. That re-read is ported below (adoptStoredUsageCredentials): the
//     caller has already read the row once, and a writer that rotated the
//     token since — the 5-minute background refresher, an auto-ping — would
//     otherwise be answered with a token OpenAI has already revoked, which
//     logs the account out permanently.

// usageAuthExpiredPatterns mirrors upstream AUTH_EXPIRED_PATTERNS. A provider
// that reports an auth failure as a message rather than a status (Kiro answers
// a 401 with "Kiro quota API authentication expired. …") is only detectable
// through its wording.
var usageAuthExpiredPatterns = []string{"expired", "authentication", "unauthorized", "401", "re-authorize"}

// isAuthExpiredUsageMessage ports upstream isAuthExpiredMessage.
func isAuthExpiredUsageMessage(res usageResult) bool {
	if res.message == "" {
		return false
	}
	msg := strings.ToLower(res.message)
	for _, p := range usageAuthExpiredPatterns {
		if strings.Contains(msg, p) {
			return true
		}
	}
	return false
}

// usageCredentials is the mutable view of a connection's stored blob that a
// quota read and its refresh operate on.
type usageCredentials struct {
	// adoptedRefreshToken, when set, is token material read back from the row
	// immediately before the refresh; it wins over the snapshot's own value.
	adoptedRefreshToken string
	raw                 map[string]any
	provider            string
}

// accessToken reports the token a quota read must present. Kiro and other
// providers that store an OAuth token in apiKey are covered by the fallback.
func (c usageCredentials) accessToken() string {
	if s, _ := c.raw["accessToken"].(string); s != "" {
		return s
	}
	s, _ := c.raw["apiKey"].(string)
	return s
}

func (c usageCredentials) refreshToken() string {
	s, _ := c.raw["refreshToken"].(string)
	return s
}

// refreshTokenFor reports the refresh token to spend: the one stored on the
// row when that differs from the caller's snapshot, the snapshot otherwise.
func (c usageCredentials) refreshTokenFor() string {
	if adopted := c.adoptedRefreshToken; adopted != "" {
		return adopted
	}
	return c.refreshToken()
}

// needsRefresh ports upstream needsRefresh. An absent or unparseable expiresAt
// means "no expiry to trust" and answers false, so the expiry window is not the
// thing that rejects a Kiro connection whose awsDate expiresAt is in the past
// but whose token is still live.
func (c usageCredentials) needsRefresh() bool {
	expiresAt, _ := c.raw["expiresAt"].(string)
	if expiresAt = strings.TrimSpace(expiresAt); expiresAt == "" {
		return false
	}
	ts, err := time.Parse(time.RFC3339, expiresAt)
	if err != nil {
		return false
	}
	return time.Now().After(ts.Add(-providers.RefreshLead(c.provider)))
}

// isOAuth reports whether this connection carries refreshable credentials.
// Upstream gates its refresh on authType === "oauth"; an api_key provider has
// no refresh token to exchange.
func isUsageRefreshable(conn *models.ProviderConnection, raw map[string]any) bool {
	// Normalized, not literal: the same OAuth grant was stored as "oauth",
	// "access_token" or "refresh_token" depending on the build that wrote it.
	if conn == nil || providers.NormalizeAuthType(conn.AuthType) != providers.AuthTypeOAuth {
		return false
	}
	if conn.Data != "" && conn.IsActive == 0 {
		return false
	}
	if raw != nil {
		if status, _ := raw["status"].(string); strings.EqualFold(status, "disabled") || strings.EqualFold(status, "validation_required") {
			return false
		}
		if ts, _ := raw["testStatus"].(string); strings.EqualFold(ts, "disabled") {
			return false
		}
		if raw["disabledAt"] != nil {
			return false
		}
	}
	s, _ := raw["refreshToken"].(string)
	return strings.TrimSpace(s) != ""
}

// canAttemptRefresh reports whether this connection is worth spending a refresh
// call on at all. oauth.Refresh can only succeed for a provider with a
// registered refresher, and qoder has none — upstream's executor answers
// `async refreshCredentials() { return null; }` — so asking it is a guaranteed
// failure that logs on every panel open.
func canAttemptRefresh(conn *models.ProviderConnection, raw map[string]any) bool {
	return isUsageRefreshable(conn, raw) && oauth.Get(providers.ResolveAlias(conn.Provider)) != nil
}

// markDeadGrant records a refresh the provider refused in a way only a re-login
// can fix, so the dashboard shows the account as needing re-authorization
// instead of leaving it to surface as a warning nobody reads.
//
// Upstream's route throws on these (open-sse/services/tokenRefresh.js
// isUnrecoverableRefreshError), which surfaces as an HTTP 500 on the quota
// panel. Parking the account matches the chat path's existing treatment of a
// revoked grant and keeps the reading available, so the row still shows what
// the account has left while the badge says to re-authorize.
func (h *DashboardHandler) markDeadGrant(conn *models.ProviderConnection, refreshErr error) {
	if h.Repo == nil || !providers.IsRefreshGrantDead(refreshErr) {
		return
	}
	status := 0
	var refreshErrType *providers.OAuthRefreshError
	if errors.As(refreshErr, &refreshErrType) {
		status = refreshErrType.Status
	}
	until, failures, err := h.Repo.RecordConnectionOAuthFailure(conn.ID, status, refreshErr.Error())
	if err != nil {
		log.Warn("usage", "record dead oauth grant failed", "provider", conn.Provider, "conn", conn.ID, "error", err)
		return
	}
	_ = h.Repo.SetConnectionStatus(conn.ID, false)
	log.Warn("usage", "oauth grant dead, account disabled and re-authorize required",
		"provider", conn.Provider, "conn", conn.ID,
		"until", until.Format(time.RFC3339), "failures", failures)
}

// adoptStoredUsageCredentials re-reads the connection row and, when the stored
// refresh token differs from the caller's snapshot, carries the stored one so
// the refresh below spends the token the provider last handed out.
//
// OpenAI rotates the refresh token on every exchange and revokes the entire
// session when a rotated token is presented again, so a snapshot taken before
// a concurrent refresh would log the account out rather than renew it. A read
// that fails, or a row that carries no token, leaves the snapshot in place:
// this narrows what the refresh spends, it does not decide whether to refresh.
//
// The caller runs this inside the connection's refresh lock, so the row it
// reads is the row every other refresh path saw before it.
func (h *DashboardHandler) adoptStoredUsageCredentials(ctx context.Context, conn *models.ProviderConnection, creds usageCredentials) usageCredentials {
	stored, ok := h.storedUsageCredentials(conn)
	if !ok {
		return creds
	}
	if stored.refreshToken() == "" || stored.refreshToken() == creds.refreshToken() {
		return creds
	}
	log.Warn("usage", "adopting rotated refresh token from stored row",
		"provider", conn.Provider, "conn", conn.ID)
	creds.adoptedRefreshToken = stored.refreshToken()
	return creds
}

// storedUsageCredentials re-reads the connection row and decodes the token
// material it carries.
//
// A blob that will not decode, a row that is gone, or a read that fails
// yields ok=false, which the caller reads as "nothing newer stored".
func (h *DashboardHandler) storedUsageCredentials(conn *models.ProviderConnection) (usageCredentials, bool) {
	if h.Repo == nil || conn == nil || conn.ID == "" {
		return usageCredentials{}, false
	}
	latest, err := h.Repo.GetProviderConnectionByID(conn.ID)
	if err != nil || latest == nil {
		return usageCredentials{}, false
	}
	stored, err := latestStoredCredentials(latest)
	if err != nil {
		return usageCredentials{}, false
	}
	return stored, true
}

// latestStoredCredentials decodes the token material a freshly read row
// carries. A blob that will not decode yields empty credentials, which the
// caller reads as "nothing newer stored".
func latestStoredCredentials(latest *models.ProviderConnection) (usageCredentials, error) {
	creds := usageCredentials{provider: latest.Provider}
	if latest.Data == "" {
		return creds, nil
	}
	err := json.Unmarshal([]byte(latest.Data), &creds.raw)
	return creds, err
}

// usageRefreshOutcome is what one guarded refresh did, so the caller can tell a
// skipped refresh (no refresher registered) from a real failure.
type usageRefreshOutcome struct {
	attempted bool
	refreshed bool
	err       error
}

// runUsageRefresh performs one guarded refresh. It returns err only for a
// failure the caller should surface; a provider with no refresher is not an
// error, it is simply nothing to do.
//
// The whole read → exchange → persist sequence runs under the connection's
// refresh lock, the same lock chat, the claim sweep and the probe take. The
// refresh token is single-use: two paths exchanging it concurrently spend it
// twice, the loser gets invalid_grant, and a healthy account is bricked
// until the operator signs in again.
func (h *DashboardHandler) runUsageRefresh(ctx context.Context, conn *models.ProviderConnection, creds usageCredentials) usageRefreshOutcome {
	if !canAttemptRefresh(conn, creds.raw) {
		return usageRefreshOutcome{}
	}
	outcome := usageRefreshOutcome{}
	err := oauth.WithRefreshLock(conn.ID, func() error {
		adopted := h.adoptStoredUsageCredentials(ctx, conn, creds)
		result, rerr := h.refreshUsageCredentials(ctx, conn, adopted, nil)
		if rerr == nil {
			outcome = usageRefreshOutcome{attempted: true, refreshed: result != nil}
			return nil
		}
		retryResult, retryErr, retried := h.retryWithRotatedGrant(ctx, conn, adopted, rerr)
		if !retried {
			// The stored token IS the refused one: the grant itself is dead.
			h.markDeadGrant(conn, rerr)
			outcome = usageRefreshOutcome{attempted: true, err: rerr}
			return rerr
		}
		if retryErr == nil {
			outcome = usageRefreshOutcome{attempted: true, refreshed: retryResult != nil}
			return nil
		}
		// The retry was spent and refused too. Only a dead-grant refusal
		// proves the account needs a re-login; anything else is a blip.
		if providers.IsRefreshGrantDead(retryErr) {
			h.markDeadGrant(conn, retryErr)
		}
		outcome = usageRefreshOutcome{attempted: true, err: retryErr}
		return retryErr
	})
	if err != nil && outcome.err == nil {
		// The lock itself failed to run the body (it cannot, today — it only
		// forwards fn's error) — surface the error rather than losing it.
		outcome = usageRefreshOutcome{attempted: true, err: err}
	}
	return outcome
}

// retryWithRotatedGrant retries the exchange once when the provider refused
// the grant as dead AND the stored row now carries a different refresh token
// than the one just spent.
//
// That is the race the refresh lock closes: usage read the row, a locked
// path spent the token and persisted the rotated one, and usage then spent
// the token that was already gone. The refusal is about the token, not about
// the account, so the account must not be parked — the stored token is the
// live one and is worth one exchange.
//
// retried reports whether a retry was actually attempted; (nil, nil, false)
// means "no retry applies", and the caller treats the original error as a
// real dead grant.
func (h *DashboardHandler) retryWithRotatedGrant(ctx context.Context, conn *models.ProviderConnection, spent usageCredentials, refreshErr error) (*oauth.TokenResult, error, bool) {
	if !providers.IsRefreshGrantDead(refreshErr) {
		return nil, nil, false
	}
	stored, ok := h.storedUsageCredentials(conn)
	if !ok {
		return nil, nil, false
	}
	storedToken := stored.refreshToken()
	if storedToken == "" || storedToken == spent.refreshTokenFor() {
		return nil, nil, false
	}
	log.Warn("usage", "retrying refresh with the rotated stored token",
		"provider", conn.Provider, "conn", conn.ID)
	retryCreds := spent
	retryCreds.adoptedRefreshToken = storedToken
	result, err := h.refreshUsageCredentials(ctx, conn, retryCreds, nil)
	if err != nil {
		return nil, err, true
	}
	return result, nil, true
}

// refresh exchanges the refresh token and persists the rotated credentials.
// A nil result with a nil error means "nothing to refresh with" — no registered
// refresher, or a refused exchange — which callers treat as "keep the stored
// token and read with it", matching upstream's fallback when refreshCredentials
// returns nothing but an access token remains.
func (h *DashboardHandler) refreshUsageCredentials(ctx context.Context, conn *models.ProviderConnection, creds usageCredentials, client *http.Client) (*oauth.TokenResult, error) {
	if client == nil {
		// The usage handler threads the connection's own proxy client through
		// the context; a refresh must leave from the same egress as the read
		// that triggered it, not from the host's IP.
		if ctxClient, ok := ctx.Value(usageClientCtxKey{}).(*http.Client); ok && ctxClient != nil {
			client = ctxClient
		} else {
			client = &http.Client{Timeout: usageHTTPTimeout}
		}
	}
	psd, _ := creds.raw["providerSpecificData"].(map[string]any)
	result, err := oauth.Refresh(ctx, &oauth.Params{
		Client:               client,
		Provider:             providers.ResolveAlias(conn.Provider),
		RefreshToken:         creds.refreshTokenFor(),
		AccessToken:          creds.accessToken(),
		ProviderSpecificData: oauth.StringMap(psd),
		Force:                true,
	})
	if err != nil {
		return nil, fmt.Errorf("refresh %s credentials: %w", conn.Provider, err)
	}
	if result == nil || result.AccessToken == "" {
		return nil, nil
	}
	h.persistUsageTokens(conn, creds.raw, result)
	return result, nil
}

// persistUsageTokens stores the refreshed token material back on the row.
//
// The rotated tokens are written onto the row's CURRENT blob, not onto the
// caller's snapshot. The caller's snapshot was read before the refresh and
// may be missing fields a concurrent writer added meanwhile; rewriting the
// whole blob from that snapshot would drop them.
//
// The caller's snapshot is still updated with the token material, because the
// quota read that triggered this refresh presents its access token from that
// map and must send the fresh one, not the stale one.
//
// A row that cannot be read back falls back to the snapshot: writing the
// snapshot is worse than writing a stale blob, but not writing the rotated
// token at all is worse still.
func (h *DashboardHandler) persistUsageTokens(conn *models.ProviderConnection, raw map[string]any, result *oauth.TokenResult) {
	// Kiro writes its OAuth token into both fields on login (HandleKiroAPIKey,
	// HandleKiroImport), so apiKey mirrors accessToken there. Rotating only
	// accessToken would leave the stale copy in place for every reader that takes
	// apiKey. An api_key connection whose key differs from the OAuth token keeps
	// its own key — that one is not ours to overwrite.
	target := raw
	fromRow := false
	if stored, ok := h.storedUsageCredentials(conn); ok && stored.raw != nil {
		target = stored.raw
		fromRow = true
	}
	applyUsageTokenMaterial(target, conn.Provider, result)
	if fromRow && raw != nil {
		// The caller's own blob is a different map than the row's: it needs
		// the rotated token too, because the quota read presents its access
		// token from there.
		applyUsageTokenMaterial(raw, conn.Provider, result)
	}
	if encoded, err := json.Marshal(target); err == nil {
		_ = h.Repo.UpdateConnectionData(conn.ID, string(encoded))
	}
}

// applyUsageTokenMaterial writes the refreshed token material onto one blob.
//
// The apiKey mirror is synced first, against the access token that blob
// carried before the refresh: a Kiro-shaped blob keeps its apiKey in step
// with its accessToken, and an api_key connection whose key differs from the
// OAuth token keeps its own key.
func applyUsageTokenMaterial(target map[string]any, provider string, result *oauth.TokenResult) {
	if target == nil || result == nil {
		return
	}
	prevAccess, _ := target["accessToken"].(string)
	oauth.SyncMirroredAPIKey(target, provider, prevAccess, result.AccessToken)
	if result.AccessToken != "" {
		target["accessToken"] = result.AccessToken
	}
	if result.RefreshToken != "" {
		target["refreshToken"] = result.RefreshToken
	}
	if result.ExpiresIn > 0 {
		target["expiresIn"] = result.ExpiresIn
		target["expiresAt"] = time.Now().Add(time.Duration(result.ExpiresIn) * time.Second).UTC().Format(time.RFC3339)
	}
	if result.ProjectID != "" {
		target["projectId"] = result.ProjectID
	}
}
