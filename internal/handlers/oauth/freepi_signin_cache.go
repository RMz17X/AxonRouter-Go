package oauth

import (
	"sync"
	"time"
)

// free-pi rate-limits its sign-in endpoints by IP — and the IP it sees is the
// gateway's, not the operator's, because the start call is made server-side.
// Every Connect click used to mint a fresh session, so a handful of clicks (or one
// impatient operator) spent the budget for every dashboard user behind that IP and
// the service answered 429 until the window rolled over.
//
// One live session per gateway is enough: the sign-in page is the same page, the
// prompt shows the same code, and a repeat click now returns the session that is
// already open instead of buying another attempt.
const freePiSignInReuseWindow = 30 * time.Second

type freePiSignInSession struct {
	payload   map[string]any
	expiresAt time.Time
}

var freePiSignInCache struct {
	mu  sync.Mutex
	cur *freePiSignInSession
}

// freePiCachedSession returns the open session when it still has at least
// freePiSignInReuseWindow left, so a click that arrives while the modal is already
// showing a code does not spend an attempt.
func freePiCachedSession(now time.Time) (map[string]any, bool) {
	freePiSignInCache.mu.Lock()
	defer freePiSignInCache.mu.Unlock()
	cur := freePiSignInCache.cur
	if cur == nil || now.Add(freePiSignInReuseWindow).After(cur.expiresAt) {
		return nil, false
	}
	return cloneSessionPayload(cur.payload), true
}

// storeFreePiSession remembers a freshly minted session until shortly before it
// expires. A non-positive lifetime stores nothing, so a reply without expires_in
// never pins a dead session.
func storeFreePiSession(payload map[string]any, lifetime time.Duration, now time.Time) {
	if lifetime <= freePiSignInReuseWindow {
		return
	}
	freePiSignInCache.mu.Lock()
	defer freePiSignInCache.mu.Unlock()
	freePiSignInCache.cur = &freePiSignInSession{
		payload:   cloneSessionPayload(payload),
		expiresAt: now.Add(lifetime - freePiSignInReuseWindow/2),
	}
}

// forgetFreePiSession drops the cached session — used once a token is minted or
// the service rejects the session, so the next start really starts.
func forgetFreePiSession() {
	freePiSignInCache.mu.Lock()
	defer freePiSignInCache.mu.Unlock()
	freePiSignInCache.cur = nil
}

// cloneSessionPayload copies the one level that matters: the nested `session`
// map is mutated by the poll path (mode, poll_secret), so two callers must not
// share it.
func cloneSessionPayload(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		if nested, ok := v.(map[string]any); ok {
			cp := make(map[string]any, len(nested))
			for nk, nv := range nested {
				cp[nk] = nv
			}
			out[k] = cp
			continue
		}
		out[k] = v
	}
	return out
}
