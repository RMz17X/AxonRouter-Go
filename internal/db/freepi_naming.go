package db

import (
	"fmt"
	"strings"
)

// FreePiConnectionName is free-pi's naming rule, shared by the sign-in flows
// and the manual "paste a session token" path so a connector sees one series
// whichever door it came through: "free-pi", "free-pi 2", "free-pi 3", …
//
// The account handle is deliberately not used. It anchors the row's identity
// (a re-login updates the existing connection), but as a dashboard label it
// reads as an email address or a random username.
func (r *Repo) FreePiConnectionName(selfID string) string {
	const base = "free-pi"
	if r == nil || r.RawDB() == nil {
		return base
	}
	// The row being written is excluded, so a re-login keeps the number it
	// already holds instead of pushing every other account down one slot.
	rows, err := r.Query("SELECT name FROM providerConnections WHERE provider = 'free-pi' AND id <> ?", selfID)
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
