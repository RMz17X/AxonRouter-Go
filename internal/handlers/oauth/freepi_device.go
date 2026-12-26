package oauth

import (
	"context"
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"time"

	"axonrouter/proxy/internal/providers"
)

// free-pi sign-in — the same GitHub device flow the CLI runs
// (free-pi-cli 0.6.28 src/auth-flow.ts): POST /auth/github/device
// {poll_secret:true} answers {session_id, user_code, verification_uri[,
// _complete], interval, expires_in, poll_secret}, the operator approves in the
// browser, and POST /auth/token {session_id, poll_secret} answers either
// {status:"pending", retry_after?} or {token}. The gateway drives the identical
// pair of calls so a dashboard connection is minted exactly like a CLI sign-in.

// freePiAuthBase is a var so tests can point the flow at a local server.
var freePiAuthBase = "https://api.freepi.ai"

// freePiConsentVersion is the consent record the CLI submits before polling
// (CONSENT_VERSION "4" in free-pi-cli 0.6.28). The server refuses to hand out
// a token while the session has none — the live poll answers 403 "consent
// required before sign-in" without it.
const freePiConsentVersion = "4"

func freepiStart(ctx context.Context) (map[string]any, error) {
	resp, status, err := postJSON(ctx, freePiAuthBase+"/auth/github/device", map[string]any{"poll_secret": true}, nil)
	if err != nil {
		return nil, fmt.Errorf("free-pi sign-in start failed: %w", err)
	}
	if status == http.StatusForbidden {
		return nil, fmt.Errorf("free-pi sign-in refused: %s", refusalText(status, resp))
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("free-pi sign-in start failed (HTTP %d)", status)
	}
	sessionID := strVal(resp, "session_id")
	userCode := strVal(resp, "user_code")
	verificationURI := strVal(resp, "verification_uri")
	if sessionID == "" || userCode == "" || verificationURI == "" {
		return nil, fmt.Errorf("free-pi sign-in start returned an unexpected reply")
	}
	// Record consent for this session before anything polls — the CLI submits
	// it right after opening the browser (runDeviceLoginOnce), and the token
	// poll 403s without it. The operator's click on Sign in is the act; the
	// modal states what free-pi's consent covers.
	if _, cStatus, cerr := postJSON(ctx, freePiAuthBase+"/auth/consent", map[string]any{
		"session_id":      sessionID,
		"consent_version": freePiConsentVersion,
	}, nil); cerr != nil || cStatus < 200 || cStatus >= 300 {
		return nil, fmt.Errorf("free-pi consent submission failed (HTTP %d)", cStatus)
	}
	interval := 5
	if v, ok := resp["interval"].(float64); ok && v > 0 {
		interval = int(v)
	}
	out := map[string]any{
		// The generic device modal carries device_code + session back to
		// /api/oauth/device/poll verbatim, so the free-pi session id rides in
		// device_code and its poll_secret in session.
		"device_code":      sessionID,
		"session":          map[string]any{"session_id": sessionID, "poll_secret": strVal(resp, "poll_secret")},
		"user_code":        userCode,
		"verification_uri": verificationURI,
		"interval":         interval,
	}
	if v := strVal(resp, "verification_uri_complete"); v != "" {
		out["verification_uri_complete"] = v
	}
	if v, ok := resp["expires_in"].(float64); ok && v > 0 {
		out["expires_in"] = int(v)
	}
	return out, nil
}

// freepiConnectStart begins the browser sign-in — the CLI's default flow, and the
// only one that accepts every method free-pi offers: GitHub, Google or email are
// all chosen on the freepi.ai page the URL opens. The device flow next door is the
// GitHub-only fallback (what `--device-login` does).
//
//	POST /auth/connect/start {consent_version, client}  (x-freepi-signin-exp: 1)
//	  → {session_id, poll_secret, confirm_code, connect_url, expires_in, interval}
func freepiConnectStart(ctx context.Context) (map[string]any, error) {
	if cached, ok := freePiCachedSession(time.Now()); ok {
		return cached, nil
	}
	resp, status, err := postJSON(ctx, freePiAuthBase+"/auth/connect/start", map[string]any{
		"consent_version": freePiConsentVersion,
		"client":          map[string]any{"os": runtime.GOOS, "cli_version": providers.FreePiClientVersion},
	}, map[string]string{"x-freepi-signin-exp": "1"})
	if err != nil {
		return nil, fmt.Errorf("free-pi sign-in start failed: %w", err)
	}
	if status == http.StatusForbidden {
		return nil, fmt.Errorf("free-pi sign-in refused: %s", refusalText(status, resp))
	}
	if status == http.StatusTooManyRequests {
		return nil, fmt.Errorf("free-pi is rate-limiting this gateway's IP for sign-in (%s). "+
			"Wait %s, or paste a session token instead — that needs no sign-in",
			refusalText(status, resp), freePiRetryHint(resp))
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("free-pi sign-in start failed (HTTP %d)", status)
	}
	sessionID := strVal(resp, "session_id")
	connectURL := strVal(resp, "connect_url")
	if sessionID == "" || connectURL == "" {
		return nil, fmt.Errorf("free-pi sign-in start returned an unexpected reply")
	}
	interval := 5
	if v, ok := resp["interval"].(float64); ok && v > 0 {
		interval = int(v)
	}
	out := map[string]any{
		"device_code":      sessionID,
		"session":          map[string]any{"session_id": sessionID, "poll_secret": strVal(resp, "poll_secret"), "mode": "connect"},
		"verification_uri": connectURL,
		"interval":         interval,
	}
	// confirm_code is the short code the freepi.ai page may ask for; showing it
	// (and letting the modal copy it) is what the CLI's own prompt does.
	if cc := strVal(resp, "confirm_code"); cc != "" {
		out["user_code"] = cc
	}
	if v, ok := resp["expires_in"].(float64); ok && v > 0 {
		out["expires_in"] = int(v)
		storeFreePiSession(out, time.Duration(v)*time.Second, time.Now())
	}
	return out, nil
}

