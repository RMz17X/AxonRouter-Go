package oauth

import (
	"fmt"
	"strings"

	"axonrouter/proxy/internal/db"
)

// connectionDisplayName is the single naming rule for every OAuth-family
// connection: the account email when known, else an explicit user-supplied
// name, else the provider default. Naming accounts "Provider (name)" makes
// multi-account setups indistinguishable on the provider detail page, so the
// provider prefix is intentionally dropped here.
func connectionDisplayName(provider, name, email, fallback string) string {
	if email != "" {
		return email
	}
	if strings.TrimSpace(name) != "" {
		return name
	}
	if fallback != "" {
		return fallback
	}
	return provider
}

// freePiConnectionName is free-pi's naming rule: a human label, never the
// account handle. connectionDisplayName would otherwise store the freepi.ai
// handle from /me as the row's name, which surfaces as an email or a random
// username in the dashboard — free-pi accounts are labelled "free-pi",
// "free-pi 2", ... in the order they are connected instead.
func freePiConnectionName(repo *db.Repo, selfID string) string {
	const base = "free-pi"
	if repo == nil || repo.RawDB() == nil {
		return base
	}
	// The row being written is excluded, so a re-login keeps the number it
	// already holds instead of pushing every other account down one slot.
	rows, err := repo.Query("SELECT name FROM providerConnections WHERE provider = 'free-pi' AND id <> ?", selfID)
	if err != nil {
		return base
	}
	defer func() { _ = rows.Close() }()
	taken := make(map[string]bool, 4)
	for rows.Next() {
		var n string
		if rows.Scan(&n) == nil {
			taken[strings.TrimSpace(n)] = true
		}
	}
	return pickFreePiName(taken)
}

// pickFreePiName returns the first free label in the base, base 2, base 3
// series. Split out so the ordering is testable without a database.
func pickFreePiName(taken map[string]bool) string {
	const base = "free-pi"
	if !taken[base] {
		return base
	}
	for i := 2; i < 1000; i++ {
		candidate := fmt.Sprintf("%s %d", base, i)
		if !taken[candidate] {
			return candidate
		}
	}
	return base
}
