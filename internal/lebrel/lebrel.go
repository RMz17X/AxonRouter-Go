// Package lebrel is the native client for lebrel.ai.
//
// lebrel.ai has no free inference API: an inference key (`leb_live_…`) only
// spends prepaid credit, and a free account answers `402 insufficient_quota`.
// The free allowance — 20 chat turns per account per day, reset at 00:00 UTC —
// is reachable only through the session cookie on the encrypted web endpoint
// (`POST /api/chat/encrypted`, EHPB/HPKE transport).
//
// So the protocol this package speaks is three things:
//
//   - the Cap proof-of-work the signup path demands (pow.go). It is not part
//     of the chat path, but a proof is what a future signup needs, and the
//     solver is the part that is easy to get subtly wrong.
//   - the EHPB/HPKE encrypted transport (ehpb.go): X25519 ECDH, HKDF key
//     schedule, AES-256-GCM, a sealed request and a chunked sealed response.
//   - the account pool (pool.go) that owns the session cookies, rotates them
//     over the daily allowance and re-signs an expired session.
//
// The bridge this replaces was a Python process on the operator's machine
// holding the same pool and speaking plain OpenAI-compatible HTTP to whoever
// pointed at it. Nothing here changes the wire contract of that bridge: the
// model catalogue, the failure vocabulary and the system-message folding are
// the bridge's, and the gateway keeps them.
package lebrel

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// The upstream endpoints this client speaks.
const (
	// BaseURL is lebrel.ai's origin.
	BaseURL = "https://lebrel.ai"
	// APIBaseURL is the paid inference API. It is not used by the free
	// path — the free allowance is only reachable through the web
	// endpoint — but it is where the upstream answers a key probe.
	APIBaseURL = "https://api.lebrel.ai"

	// EncryptionPath serves the server's encryption metadata: the HPKE
	// public key and the key id.
	EncryptionPath = "/api/encryption"
	// ChatEncryptedPath is the encrypted web chat endpoint. It is the only
	// path that spends the free daily allowance.
	ChatEncryptedPath = "/api/chat/encrypted"
	// ModelsPath publishes the catalogue, one entry per model, stating
	// whether the free endpoint actually carries it.
	ModelsPath = "/api/models"
	// IdentityPath is the Clerk identity API the sign-in lives on.
	IdentityPath = "/api/identity"
	// FreeAllowancePath reports the account's remaining free turns.
	FreeAllowancePath = "/api/account/free-allowance"
	// ImagePath is the free picture endpoint. It spends the daily picture
	// allowance (20/day, separate from the chat turns) and answers with a
	// base64 data URI. It is plain JSON, unlike the encrypted chat path.
	ImagePath = "/api/hub/picture"
)

// SessionCookieName is the upstream's session cookie name.
//
// The account's session lives in this cookie; without it the account cannot
// spend the free allowance, because the inference key alone answers
// 402 insufficient_quota.
const SessionCookieName = "__Secure-lebrel_identity.session_token"

// sessionCookieNames are the upstream's session cookie names, in the order
// they are preferred.
var sessionCookieNames = []string{
	SessionCookieName,
	"lebrel_identity.session_token",
}

// UserAgent is the browser identity the upstream's web client presents.
const UserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 " +
	"(KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

// ModelPrefix is the namespace the upstream serves its free models under.
//
// Every model id the upstream publishes for the free tier starts with it.
// An id that merely CONTAINS it ("release-lebrel/…") is a release
// artifact, not a model id, so membership is decided on the prefix alone.
const ModelPrefix = "lebrel/"

// The models the upstream serves on the free endpoint.
//
// The free tier publishes no model list over the web endpoint, and the
// upstream's catalogue marks a model `selectable` only while its free window
// is open. These three are what the free allowance buys; which of them is
// actually selectable today is read from the upstream catalogue, not assumed.
const (
	// ModelDeepSeek is the model the free tier serves today.
	ModelDeepSeek = "lebrel/deepseek-v4.1-flash-uncensored"
	// ModelGLM is the second free model.
	ModelGLM = "lebrel/glm-5.3-flash-uncensored"
	// ModelQwen is the third free model.
	ModelQwen = "lebrel/qwen3.8-27b-uncensored"
)

// CatalogueModels lists the free-tier models in the order the upstream
// publishes them.
var CatalogueModels = []string{ModelDeepSeek, ModelGLM, ModelQwen}

