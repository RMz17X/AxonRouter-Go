package chat

import (
	"sort"
	"time"

	"axonrouter/proxy/internal/db"
	"axonrouter/proxy/internal/models"
)

// miniMaxBalanceSnapshotMaxAge bounds how stale a credits snapshot may be
// before it stops ordering chat candidates — the same bound the video lane
// applies. Credits move with every paid call, so an old snapshot is ignored
// rather than trusted.
const miniMaxBalanceSnapshotMaxAge = 24 * time.Hour

// minimaxBalanceOrderedProviders reports whether a provider's chat candidates
// are ordered by the credits snapshot. The MiniMax Code lanes bill per
// account: the same model can answer "insufficient balance (1008)" on an
// empty account while a 7,000-credit account sits untried behind rotation.
// The video lane has ordered by this snapshot since it shipped; chat now
// rides the same evidence.
func minimaxBalanceOrderedProviders() map[string]bool {
	return map[string]bool{
		"minimax-code":        true,
		"minimax-code-global": true,
	}
}

// orderMiniMaxCandidatesByBalance moves the accounts a fresh credits
// snapshot knows to be solvent ahead of the rest, richest first, and leaves
// every other connection in its incoming order behind them. Ties keep the
// incoming order (stable sort). A connection the snapshot does not know, or
// one whose last read was zero, keeps its place — the snapshot is a hint,
// never a verdict; the upstream still decides who can pay.
func orderMiniMaxCandidatesByBalance(conns []*models.ProviderConnection, snaps []db.MiniMaxBalanceState) []*models.ProviderConnection {
	if len(conns) == 0 || len(snaps) == 0 {
		return conns
	}
	balance := make(map[string]int64, len(snaps))
	for _, s := range snaps {
		if s.Balance > 0 {
			balance[s.ConnectionID] = s.Balance
		}
	}
	if len(balance) == 0 {
		return conns
	}
	type ranked struct {
		conn    *models.ProviderConnection
		balance int64
	}
	var solvent []ranked
	rest := make([]*models.ProviderConnection, 0, len(conns))
	for _, c := range conns {
		if c == nil {
			continue
		}
		if b, ok := balance[c.ID]; ok {
			solvent = append(solvent, ranked{conn: c, balance: b})
		} else {
			rest = append(rest, c)
		}
	}
	if len(solvent) == 0 {
		return conns
	}
	sort.SliceStable(solvent, func(i, j int) bool {
		if solvent[i].balance != solvent[j].balance {
			return solvent[i].balance > solvent[j].balance
		}
		return false
	})
	out := make([]*models.ProviderConnection, 0, len(conns))
	for _, r := range solvent {
		out = append(out, r.conn)
	}
	return append(out, rest...)
}
