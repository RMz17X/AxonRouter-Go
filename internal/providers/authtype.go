package providers

import (
	"strings"
)

// The auth-type taxonomy.
//
// The dashboard, the stats path, the batch tester and the quota tracker all
// answer the same question — "what kind of credential does this connection
// carry?" — and they used to answer it four different ways. The stored value
// was compared literally against "apikey", "oauth", "cookie" and "token" in
// six different files, each with its own fallback, so a session-cookie
// connection fell through to "API Key" in one place and "OAuth" in another.
//
// This file is the one place that answers it. A connection's auth type is one
// of four kinds:
//
//	oauth    — an OAuth grant: the provider issues a token and the gateway
//	           refreshes it.
//	sessions — a web session: the credential is a browser session (a cookie,
//	           a session token), and the account behind it is what the
//	           operator owns. Lebrel's native lane and the web providers
//	           (gemini-web, grok-web, deepseek-web, claude-web, …) are
//	           sessions.
//	apikey   — a long-lived API key the operator pasted.
//	free     — no credential at all: the provider serves without one.
//
// The stored spellings are wider than the taxonomy: the registry and older
// rows say "apikey", "api_key", "cookie", "token", "access_token", "none",
// "compatible" and "" for what is really four kinds. NormalizeAuthType maps
// every one of them onto a kind, so a legacy row is counted and labelled
// like a fresh one without a data migration.
//
// The mapping is READ-TIME on purpose. A migration would rewrite every row
// in the operator's database to fix a label, and a crash halfway through
// would leave the rows in a state neither the old code nor the new one
// reads. Normalizing at every read point costs a map lookup and touches no
// stored data at all.
const (
	// AuthTypeOAuth is an OAuth grant.
	AuthTypeOAuth = "oauth"
	// AuthTypeSessions is a browser session / session-cookie connection.
	AuthTypeSessions = "sessions"
	// AuthTypeAPIKey is a pasted API key.
	AuthTypeAPIKey = "apikey"
	// AuthTypeFree is a provider that needs no credential.
	AuthTypeFree = "free"
)

// authTypeKinds is the closed set of kinds, in the order the dashboard
// renders them.
var authTypeKinds = []string{AuthTypeOAuth, AuthTypeSessions, AuthTypeAPIKey, AuthTypeFree}

// AuthTypeKinds returns the closed set of auth kinds.
//
// A copy is returned so a caller cannot mutate the shared slice.
func AuthTypeKinds() []string {
	out := make([]string, len(authTypeKinds))
	copy(out, authTypeKinds)
	return out
}

// storedAuthTypeKinds maps a stored authType onto its taxonomy kind.
//
// The key is the lowercased, underscore-stripped spelling: the registry is
// not consistent about "apikey" vs "api_key" vs "API Key", and a stored row
// written by an older build carries whichever spelling that build used.
var storedAuthTypeKinds = map[string]string{
	"oauth":         AuthTypeOAuth,
	"oauth2":        AuthTypeOAuth,
	"access_token":  AuthTypeOAuth,
	"accesstoken":   AuthTypeOAuth,
	"refresh_token": AuthTypeOAuth,
	"token_oauth":   AuthTypeOAuth,

	"sessions":      AuthTypeSessions,
	"session":       AuthTypeSessions,
	"cookie":        AuthTypeSessions,
	"token":         AuthTypeSessions,
	"session_token": AuthTypeSessions,
	"sessioncookie": AuthTypeSessions,
	"sessiocookie":  AuthTypeSessions,
	"webcookie":     AuthTypeSessions,
	"web_cookie":    AuthTypeSessions,
	"browser":       AuthTypeSessions,

	"apikey":     AuthTypeAPIKey,
	"api_key":    AuthTypeAPIKey,
	"key":        AuthTypeAPIKey,
	"bearer":     AuthTypeAPIKey,
	"api":        AuthTypeAPIKey,
	"compatible": AuthTypeAPIKey,
	"custom":     AuthTypeAPIKey,

	"none":  AuthTypeFree,
	"free":  AuthTypeFree,
	"empty": AuthTypeFree,
}

// NormalizeAuthType maps a stored authType onto its taxonomy kind.
//
// The empty string is a free provider, not an API key: a row with no
// authType belongs to a provider that needs no credential (the no-auth
// providers), and calling it an API key is what put "API Key" on a lebrel
// session account in the first place.
func NormalizeAuthType(stored string) string {
	key := strings.ToLower(strings.TrimSpace(stored))
	// No credential at all: the provider serves without one. Handled
	// before the table lookup because the empty string is the one spelling
	// the table cannot hold as a key.
	if key == "" {
		return AuthTypeFree
	}
	key = strings.ReplaceAll(key, "-", "_")
	key = strings.ReplaceAll(key, " ", "_")
	// "api key" and "api-key" both land on "api_key" above.
	if kind, ok := storedAuthTypeKinds[key]; ok {
		return kind
	}
	// A spelling this build has never seen: strip the separators and try
	// again, so "API-Key" and "apikey" are the same thing.
	compact := strings.ReplaceAll(key, "_", "")
	if kind, ok := storedAuthTypeKinds[compact]; ok {
		return kind
	}
	// Unknown: an API key is the safe reading. It is the kind the majority
	// of the registry carries, and a wrong label on an unknown provider is
	// less misleading than calling an unknown credential "free".
	return AuthTypeAPIKey
}

// AuthTypeLabel is the display label for a taxonomy kind.
//
// One vocabulary for every surface: the connection badge, the provider
// page, the stats filters and the quota tracker all read this, so a session
// connection is called "Session" everywhere and never "API Key" on one page
// and "OAuth" on another.
func AuthTypeLabel(kind string) string {
	switch NormalizeAuthType(kind) {
	case AuthTypeOAuth:
		return "OAuth"
	case AuthTypeSessions:
		return "Session"
	case AuthTypeFree:
		return "Free"
	default:
		return "API Key"
	}
}

// IsSessionAuthType reports whether a stored authType describes a session
// (browser session / session cookie) connection.
//
// The web providers and lebrel's native lane are sessions. A session
// connection must never fall back to the API-key treatment: the credential
// is a cookie, and the account behind it is what the operator owns.
func IsSessionAuthType(stored string) bool {
	return NormalizeAuthType(stored) == AuthTypeSessions
}

// AuthTypeLabelFor returns the display label for a stored authType.
func AuthTypeLabelFor(stored string) string {
	return AuthTypeLabel(NormalizeAuthType(stored))
}