// freePiRetryHint turns whatever pacing a 429 carried into a sentence: the
// service's own retry_after_seconds when present, else a guess long enough to
// stop an operator clicking again.
func freePiRetryHint(resp map[string]any) string {
	if v, ok := resp["retry_after_seconds"].(float64); ok && v > 0 {
		return fmt.Sprintf("about %d seconds", int(v))
	}
	if s := strVal(resp, "clears_at"); s != "" {
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			if d := time.Until(t); d > 0 {
				return fmt.Sprintf("about %d minutes", int(d.Minutes())+1)
			}
		}
	}
	return "a few minutes"
}

func freepiPoll(ctx context.Context, code string, session map[string]any) (deviceTokens, error) {
	sessionID := strings.TrimSpace(code)
	if sessionID == "" {
		sessionID = strVal(session, "session_id")
	}
	if sessionID == "" {
		return deviceTokens{}, fmt.Errorf("missing free-pi session id; start the sign-in again")
	}
	body := map[string]any{"session_id": sessionID}
	if ps := strVal(session, "poll_secret"); ps != "" {
		body["poll_secret"] = ps
	}
	// The browser flow polls its own endpoint (the CLI's runConnectLogin passes
	// endpoint "/auth/connect/poll"); the GitHub device flow uses /auth/token.
	endpoint := "/auth/token"
	if strVal(session, "mode") == "connect" {
		endpoint = "/auth/connect/poll"
	}
	resp, status, err := postJSON(ctx, freePiAuthBase+endpoint, body, nil)
	if err != nil {
		// Transient network trouble: the CLI keeps polling through it, so the
		// dashboard should too rather than tearing the modal down.
		return deviceTokens{}, fmt.Errorf("pending: free-pi is not reachable right now")
	}

	if status == http.StatusOK {
		if token := strVal(resp, "token"); token != "" {
			// The session is spent: the next start must buy a new one.
			forgetFreePiSession()
			return freepiTokensFor(ctx, token), nil
		}
		// {status:"pending", retry_after?} — honour the server's pacing the way
		// the CLI's pollForToken raises waitSeconds from retry_after.
		t := deviceTokens{}
		if v, ok := resp["retry_after"].(float64); ok && v > 0 {
			t.interval = int(v)
		}
		return t, nil
	}

	switch {
	case status == http.StatusForbidden && strVal(resp, "code") == "denied",
		strVal(resp, "code") == "access_denied":
		// Every terminal verdict below spends the session: keeping it cached
		// would hand the same dead session back to every Connect click until
		// its clock expiry, and freepi answers each poll with expired or
		// already_used (the operator's 09:26 session reused at 09:45).
		forgetFreePiSession()
		return deviceTokens{}, fmt.Errorf("free-pi sign-in was denied. Start again and approve the request in the browser")
	case status == http.StatusForbidden && strings.Contains(strings.ToLower(strVal(resp, "message")), "consent"),
		strVal(resp, "code") == "consent_required":
		forgetFreePiSession()
		return deviceTokens{}, fmt.Errorf("free-pi did not record consent for this sign-in. Start the sign-in again")
	case status == http.StatusGone && strVal(resp, "code") == "expired",
		strVal(resp, "message") == "expired_token":
		forgetFreePiSession()
		return deviceTokens{}, fmt.Errorf("the free-pi sign-in code expired. Start the sign-in again")
	case status == http.StatusConflict && strVal(resp, "code") == "already_used":
		forgetFreePiSession()
		return deviceTokens{}, fmt.Errorf("the browser sign-in completed, but the reply was lost. Start the sign-in again")
	case status == http.StatusTooManyRequests || status >= 500:
		// Same policy as the CLI: back off and keep polling.
		return deviceTokens{}, fmt.Errorf("pending: free-pi is busy (HTTP %d), still trying", status)
	default:
		forgetFreePiSession()
		return deviceTokens{}, fmt.Errorf("free-pi sign-in failed (HTTP %d): %s", status, refusalText(status, resp))
	}
}

// freepiTokensFor validates the freshly minted JWT against /me — the same call
// the CLI makes right after sign-in — and takes the account handle as the
// connection identity, so a re-login updates the operator's existing row
// instead of piling up credential-hash duplicates.
func freepiTokensFor(parent context.Context, token string) deviceTokens {
	t := deviceTokens{access: token}
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	if me, status, err := getJSON(ctx, freePiAuthBase+"/me", map[string]string{
		"Authorization": "Bearer " + token,
		"Accept":        "application/json",
	}); err == nil && status == http.StatusOK {
		if handle := strVal(me, "handle"); handle != "" {
			t.email = handle
		}
		if tier := strVal(me, "tier"); tier != "" {
			t.name = tier
		}
	}
	return t
}

// refusalText renders the refusal body the way the CLI's failureText does:
// the server's own message when it carries one, else a generic line.
func refusalText(status int, resp map[string]any) string {
	if msg := strVal(resp, "message"); msg != "" {
		return msg
	}
	return fmt.Sprintf("HTTP %d", status)
}
