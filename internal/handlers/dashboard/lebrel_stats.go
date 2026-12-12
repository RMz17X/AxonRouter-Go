package dashboard

import (
	"time"

	"axonrouter/proxy/internal/lebrel"
	"axonrouter/proxy/internal/models"
	"axonrouter/proxy/internal/providers"
)

// The Lebrel session account behind one connection row.
//
// A native lebrel connection used to be a POOL: one row carried every
// session account, and the dashboard showed that row as "1 connection" while
// the operator owned thirty-five accounts. Every other provider's accounts
// are separate rows, and the selector, the rotation, the stats and the
// badges all work on rows — so the accounts became rows.
//
// The row IS the account now. This file is the reading side of that: it
// reads the account out of a row and renders the non-secret facts the
// dashboard shows.
//
// The counts are counts: no account, no email, no cookie ever leaves the
// row it is stored in.

// lebrelRowAccount reads the session account a native lebrel row carries, or
// reports that the row is not a native account row.
//
// A row that carries no account is a BRIDGE connection — the operator runs it
// themselves, with its own URL and key — and it is counted as the one
// connection it is.
//
// A row that carries an account WITHOUT a session cookie is a native account
// row whose account cannot serve: the caller decides what that means (the
// stats path leaves it out of the account count, the status path calls it
// unavailable).
func lebrelRowAccount(conn *models.ProviderConnection) (lebrel.Account, bool) {
	if conn == nil {
		return lebrel.Account{}, false
	}
	if providers.ResolveAlias(conn.Provider) != providers.LebrelID {
		return lebrel.Account{}, false
	}
	accounts := lebrelSyncStoredAccounts(conn)
	if len(accounts) == 0 {
		return lebrel.Account{}, false
	}
	return accounts[0], true
}

// lebrelRowSummary renders a native lebrel row's non-secret account facts.
//
// It is the sanitized payload's view of a session account: the address, how
// much of today's allowance is spent, when the session was issued, whether
// the account is dead, and when the allowance comes back.
//
// The account's CREDENTIALS are never read into the summary: the session
// cookie, the password and the inference key stay in the row they are stored
// in. The summary is built by the domain helper, which knows the difference.
func lebrelRowSummary(psd map[string]any) (map[string]any, bool) {
	accounts, err := lebrel.PoolAccountsFromConnData(psd)
	if err != nil || len(accounts) == 0 {
		return nil, false
	}
	summary := lebrel.AccountSummary(accounts[0], time.Now())
	out := map[string]any{}
	for _, field := range []string{
		"email", "turnsUsed", "turnsLimit", "imagesUsed", "imagesLimit",
		"day", "sessionUpdatedAt", "deadAt", "dead", "exhausted",
		"imagesExhausted", "resetAt",
	} {
		if v, ok := summary[field]; ok {
			out[field] = v
		}
	}
	return out, true
}

// lebrelRowStats reads a native lebrel row's account as counts.
//
// The dead count is what keeps the dashboard honest: an account whose session
// the upstream refused and whose renewal failed cannot serve, so it is not
// connected.
func lebrelRowStats(conn *models.ProviderConnection, now time.Time) lebrel.PoolStats {
	account, ok := lebrelRowAccount(conn)
	if !ok {
		return lebrel.PoolStats{}
	}
	return lebrel.Stats([]lebrel.Account{account}, now)
}
