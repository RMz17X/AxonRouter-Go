package dashboard

import (
	"fmt"
	"testing"
	"time"
)

// resetClaimStatusCache clears the package-global cache between cases.
func resetClaimStatusCache() {
	claimStatusCacheMu.Lock()
	defer claimStatusCacheMu.Unlock()
	claimStatusCache = make(map[string]claimStatusCacheEntry)
}

func TestClaimStatusCache_BoundsFootprint(t *testing.T) {
	resetClaimStatusCache()
	t.Cleanup(resetClaimStatusCache)

	for i := 0; i < claimStatusCacheMax+64; i++ {
		storeClaimStatus(fmt.Sprintf("conn-%d", i), MiniMaxSignInStatus{})
	}

	claimStatusCacheMu.Lock()
	size := len(claimStatusCache)
	claimStatusCacheMu.Unlock()
	if size > claimStatusCacheMax {
		t.Fatalf("cache size = %d, want <= %d", size, claimStatusCacheMax)
	}
}

// TestClaimStatusCache_PrunesExpiredFirst proves the cap reaps expired entries
// before evicting a live one: a stale connection id must be the first to go.
func TestClaimStatusCache_PrunesExpiredFirst(t *testing.T) {
	resetClaimStatusCache()
	t.Cleanup(resetClaimStatusCache)

	claimStatusCacheMu.Lock()
	for i := 0; i < claimStatusCacheMax; i++ {
		claimStatusCache[fmt.Sprintf("live-%d", i)] = claimStatusCacheEntry{
			expires: time.Now().Add(claimStatusTTL),
		}
	}
	claimStatusCache["stale"] = claimStatusCacheEntry{expires: time.Now().Add(-time.Minute)}
	claimStatusCacheMu.Unlock()

	storeClaimStatus("fresh", MiniMaxSignInStatus{})

	claimStatusCacheMu.Lock()
	defer claimStatusCacheMu.Unlock()
	if _, ok := claimStatusCache["stale"]; ok {
		t.Error("expired entry survived the cap prune")
	}
	if _, ok := claimStatusCache["fresh"]; !ok {
		t.Error("newly stored entry is missing")
	}
	if len(claimStatusCache) > claimStatusCacheMax {
		t.Errorf("cache size = %d, want <= %d", len(claimStatusCache), claimStatusCacheMax)
	}
}

func TestClaimStatusCache_ReturnsStoredStatus(t *testing.T) {
	resetClaimStatusCache()
	t.Cleanup(resetClaimStatusCache)

	status := MiniMaxSignInStatus{ConnectionID: "conn-1", TodayStatus: 3, Points: 42, IsClaimed: true}
	storeClaimStatus("conn-1", status)

	got, ok := cachedClaimStatus("conn-1")
	if !ok {
		t.Fatal("cachedClaimStatus() missed a stored entry")
	}
	if got.TodayStatus != status.TodayStatus || got.Points != status.Points || got.IsClaimed != status.IsClaimed {
		t.Errorf("cachedClaimStatus() = %+v, want %+v", got, status)
	}

	invalidateClaimStatus("conn-1")
	if _, ok := cachedClaimStatus("conn-1"); ok {
		t.Error("invalidateClaimStatus() left the entry behind")
	}
}
