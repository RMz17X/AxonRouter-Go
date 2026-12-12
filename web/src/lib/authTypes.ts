// The auth-type taxonomy, mirrored from the Go backend.
//
// The dashboard, the stats path and the quota tracker all answer the same
// question — "what kind of credential does this connection carry?" — and they
// used to answer it four different ways. The stored value was compared
// literally against "apikey", "oauth", "cookie" and "token" in six different
// files, each with its own fallback, so a session-cookie connection fell
// through to "API Key" in one place and "OAuth" in another.
//
// This file is the one place that answers it. A connection's auth type is one
// of four kinds:
//
//   oauth    — an OAuth grant: the provider issues a token and the gateway
//              refreshes it.
//   sessions — a web session: the credential is a browser session (a cookie,
//              a session token), and the account behind it is what the
//              operator owns. Lebrel's native lane and the web providers
//              (gemini-web, grok-web, deepseek-web, claude-web, …) are
//              sessions.
//   apikey   — a long-lived API key the operator pasted.
//   free     — no credential at all: the provider serves without one.
//
// The stored spellings are wider than the taxonomy: the registry and older
// rows say "apikey", "api_key", "cookie", "token", "access_token", "none",
// "compatible" and "" for what is really four kinds. normalizeAuthType maps
// every one of them onto a kind, so a legacy row is counted and labelled
// like a fresh one without a data migration.
//
// The mapping is READ-TIME on purpose. A migration would rewrite every row
// in the operator's database to fix a label, and a crash halfway through
// would leave the rows in a state neither the old code nor the new one
// reads. Normalizing at every read point costs a map lookup and touches no
// stored data at all.
//
// This is a mirror, not a second taxonomy: internal/providers/authtype.go is
// the source of truth and the two must agree. A surface that invents its own
// label is exactly how a session provider ends up called "API Key" on one
// page and "OAuth" on another, so every badge, title and filter reads this
// file instead of spelling the comparison out again.

export type AuthTypeKind = 'oauth' | 'sessions' | 'apikey' | 'free'

/** The closed set of kinds, in the order the dashboard renders them. */
export const AUTH_TYPE_KINDS: AuthTypeKind[] = ['oauth', 'sessions', 'apikey', 'free']

// Stored authType spellings mapped onto their taxonomy kind.
//
// The key is the lowercased, underscore-stripped spelling: the registry is
// not consistent about "apikey" vs "api_key" vs "API Key", and a stored row
// written by an older build carries whichever spelling that build used.
const STORED_AUTH_TYPE_KINDS: Record<string, AuthTypeKind> = {
  oauth: 'oauth',
  oauth2: 'oauth',
  access_token: 'oauth',
  accesstoken: 'oauth',
  refresh_token: 'oauth',
  token_oauth: 'oauth',

  sessions: 'sessions',
  session: 'sessions',
  cookie: 'sessions',
  token: 'sessions',
  session_token: 'sessions',
  sessioncookie: 'sessions',
  // The Go mirror spells this one "sessiocookie"; both spellings are
  // accepted here so a row written by either build normalizes the same way.
  sessiocookie: 'sessions',
  webcookie: 'sessions',
  web_cookie: 'sessions',
  browser: 'sessions',

  apikey: 'apikey',
  api_key: 'apikey',
  key: 'apikey',
  bearer: 'apikey',
  api: 'apikey',
  compatible: 'apikey',
  custom: 'apikey',

  none: 'free',
  free: 'free',
  empty: 'free',
}

// normalizeAuthType maps a stored authType onto its taxonomy kind.
//
// The empty string is a free provider, not an API key: a row with no
// authType belongs to a provider that needs no credential, and calling it an
// API key is what put "API Key" on a lebrel session account in the first
// place.
export function normalizeAuthType(stored: string | null | undefined): AuthTypeKind {
  const raw = (stored ?? '').trim().toLowerCase()
  if (!raw) return 'free'
  const key = raw.replace(/-/g, '_').replace(/ /g, '_')
  const direct = STORED_AUTH_TYPE_KINDS[key]
  if (direct) return direct
  // A spelling this build has never seen: strip the separators and try
  // again, so "API-Key" and "apikey" are the same thing.
  const compact = STORED_AUTH_TYPE_KINDS[key.replace(/_/g, '')]
  if (compact) return compact
  // Unknown: an API key is the safe reading. It is the kind the majority
  // of the registry carries, and a wrong label on an unknown provider is
  // less misleading than calling an unknown credential "free".
  return 'apikey'
}

// authTypeLabel is the display label for a taxonomy kind.
//
// One vocabulary for every surface: the connection badge, the provider page,
// the stats filters and the quota tracker all read this, so a session
// connection is called "Session" everywhere and never "API Key" on one page
// and "OAuth" on another.
export function authTypeLabel(kind: AuthTypeKind): string {
  switch (kind) {
    case 'oauth':
      return 'OAuth'
    case 'sessions':
      return 'Session'
    case 'free':
      return 'Free'
    default:
      return 'API Key'
  }
}

// authTypeLabelFor returns the display label for a stored authType.
export function authTypeLabelFor(stored: string | null | undefined): string {
  return authTypeLabel(normalizeAuthType(stored))
}

// isSessionAuthType reports whether a stored authType describes a session
// (browser session / session cookie) connection.
//
// The web providers and lebrel's native lane are sessions. A session
// connection must never fall back to the API-key treatment: the credential
// is a cookie, and the account behind it is what the operator owns.
export function isSessionAuthType(stored: string | null | undefined): boolean {
  return normalizeAuthType(stored) === 'sessions'
}

// The title a connection row falls back to when it carries neither a name
// nor an email.
//
// The row is an account, not a key: the operator owns the session behind it.
// The wording follows the kind, so a session account never reads as a
// key slot.
const AUTH_TYPE_TITLES: Record<AuthTypeKind, string> = {
  oauth: 'OAuth Account',
  sessions: 'Session Account',
  apikey: 'API Key Slot',
  free: 'Free Access',
}

// authTypeTitleFor returns the fallback title for a stored authType.
export function authTypeTitleFor(stored: string | null | undefined): string {
  return AUTH_TYPE_TITLES[normalizeAuthType(stored)]
}
