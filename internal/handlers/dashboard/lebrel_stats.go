package dashboard

import (
	"time"

	"axonrouter/proxy/internal/lebrel"
	"axonrouter/proxy/internal/models"
	"axonrouter/proxy/internal/proxy/executor"
)

// The Lebrel pool's contribution to the provider stats.
//
// A native lebrel connection is a POOL of session accounts, not one
// credential: one row carries thirty-five accounts, and each of them is
// either working, out of turns, or dead.
//
// The dashboard-totals work counts those accounts rather than the row. This
// file is the lebrel half of that: it reads the pool out of the row and
// folds it into the counts, and it keeps a DEAD account out of the
// connected count.
//
// The counts are counts: no account, no email, no cookie ever leaves this
// file.

// lebrelPoolAccounts reads a native connection's pool out of its row.
//
// It returns nil for a connection that is not a native lebrel pool — a
// bridge connection, or a row of another provider.
func lebrelPoolAccounts(conn *models.ProviderConnection) []lebrel.Account {
	if conn == nil || conn.Provider != "lebrel" || conn.Data == "" {
		return nil
	}
	psd := dataMap(connDataMap(conn), "providerSpecificData")
	if psd == nil {
		return nil
	}
	accounts, err := executor.LebrelAccountsFromConnData(psd)
	if err != nil {
		return nil
	}
	return accounts
}

// lebrelPoolStats reads a native connection's pool as counts.
//
// The dead count is what keeps the dashboard honest: an account whose
// session the upstream refused and whose renewal failed cannot serve, so
// it is not connected.
func lebrelPoolStats(conn *models.ProviderConnection, now time.Time) lebrel.PoolStats {
	return lebrel.Stats(lebrelPoolAccounts(conn), now)
}

// lebrelPoolIsDead reports whether a native connection's pool holds no
// account that can serve.
//
// A pool whose accounts are all dead is not a working connection, and the
// stats must not count it as connected. A pool that is merely out of turns
// is a different thing: it comes back at 00:00 UTC.
func lebrelPoolIsDead(conn *models.ProviderConnection, now time.Time) bool {
	accounts := lebrelPoolAccounts(conn)
	if len(accounts) == 0 {
		return false
	}
	for i := range accounts {
		if !accounts[i].IsDead() {
			return false
		}
	}
	return true
}
