package auth

import (
	"crypto/subtle"
	"os"
	"strings"
)

// LebrelSyncTokenEnv names the environment variable that holds the token a
// machine sync caller presents to POST /api/providers/lebrel/sync.
//
// The variable is UNSET by default, and an unset variable disables the
// endpoint: there is no default token, no derived token, and no fallback to
// another credential. An install that never provisions one has no machine
// sync lane at all, which is the safe state — a sync endpoint that answers
// 401 by default cannot be probed for a working credential.
const LebrelSyncTokenEnv = "AXONROUTER_LEBREL_SYNC_TOKEN"

// LebrelSyncTokenHeader is the header the sync token travels in.
//
// It is a header of its own rather than the Authorization bearer or the CLI
// token header, because the sync caller is neither of those principals: it
// is a machine that holds one dedicated secret for exactly one route. A
// separate header keeps the two credential classes apart in the logs — a
// request that carried the sync token is recognisable as a sync request, and
// the CLI token keeps meaning "the local operator".
const LebrelSyncTokenHeader = "x-9r-sync-token"

// LebrelSyncToken returns the configured sync token, or an empty string when
// none is set.
//
// The value is trimmed: a token file written by an editor often carries a
// trailing newline, and a token that differs from the configured one by a
// newline is a token the operator did not mean to set.
func LebrelSyncToken() string {
	return strings.TrimSpace(os.Getenv(LebrelSyncTokenEnv))
}

// ValidLebrelSyncToken reports whether the presented value matches the
// configured sync token.
//
// The comparison is constant time (crypto/subtle), and the length is checked
// first so a wrong-length value cannot be distinguished by timing. Two
// properties are load-bearing here:
//
//   - An unset token matches NOTHING. Not an empty header, not the empty
//     string, not a whitespace-only value. The endpoint is disabled when the
//     variable is unset, and "disabled" has to mean unreachable rather than
//     "reachable by anyone who sends an empty header" — that would turn a
//     missing configuration into an open write door.
//   - A presented value that is empty never matches, even when the configured
//     token is somehow empty. The unset case returns before the comparison.
func ValidLebrelSyncToken(provided string) bool {
	expected := LebrelSyncToken()
	if expected == "" {
		return false
	}
	if provided == "" {
		return false
	}
	if len(provided) != len(expected) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(expected), []byte(provided)) == 1
}
