package lebrel

import (
	"strings"
	"time"
)

// The session freshness marker.
//
// A session cookie is only as good as the moment it was issued, and the
// gateway has two sources of cookies for one account: the re-login it does
// itself when the upstream refuses a session, and the Collector's refresh
// that arrives through the machine sync. Without a marker there is nothing
// to compare, so the merge that keeps a fresh cookie from being replaced by
// a stale one has no rule to follow.
//
// The marker is a timestamp and nothing else. It carries no credential, and
// the dashboard and the stats read the accounts' markers as counts, never as
// values.
const (
	// SessionUpdatedAtField is the JSON field the freshness marker travels
	// in. It sits next to the cookie it describes, in the same account
	// entry of the connection row.
	SessionUpdatedAtField = "sessionUpdatedAt"
	// DeadAtField is the JSON field the death mark travels in.
	DeadAtField = "deadAt"
)

// SessionMarker renders the freshness marker for a moment.
//
// The marker is RFC 3339 in UTC, and it is rendered without a fractional
// part: the marker says WHEN a cookie was issued, and a second is enough to
// order two cookies. A zero moment has no marker at all — there was no
// session to time.
func SessionMarker(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return at.UTC().Format(time.RFC3339)
}

// sessionMarkerTime reads a marker back into a moment.
//
// An empty marker is the oldest of all: it says "no session was ever timed
// here", not "a session from the epoch". A marker that does not parse is
// read the same way — an unreadable marker must never win a merge, because
// winning would replace a cookie the gateway timed with one of unknown age.
func sessionMarkerTime(marker string) time.Time {
	trimmed := strings.TrimSpace(marker)
	if trimmed == "" {
		return time.Time{}
	}
	parsed, err := time.Parse(time.RFC3339Nano, trimmed)
	if err != nil {
		parsed, err = time.Parse(time.RFC3339, trimmed)
		if err != nil {
			return time.Time{}
		}
	}
	return parsed.UTC()
}

// MarkerTime reads a freshness marker back into a moment.
//
// It is the exported form of the reader, for the merge rules that live
// outside this package. An empty or unreadable marker is the zero moment:
// the oldest of all.
func MarkerTime(marker string) time.Time {
	return sessionMarkerTime(marker)
}

// NewerMarker returns whichever of two markers was written later.
//
// An empty marker is the oldest of all: it says "nothing was marked here",
// not "marked at the epoch". A marker that does not parse is treated the
// same way, so an unreadable mark can never win.
func NewerMarker(a, b string) string {
	at, bt := sessionMarkerTime(a), sessionMarkerTime(b)
	switch {
	case bt.IsZero():
		return a
	case at.IsZero():
		return b
	case bt.After(at):
		return b
	default:
		return a
	}
}

// NewerSession reports whether a's session is strictly newer than b's.
//
// The comparison is on the freshness marker alone. Two accounts with the
// same marker are the same age, and neither is newer than the other — the
// caller decides the tie.
func NewerSession(a, b Account) bool {
	return sessionMarkerTime(a.SessionUpdatedAt).After(sessionMarkerTime(b.SessionUpdatedAt))
}

// MergeSession folds one account's session into another's.
//
// The fresher cookie wins, together with its marker; the rest of the
// account is the preferred one's. The rule exists so that a stored cookie
// the gateway renewed and timed is never rolled back to a source's cookie
// that does not say when it was issued.
//
// The cookie travels with its marker: a cookie without its marker would be
// an untimed cookie, and the next merge would treat it as the oldest.
func MergeSession(preferred, other Account) Account {
	if NewerSession(other, preferred) {
		preferred.Cookies = copyCookies(other.Cookies)
		preferred.SessionUpdatedAt = other.SessionUpdatedAt
	}
	return preferred
}

// copyCookies copies a cookie mapping.
//
// The pool hands out its accounts by value but shares the cookie maps, and a
// merge that writes one account's cookies into another must not leave the
// two sharing a map: a later renewal would rewrite the merged account's
// cookie too.
func copyCookies(cookies map[string]string) map[string]string {
	if len(cookies) == 0 {
		return nil
	}
	out := make(map[string]string, len(cookies))
	for name, value := range cookies {
		out[name] = value
	}
	return out
}

// PoolStats is what one pool's accounts look like to the dashboard.
//
// It is counts and nothing else: no account, no email, no cookie. The
// dashboard and the provider stats read this and never the pool itself, so
// a credential cannot reach a response through them.
type PoolStats struct {
	// Total is how many accounts the pool holds.
	Total int `json:"total"`
	// Connected is how many accounts can serve right now: they have
	// turns left today and they are not dead.
	Connected int `json:"connected"`
	// Exhausted is how many accounts spent their daily allowance.
	Exhausted int `json:"exhausted"`
	// Dead is how many accounts are marked dead.
	Dead int `json:"dead"`
}

// Stats reads a pool's accounts as counts.
//
// A dead account is not connected: its session is the one the upstream
// refused and its renewal failed, so the turns it still holds cannot be
// spent. Counting it as connected would tell the operator a pool of dead
// accounts is a working pool.
func Stats(accounts []Account, now time.Time) PoolStats {
	stats := PoolStats{Total: len(accounts)}
	for i := range accounts {
		if accounts[i].IsDead() {
			stats.Dead++
			continue
		}
		if accounts[i].Exhausted(now) {
			stats.Exhausted++
			continue
		}
		stats.Connected++
	}
	return stats
}

// DeadCount returns how many of the accounts are marked dead.
//
// It is the count the dashboard and the stats read: a number, never an
// account and never a credential.
func DeadCount(accounts []Account) int {
	count := 0
	for i := range accounts {
		if accounts[i].IsDead() {
			count++
		}
	}
	return count
}

// AliveCount returns how many accounts can serve right now.
//
// A dead account is not alive, and an exhausted one is not either: both
// hold turns that cannot be spent.
func AliveCount(accounts []Account, now time.Time) int {
	count := 0
	for i := range accounts {
		if accounts[i].IsDead() || accounts[i].Exhausted(now) {
			continue
		}
		count++
	}
	return count
}
