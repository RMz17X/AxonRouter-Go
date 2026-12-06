package chat

import (
	"sort"
	"sync"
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

// miniMaxBalanceRankCache keeps the solvent-account ranks one provider's
// snapshot produced, so the chat hot path pays for the balance query once
// every ten minutes instead of once a request: the snapshot table joins two
// thousand rows per provider, and the fallback loop would otherwise run that
// join on every completion. The claim sweep refreshes the underlying table
// every six hours, so a ten-minute cache trails it by nothing an operator can
// act on.
type miniMaxBalanceRankCache struct {
	mu           sync.Mutex
	ranks        map[string]map[string]int64
	expires      map[string]time.Time
	refreshingAt map[string]time.Time
}

const miniMaxBalanceRankTTL = 10 * time.Minute

// miniMaxBalanceRankRefreshThrottle bounds how often a cold or expired entry
// may trigger the balance query: concurrent callers inside this window serve
// the previous ranks instead of racing duplicate joins.
const miniMaxBalanceRankRefreshThrottle = 5 * time.Second

var miniMaxBalanceRanks = &miniMaxBalanceRankCache{
	ranks:        make(map[string]map[string]int64),
	expires:      make(map[string]time.Time),
	refreshingAt: make(map[string]time.Time),
}

// ranksFor returns the cached solvent ranks for provider, refreshing from the
// balance table when the entry has aged out. A failed query leaves the
// previous ranks in place and returns whatever the cache holds (possibly
// empty), so ordering degrades to the incoming order rather than erroring.
func (c *miniMaxBalanceRankCache) ranksFor(repo *db.Repo, provider string) map[string]int64 {
	if repo == nil || provider == "" {
		return nil
	}
	// Fast path: a fresh entry answers under a short read window and the
	// query never runs under the lock — a two-thousand-row join blocking
	// every concurrent completion on this provider would be the exact
	// bottleneck this cache exists to remove. A caller that finds the entry
	// expired marks the refresh attempt and runs the query outside the
	// lock; concurrent callers inside the throttle window serve the
	// previous ranks instead of racing duplicate joins.
	c.mu.Lock()
	if ranks, ok := c.ranks[provider]; ok && time.Now().Before(c.expires[provider]) {
		c.mu.Unlock()
		return ranks
	}
	if last := c.refreshingAt[provider]; !last.IsZero() && time.Since(last) < miniMaxBalanceRankRefreshThrottle {
		ranks := c.ranks[provider]
		c.mu.Unlock()
		return ranks
	}
	c.refreshingAt[provider] = time.Now()
	c.mu.Unlock()
	snaps, err := repo.MiniMaxBalanceSnapshots(provider, miniMaxBalanceSnapshotMaxAge)
	if err != nil {
		// Keep serving the previous ranks until the next tick; a database
		// hiccup must not reorder the queue by nothing.
		c.mu.Lock()
		defer c.mu.Unlock()
		if ranks, ok := c.ranks[provider]; ok {
			return ranks
		}
		return nil
	}
	ranks := make(map[string]int64, len(snaps))
	for _, s := range snaps {
		if s.Balance > 0 {
			ranks[s.ConnectionID] = s.Balance
		}
	}
	c.mu.Lock()
	c.ranks[provider] = ranks
	c.expires[provider] = time.Now().Add(miniMaxBalanceRankTTL)
	c.mu.Unlock()
	return ranks
}

// orderMiniMaxCandidatesByBalance moves the accounts the cached ranks know
// to be solvent ahead of the rest, richest first, and leaves every other
// connection in its incoming order behind them. Ties keep the incoming order
// (stable sort). A connection the ranks do not know, or one whose last read
// was zero, keeps its place — the snapshot is a hint, never a verdict; the
// upstream still decides who can pay.
func orderMiniMaxCandidatesByBalance(conns []*models.ProviderConnection, balance map[string]int64) []*models.ProviderConnection {
	if len(conns) == 0 || len(balance) == 0 {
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
