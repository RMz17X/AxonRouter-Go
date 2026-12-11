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
	// imageCursor is the round-robin position of the picture lane. It is
	// separate from cursor so a picture request and a chat turn do not
	// advance each other's rotation: the two allowances are independent,
	// and interleaving them would make one lane's traffic decide where the
	// other lane starts.
	imageCursor int
	// now is the clock the pool reads. It is a field so the tests can
	// pin the day boundary instead of waiting for it.
	now func() time.Time
}

// accountState is the runtime state of one account.
type accountState struct {
	// lockedUntil is the epoch second the account becomes usable again
	// for chat.
	lockedUntil time.Time
	// lastError is the last chat error seen for the account, for
	// diagnostics.
	lastError string
	// imageLockedUntil parks the account for the picture lane ONLY. A
	// picture lock must not take the account out of chat: the upstream
	// meters the two allowances separately, so an account with no
	// pictures left still serves its full chat allowance.
	imageLockedUntil time.Time
	// lastImageError is the last picture error seen for the account.
	lastImageError string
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
//
// A dead account is NOT alive: its session is the one the upstream refused
// and its renewal failed, so the turns it still holds cannot be spent. The
// dashboard's "connected" count has to leave it out, or a pool of dead
// accounts reads as a pool of working ones.
func (p *Pool) Alive(now time.Time) int {
	if p == nil {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	count := 0
	for i := range p.accounts {
		if p.accounts[i].IsDead() {
			continue
		}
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
// An account qualifies when it has turns left today, is not locked and is
// not dead. The order starts at the cursor and wraps, so consecutive turns
// land on consecutive accounts — the bridge's behaviour, and the reason a
// pool of 35 accounts serves 700 turns a day instead of 20.
//
// A dead account is not a candidate even when it has turns left: its
// session is the one the upstream refused, and offering it again would
// burn a turn on a cookie that cannot work.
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
		if p.accounts[i].IsDead() {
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

// ImageCandidates returns the accounts that can serve a picture right now, in
// the picture lane's own round-robin order.
//
// An account qualifies when it has pictures left today and is not parked for
// the picture lane. The chat allowance is deliberately NOT consulted: the two
// allowances are metered separately upstream, so an account that spent its 20
// chat turns may still have 20 pictures, and the image lane must be able to
// reach it.
func (p *Pool) ImageCandidates(now time.Time) []Account {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.accounts) == 0 {
		return nil
	}
	// Roll the counters at the day boundary so the allowance comes back.
	for i := range p.accounts {
		p.accounts[i].RollDay(now)
	}
	usable := make([]int, 0, len(p.accounts))
	for i := range p.accounts {
		if p.accounts[i].ImagesExhausted(now) {
			continue
		}
		if st := p.state[p.accounts[i].Email]; st != nil && now.Before(st.imageLockedUntil) {
			continue
		}
		usable = append(usable, i)
	}
	if len(usable) == 0 {
		return nil
	}
	start := p.imageCursor % len(p.accounts)
	p.imageCursor = (start + 1) % len(p.accounts)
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

// NoteImage counts one spent picture against an account.
func (p *Pool) NoteImage(email string, now time.Time) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.accounts {
		if p.accounts[i].Email == email {
			p.accounts[i].NoteImage(now)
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

// LockImage parks an account for the picture lane only.
//
// It is the picture lane's Lock: a picture exhaustion says nothing about the
// chat allowance, so the account keeps serving chat while it waits for the
// daily reset. Using the chat Lock here would take a whole account out of
// service for a failure its chat turns did not cause.
func (p *Pool) LockImage(email, reason string, until time.Time) {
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
	st.imageLockedUntil = until
	if len(reason) > 160 {
		reason = reason[:160]
	}
	st.lastImageError = reason
}

// UnlockImage drops an account's picture-lane lock.
func (p *Pool) UnlockImage(email string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if st := p.state[email]; st != nil {
		st.imageLockedUntil = time.Time{}
	}
}

// UnlockAllImages drops every picture-lane lock.
//
// It is the image lane's UnlockAll: an upstream-wide failure parks no account,
// because the accounts did not cause it.
func (p *Pool) UnlockAllImages() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, st := range p.state {
		st.imageLockedUntil = time.Time{}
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
//
// The moment is the freshness marker the cookie travels with. Without it
// the renewed cookie would be indistinguishable from an untimed one, and
// the next sync merge could not tell it apart from the stale cookie it
// replaced.
func (p *Pool) UpdateSession(email string, cookies map[string]string, at time.Time) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.accounts {
		if p.accounts[i].Email != email {
			continue
		}
		p.accounts[i].Cookies = copyCookies(cookies)
		p.accounts[i].SessionUpdatedAt = SessionMarker(at)
		if st := p.state[email]; st != nil {
			st.lockedUntil = time.Time{}
			st.lastError = ""
			st.imageLockedUntil = time.Time{}
			st.lastImageError = ""
		}
		return true
	}
	return false
}

// ApplySession applies the sync's verdict to one account.
//
// The merge decided three things about an account: which cookie wins, which
// moment that cookie was issued, and whether the account is dead. The pool
// has to serve with that verdict, so all three move here:
//
//   - the cookie is adopted when the session is fresher than the one the
//     account holds. A pool that kept the old cookie would spend a turn on
//     a cookie the row no longer carries.
//   - the death mark is applied when the merge carries one. Without this a
//     pool whose account was still alive would keep serving an account the
//     merge just killed.
//   - the account comes back only when the session it is given was issued
//     AFTER its death mark. The stale cookie that killed it cannot bring
//     it back.
//
// It reports whether the account is back in the rotation.
func (p *Pool) ApplySession(email string, session Account) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.accounts {
		if p.accounts[i].Email != email {
			continue
		}
		if NewerSession(session, p.accounts[i]) {
			p.accounts[i].Cookies = copyCookies(session.Cookies)
			p.accounts[i].SessionUpdatedAt = session.SessionUpdatedAt
		}
		if session.DeadAt != "" {
			// The newest mark wins: the mark that describes the
			// account's state is the latest one anybody saw.
			p.accounts[i].DeadAt = NewerMarker(session.DeadAt, p.accounts[i].DeadAt)
			// A dead account is not a pause: the lock would come
			// back on its own and put the account back into the
			// rotation with the same cookie that failed.
			if st := p.state[email]; st != nil {
				st.lockedUntil = time.Time{}
			}
		}
		revived := p.accounts[i].Revive(session)
		if revived {
			// The account is back: its lock is a pause from the
			// failure that killed it, and it would keep it out of
			// the rotation for the rest of the pause.
			if st := p.state[email]; st != nil {
				st.lockedUntil = time.Time{}
				st.lastError = ""
			}
		}
		return revived
	}
	return false
}

// MarkDead takes an account out of the rotation for good.
//
// The account's session was refused and could not be renewed, so the
// cookie it carries cannot work. The mark is stamped onto the account
// itself, which is what makes it survive a restart and a sync: the mark
// travels with the account in the connection row.
//
// It reports whether the account is in the pool at all.
func (p *Pool) MarkDead(email string, at time.Time) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.accounts {
		if p.accounts[i].Email != email {
			continue
		}
		p.accounts[i].MarkDead(at)
		// A dead account is not a pause: the lock would come back on its
		// own after ten minutes and put the account back into the
		// rotation with the same cookie that failed.
		if st := p.state[email]; st != nil {
			st.lockedUntil = time.Time{}
		}
		return true
	}
	return false
}

// DeadCount returns how many accounts are marked dead.
//
// It is the count the dashboard and the stats read: a number, never an
// account and never a credential.
func (p *Pool) DeadCount() int {
	if p == nil {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	count := 0
	for i := range p.accounts {
		if p.accounts[i].IsDead() {
			count++
		}
	}
	return count
}
