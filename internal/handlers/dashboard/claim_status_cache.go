package dashboard

import (
	"sync"
	"time"
)

// claimStatusTTL bounds how long a MiniMax daily-claim status read is
// reused. The quota page asks once per visible MiniMax row; without this
// cache every page pass would fan out into one live upstream read per
// account. A successful claim (single or bulk) invalidates immediately,
// so the TTL only ever covers the read-only path.
const claimStatusTTL = 5 * time.Minute

// claimStatusCacheMax bounds the cache. The key is a connection id, so the
// live set is small, but an entry is only removed when it is read again or
// explicitly invalidated: a connection that is deleted or renamed leaves its
// entry behind for the life of the process. The cap turns that slow drift into
// a bounded footprint, which is what this box has room for.
const claimStatusCacheMax = 512

type claimStatusCacheEntry struct {
	status  MiniMaxSignInStatus
	expires time.Time
}

var (
	claimStatusCacheMu sync.Mutex
	claimStatusCache   = make(map[string]claimStatusCacheEntry)
)

func cachedClaimStatus(connID string) (MiniMaxSignInStatus, bool) {
	claimStatusCacheMu.Lock()
	defer claimStatusCacheMu.Unlock()
	entry, ok := claimStatusCache[connID]
	if !ok {
		return MiniMaxSignInStatus{}, false
	}
	if time.Now().After(entry.expires) {
		delete(claimStatusCache, connID)
		return MiniMaxSignInStatus{}, false
	}
	return entry.status, true
}

func storeClaimStatus(connID string, status MiniMaxSignInStatus) {
	now := time.Now()
	claimStatusCacheMu.Lock()
	defer claimStatusCacheMu.Unlock()
	if len(claimStatusCache) >= claimStatusCacheMax {
		if _, exists := claimStatusCache[connID]; !exists {
			pruneClaimStatusLocked(now)
		}
	}
	claimStatusCache[connID] = claimStatusCacheEntry{
		status:  status,
		expires: now.Add(claimStatusTTL),
	}
}

// pruneClaimStatusLocked drops expired entries, and if the cache is still at
// the cap evicts the entry closest to expiry so a new key always fits. Callers
// must hold claimStatusCacheMu.
func pruneClaimStatusLocked(now time.Time) {
	for key, entry := range claimStatusCache {
		if now.After(entry.expires) {
			delete(claimStatusCache, key)
		}
	}
	for len(claimStatusCache) >= claimStatusCacheMax {
		var oldestKey string
		var oldestExpiry time.Time
		for key, entry := range claimStatusCache {
			if oldestKey == "" || entry.expires.Before(oldestExpiry) {
				oldestKey, oldestExpiry = key, entry.expires
			}
		}
		if oldestKey == "" {
			return
		}
		delete(claimStatusCache, oldestKey)
	}
}

// invalidateClaimStatus drops one connection's cached status, or the
// whole cache when connID is empty.
func invalidateClaimStatus(connID string) {
	claimStatusCacheMu.Lock()
	defer claimStatusCacheMu.Unlock()
	if connID == "" {
		claimStatusCache = make(map[string]claimStatusCacheEntry)
		return
	}
	delete(claimStatusCache, connID)
}
