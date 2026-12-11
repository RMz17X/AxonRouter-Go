package lebrel

import (
	"sync"
	"time"
)

// Pool is the account pool: the session accounts, their turn counters and
// the per-account locks.
//
// The pool is what the bridge's `AccountPool` was, minus the file: the
// credentials live in the gateway's connection row, so the counters live
// there too and a restart does not hand the same 20 turns out twice.
//
// A Pool is safe for concurrent use. The rotation state is behind one mutex:
// the pool is small (tens of accounts) and every request takes it once.
type Pool struct {
	mu sync.Mutex
	// accounts is the pool itself.
	accounts []Account
	// state carries the per-account runtime state that is not a
	// credential: the lock and the last error.
	state map[string]*accountState
	// cursor is the round-robin position. The rotation starts there, so
	// the allowance is spread over the pool instead of always hitting the
	// first account.
	cursor int
	// now is the clock the pool reads. It is a field so the tests can
	// pin the day boundary instead of waiting for it.
	now func() time.Time
}

// accountState is the runtime state of one account.
type accountState struct {
	// lockedUntil is the epoch second the account becomes usable again.
	lockedUntil time.Time
	// lastError is the last error seen for the account, for diagnostics.
	lastError string
}

// PoolOption customises a Pool.
type PoolOption func(*Pool)

// WithClock pins the pool's clock. The tests use it to pin the UTC day
// boundary.
func WithClock(now func() time.Time) PoolOption {
	return func(p *Pool) {
		if now != nil {
			p.now = now
		}
	}
}

// NewPool builds a pool over a set of accounts.
//
// Accounts without a session cookie are dropped: they cannot spend the free
// allowance, and an account that cannot serve is worse than no account at
// all — it looks alive in the dashboard.
func NewPool(accounts []Account, opts ...PoolOption) *Pool {
	p := &Pool{
		state: map[string]*accountState{},
		now:   time.Now,
	}
	for _, opt := range opts {
		opt(p)
	}
	for _, account := range accounts {
		if !account.HasSession() {
			continue
		}
		p.accounts = append(p.accounts, account)
		p.state[account.Email] = &accountState{}
	}
	return p
}

// Len returns the number of accounts in the pool.
func (p *Pool) Len() int {
	if p == nil {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.accounts)
}

// Snapshot returns a copy of the pool's accounts.
//
// It is the read path for the dashboard and for persisting the counters back
// into the connection row.
func (p *Pool) Snapshot() []Account {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]Account, len(p.accounts))
	copy(out, p.accounts)
	return out
}

// Alive returns how many accounts have turns left today.
//
// An account that is locked is still alive: a lock is a pause, not a death.
func (p *Pool) Alive(now time.Time) int {
	if p == nil {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	count := 0
	for i := range p.accounts {
		if !p.accounts[i].Exhausted(now) {
			count++
		}
	}
	return count
}

// LockedCount returns how many accounts are currently locked.
func (p *Pool) LockedCount(now time.Time) int {
	if p == nil {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	count := 0
	for _, st := range p.state {
		if now.Before(st.lockedUntil) {
			count++
		}
	}
	return count
}

// Candidates returns the accounts that can serve right now, in round-robin
// order.
//
// An account qualifies when it has turns left today and is not locked. The
// order starts at the cursor and wraps, so consecutive turns land on
// consecutive accounts — the bridge's behaviour, and the reason a pool of
// 35 accounts serves 700 turns a day instead of 20.
func (p *Pool) Candidates(now time.Time) []Account {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.accounts) == 0 {
		return nil
	}
	// Reset the counters of accounts whose UTC day changed, so the
	// allowance comes back at the boundary.
	for i := range p.accounts {
		p.accounts[i].RollDay(now)
	}
	usable := make([]int, 0, len(p.accounts))
	for i := range p.accounts {
		if p.accounts[i].Exhausted(now) {
			continue
		}
		if st := p.state[p.accounts[i].Email]; st != nil && now.Before(st.lockedUntil) {
			continue
		}
		usable = append(usable, i)
	}
	if len(usable) == 0 {
		return nil
	}
	start := p.cursor % len(p.accounts)
	p.cursor = (start + 1) % len(p.accounts)
	out := make([]Account, 0, len(usable))
	for offset := 0; offset < len(p.accounts); offset++ {
		idx := (start + offset) % len(p.accounts)
		for _, candidate := range usable {
			if candidate == idx {
				out = append(out, p.accounts[idx])
				break
			}
		}
	}
	return out
}

// NoteTurn counts one spent turn against an account.
func (p *Pool) NoteTurn(email string, now time.Time) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.accounts {
		if p.accounts[i].Email == email {
			p.accounts[i].NoteTurn(now)
			return
		}
	}
}

// Lock parks an account for a while.
//
// A lock is per account: it says "this account cannot serve for now", which
// is a statement about the account and not about the model or the pool.
func (p *Pool) Lock(email, reason string, until time.Time) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	st := p.state[email]
	if st == nil {
		st = &accountState{}
		p.state[email] = st
	}
	st.lockedUntil = until
	if len(reason) > 160 {
		reason = reason[:160]
	}
	st.lastError = reason
}

// Unlock drops an account's lock.
func (p *Pool) Unlock(email string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if st := p.state[email]; st != nil {
		st.lockedUntil = time.Time{}
	}
}

// UnlockAll drops every lock.
//
// It is used when the failure turned out to be upstream-wide rather than
// per-account: leaving every account locked for a mistake the accounts did
// not make takes the whole pool out of service.
func (p *Pool) UnlockAll() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, st := range p.state {
		st.lockedUntil = time.Time{}
	}
}

// UpdateSession replaces an account's session cookies.
//
// It is the write path of the re-login: the upstream's cookie is fresh, and
// the connection row has to carry it so the next turn does not sign in
// again.
func (p *Pool) UpdateSession(email string, cookies map[string]string) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.accounts {
		if p.accounts[i].Email != email {
			continue
		}
		p.accounts[i].Cookies = cookies
		if st := p.state[email]; st != nil {
			st.lockedUntil = time.Time{}
			st.lastError = ""
		}
		return true
	}
	return false
}