// ModelImage is the image model the free picture endpoint serves.
//
// The picture endpoint takes no model: it has one engine. The id exists so the
// gateway can route `/v1/images/generations` requests and list the model in the
// dashboard, exactly like the other image providers. The wire model id the
// upstream receives is not this string — the endpoint ignores it.
const ModelImage = "lebrel/picture"

// MaxTokensLimit is the ceiling the upstream's chat endpoint accepts.
const MaxTokensLimit = 4096

// DefaultMaxTokens is the output budget a request without one gets.
const DefaultMaxTokens = 256

// ErrModelNotAllowed is returned when the upstream refuses the MODEL.
//
// It is a property of the model, not of the account: every account in the
// pool gets the same refusal, so retrying the next account only burns
// turns. The caller parks the model instead.
var ErrModelNotAllowed = errors.New("lebrel: the free endpoint does not serve this model")

// ErrSessionExpired is returned when the upstream refuses the SESSION.
//
// The account itself is fine — the cookie went stale — so the caller signs
// in again and retries once.
var ErrSessionExpired = errors.New("lebrel: the session expired")

// ErrAccountExhausted is returned when every account in the pool has spent
// its daily allowance.
var ErrAccountExhausted = errors.New("lebrel: every account is out of turns until the daily reset")

// ErrInsufficientCredit is returned when the upstream refuses the turn for
// lack of credit.
//
// It is a property of the ACCOUNT's balance, not of the session and not of
// the request: the account is alive, its cookie works, and a re-login would
// buy nothing. The caller parks the account until the daily reset and moves
// on to the next candidate — and the pool connection is never disabled
// because one account's balance is empty.
var ErrInsufficientCredit = errors.New("lebrel: the account has insufficient credit")

// ErrRequestRejected is returned when the upstream refuses the REQUEST.
//
// The upstream's agent route answers `agent_request_failed` for a request it
// will not accept — a turn it cannot read, a shape it does not carry. It is
// a property of the request, not of the account: every account in the pool
// gets the same refusal, because every account is asked the same question.
//
// The lane's own folding exists to keep requests out of this state (see
// NormalizeOpenAIMessages), but the refusal has to be handled when it does
// happen: the rotation stops on it, so one unanswerable request cannot walk
// the pool and spend its whole daily allowance, and the client is told what
// was refused.
var ErrRequestRejected = errors.New("lebrel: the upstream refused the request")

// UpstreamError is an upstream failure with the status the client should
// see.
type UpstreamError struct {
	// StatusCode is the HTTP status the upstream answered.
	StatusCode int
	// Code is the upstream's machine-readable error code, when it sent
	// one.
	Code string
	// Message is the upstream's human-readable error text.
	Message string
	// Body is the raw response body, capped.
	Body []byte
}

// Error implements the error interface.
func (e *UpstreamError) Error() string {
	msg := e.Message
	if msg == "" {
		msg = strings.TrimSpace(string(e.Body))
	}
	if msg == "" {
		msg = http.StatusText(e.StatusCode)
	}
	if e.Code != "" {
		return fmt.Sprintf("lebrel: %s (%s)", msg, e.Code)
	}
	return fmt.Sprintf("lebrel: %s", msg)
}

// Is lets errors.Is find the package's sentinels through an UpstreamError.
func (e *UpstreamError) Is(target error) bool {
	switch target {
	case ErrModelNotAllowed:
		// The refusal is recognized by its TEXT, not by its status.
		//
		// lebrel.ai answers `model_not_allowed` with HTTP 400 for a model
		// the free endpoint does not carry, so a status gate here would
		// never match. The bridge checks the text before the status for
		// the same reason, and then reports the refusal as a 404 — a
		// model failure, so a router parks the model instead of failing
		// every request and locking every account in the pool.
		return isModelRefusal(e.Code, e.Message, string(e.Body))
	case ErrInsufficientCredit:
		// The refusal is recognized by its TEXT, at any status: the
		// upstream answers an empty balance with 402, with 403, and with
		// wording that carries no code at all.
		return isCreditRefusal(e.Code, e.Message, string(e.Body))
	case ErrSessionExpired:
		// A credit refusal is NOT a session refusal, whatever the status
		// says. The upstream answers an empty balance with 403 as often
		// as with 402, and a 403 read as a dead session sends the lane
		// down the re-login path: it signs in again, the account still
		// has no credit, and the second refusal marks the account dead.
		// An account with an empty balance is alive — it comes back at
		// the daily reset — so the credit marker wins over the status.
		if isCreditRefusal(e.Code, e.Message, string(e.Body)) {
			return false
		}
		return e.StatusCode == http.StatusUnauthorized || e.StatusCode == http.StatusForbidden ||
			isSessionExpiry(e.Code, e.Message, string(e.Body))
	case ErrRequestRejected:
		return isRequestRefusal(e.Code, e.Message, string(e.Body))
	}
	return false
}

