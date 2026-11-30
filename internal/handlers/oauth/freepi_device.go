package oauth

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"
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
	resp, status, err := postJSON(ctx, freePiAuthBase+"/auth/token", body, nil)
	if err != nil {
		// Transient network trouble: the CLI keeps polling through it, so the
		// dashboard should too rather than tearing the modal down.
		return deviceTokens{}, fmt.Errorf("pending: free-pi is not reachable right now")
	}

	if status == http.StatusOK {
		if token := strVal(resp, "token"); token != "" {
			return freepiTokensFor(token), nil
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
		return deviceTokens{}, fmt.Errorf("free-pi sign-in was denied. Start again and approve the request in the browser")
	case status == http.StatusForbidden && strings.Contains(strings.ToLower(strVal(resp, "message")), "consent"),
		strVal(resp, "code") == "consent_required":
		return deviceTokens{}, fmt.Errorf("free-pi did not record consent for this sign-in. Start the sign-in again")
	case status == http.StatusGone && strVal(resp, "code") == "expired",
		strVal(resp, "message") == "expired_token":
		return deviceTokens{}, fmt.Errorf("the free-pi sign-in code expired. Start the sign-in again")
	case status == http.StatusConflict && strVal(resp, "code") == "already_used":
		return deviceTokens{}, fmt.Errorf("the browser sign-in completed, but the reply was lost. Start the sign-in again")
	case status == http.StatusTooManyRequests || status >= 500:
		// Same policy as the CLI: back off and keep polling.
		return deviceTokens{}, fmt.Errorf("pending: free-pi is busy (HTTP %d), still trying", status)
	default:
		return deviceTokens{}, fmt.Errorf("free-pi sign-in failed (HTTP %d): %s", status, refusalText(status, resp))
	}
}

// freepiTokensFor validates the freshly minted JWT against /me — the same call
// the CLI makes right after sign-in — and takes the account handle as the
// connection identity, so a re-login updates the operator's existing row
// instead of piling up credential-hash duplicates.
func freepiTokensFor(token string) deviceTokens {
	t := deviceTokens{access: token}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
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
