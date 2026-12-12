package chat

import (
	"time"

	"axonrouter/proxy/internal/lebrel"
	"axonrouter/proxy/internal/models"
	"axonrouter/proxy/internal/providers"
)

// The Lebrel session account behind a connection row, and the selector's
// admission rule for it.
//
// A native lebrel connection is ONE session account: the pool used to live in
// a single row, and the accounts became rows so the dashboard could show one
// row per account and the selector could rotate over them.
//
// The row carries the same facts the pool carried — the turn counters, the
// session freshness marker and the death mark — so the selector can make the
// same admission decision the pool made (lebrel.Pool.Candidates): an account
// out of turns, dead or locked is not a candidate.
//
// The allowance resets at 00:00 UTC, so an exhausted account comes back on
// its own when the UTC day rolls over. Nothing is parked and nothing is
// disabled: the row stays selectable, and the counter that decides is the
// day's counter.

// lebrelAccountBlockedUntil reports whether a lebrel row's account must be
// skipped, and until when.
//
// It returns false for every row that is not a native lebrel account row —
// a bridge connection, and every other provider's rows are untouched.
//
// The returned instant is when the account becomes selectable again:
//
//   - an account that spent its daily chat allowance: the next UTC midnight,
//     because that is when the upstream resets the allowance.
//   - a DEAD account: no instant. A dead account needs a sync that carries
//     a session fresher than its death mark, and a timer cannot produce
//     that. The far-future instant says "not before a sync", so the
//     selector skips it without parking the row.
//
// A dead account is reported as blocked until the end of the world rather
// than until "now": the selector needs to know the row is not selectable,
// and the value is only read as a cooldown hint.
func lebrelAccountBlockedUntil(conn *models.ProviderConnection, now time.Time) (time.Time, bool) {
	if conn == nil || providers.ResolveAlias(conn.Provider) != providers.LebrelID {
		return time.Time{}, false
	}
	account, ok := lebrelConnAccount(conn)
	if !ok {
		// A bridge connection, or a row that carries no readable account:
		// nothing to decide here.
		return time.Time{}, false
	}
	if account.IsDead() {
		// A dead account comes back only when a sync brings a session
		// fresher than the death mark. The instant is the end of the world:
		// the row is skipped, and a sync clears the mark and makes it
		// selectable again.
		return time.Unix(1<<62, 0).UTC(), true
	}
	if account.Exhausted(now) {
		// The allowance resets at 00:00 UTC, exactly like the gateway's own
		// Account.RollDay, so the account is selectable again at the next
		// UTC midnight — not "in an hour".
		return lebrel.NextReset(now), true
	}
	return time.Time{}, false
}

// lebrelConnAccount reads the session account a lebrel row carries.
//
// It returns false for a row that carries no readable account, so a bridge
// connection is never mistaken for an account row.
func lebrelConnAccount(conn *models.ProviderConnection) (lebrel.Account, bool) {
	if conn == nil || conn.Data == "" {
		return lebrel.Account{}, false
	}
	account, ok := lebrel.DecodeRowAccount(conn.Data)
	if !ok {
		return lebrel.Account{}, false
	}
	return account, true
}