// isCreditRefusal reports whether the upstream refused the turn for lack of
// credit.
//
// The upstream's own wording is the marker, because the status is not
// dependable: the same refusal arrives as 402 and as 403 depending on the
// route that served it.
func isCreditRefusal(code, message, body string) bool {
	low := strings.ToLower(code + " " + message + " " + body)
	for _, marker := range []string{
		"insufficient credit",
		"insufficient balance",
		"insufficient_quota",
		"insufficient quota",
	} {
		if strings.Contains(low, marker) {
			return true
		}
	}
	return false
}

// isRequestRefusal reports whether the upstream refused the REQUEST.
//
// The upstream answers `agent_request_failed` for a request its agent route
// will not accept. The refusal is recognised by its TEXT, not by its status:
// the upstream uses 400 for refusals that are not about the model (the model
// refusal is `model_not_allowed`), so a status gate here would swallow every
// request refusal as well.
func isRequestRefusal(code, message, body string) bool {
	low := strings.ToLower(code + " " + message + " " + body)
	for _, marker := range []string{
		"agent_request_failed",
		"agent request could not be completed",
	} {
		if strings.Contains(low, marker) {
			return true
		}
	}
	return false
}

// isModelRefusal reports whether the upstream refused the MODEL.
//
// The upstream answers `model_not_allowed` for a model the free endpoint does
// not carry.
func isModelRefusal(code, message, body string) bool {
	low := strings.ToLower(code + " " + message + " " + body)
	return strings.Contains(low, "model_not_allowed") || strings.Contains(low, "model not allowed")
}

// isSessionExpiry reports whether the upstream refused the SESSION.
func isSessionExpiry(code, message, body string) bool {
	low := strings.ToLower(code + " " + message + " " + body)
	for _, marker := range []string{
		"unauthorized",
		"not authenticated",
		"signed out",
		"session expired",
		"invalid session",
		"sign in",
		"expired",
	} {
		if strings.Contains(low, marker) {
			return true
		}
	}
	return false
}

// sessionCookieHeader renders the Cookie header for a session mapping.
//
// It returns an empty string when the mapping carries no session cookie: an
// unauthenticated request is answered by the upstream with a refusal, and
// sending an empty Cookie header would look like a malformed request rather
// than a missing session.
//
// EVERY session cookie goes on the wire, joined with "; ". A hand-built
// Cookie header replaces the jar rather than merging with it, so sending
// only the first matching name silently drops the others — and the upstream
// authorises the encrypted endpoint with more than one cookie.
func sessionCookieHeader(cookies map[string]string) string {
	if sessionCookieValue(cookies) == "" {
		return ""
	}
	parts := make([]string, 0, len(cookies))
	for _, name := range sessionCookieNames {
		if value := cookies[name]; value != "" {
			parts = append(parts, name+"="+value)
		}
	}
	// A session cookie under a name the upstream may use later: the
	// session token's value is the one that decides whether the request
	// is authenticated, so a mapping carrying one under another name
	// still counts as having a session.
	for name, value := range cookies {
		if value == "" || !strings.Contains(name, "session_token") {
			continue
		}
		if !containsString(parts, name+"="+value) {
			parts = append(parts, name+"="+value)
		}
	}
	return strings.Join(parts, "; ")
}

// containsString reports whether parts holds the exact entry.
func containsString(parts []string, entry string) bool {
	for _, part := range parts {
		if part == entry {
			return true
		}
	}
	return false
}

// sessionCookieValue extracts the session cookie value from a mapping.
func sessionCookieValue(cookies map[string]string) string {
	for _, name := range sessionCookieNames {
		if value := cookies[name]; value != "" {
			return value
		}
	}
	for name, value := range cookies {
		if strings.Contains(name, "session_token") && value != "" {
			return value
		}
	}
	return ""
}

// randomHex renders n random bytes as hex.
func randomHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		// crypto/rand does not fail in practice, and a request id that
		// repeats is still a valid request id: the upstream keys the
		// response on the encrypted session, not on this value.
		return strings.Repeat("0", n*2)
	}
	return hex.EncodeToString(buf)
}
