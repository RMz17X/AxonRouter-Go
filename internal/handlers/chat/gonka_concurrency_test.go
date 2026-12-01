package chat

import (
	"testing"
	"time"
)

func TestGonkaConcurrencyCache(t *testing.T) {
	ResetGonkaModelConcurrency()
	defer ResetGonkaModelConcurrency()

	model := "zai-org/GLM-5.3-Flash"

	if IsGonkaModelConcurrencyBlocked("dahl", model) {
		t.Fatal("expected model not to be blocked initially")
	}
	if quotaCacheBlocked("dahl", "conn-1", model) {
		t.Fatal("expected quotaCacheBlocked to return false initially")
	}

	RecordGonkaModelConcurrencyBlocked("dahl", model, time.Minute)

	if !IsGonkaModelConcurrencyBlocked("dahl", model) {
		t.Fatal("expected model to be blocked after recording concurrency saturation")
	}
	if !quotaCacheBlocked("dahl", "conn-1", model) {
		t.Fatal("expected quotaCacheBlocked to return true while model is concurrency-blocked")
	}
	otherModel := "MiniMaxAI/MiniMax-M2.7"
	if IsGonkaModelConcurrencyBlocked("dahl", otherModel) {
		t.Fatal("other model must NOT be blocked")
	}
	if quotaCacheBlocked("dahl", "conn-1", otherModel) {
		t.Fatal("other model must NOT be quotaCacheBlocked")
	}

	canonical := gonkaCacheKey("dahl", model)
	gonkaConcurrencyMu.RLock()
	cacheEntries := len(gonkaModelBlockedUntil)
	gonkaConcurrencyMu.RUnlock()
	if cacheEntries != 1 {
		t.Fatalf("cache entries = %d, want one canonical entry", cacheEntries)
	}

	gonkaConcurrencyMu.Lock()
	gonkaModelBlockedUntil[canonical] = time.Time{}
	gonkaConcurrencyMu.Unlock()

	if IsGonkaModelConcurrencyBlocked("dahl", model) {
		t.Fatal("expected expired model block to be unblocked")
	}
	gonkaConcurrencyMu.RLock()
	_, stillCached := gonkaModelBlockedUntil[canonical]
	gonkaConcurrencyMu.RUnlock()
	if stillCached {
		t.Fatal("expired model block should be lazily removed from the cache")
	}
	if quotaCacheBlocked("dahl", "conn-1", model) {
		t.Fatal("expected quotaCacheBlocked to return false after expiration")
	}
}

// Two Gonka nodes run separate clusters: a saturation cooldown on one node's
// model must not block the same model id on the other node.
func TestGonkaConcurrencyCachePerProvider(t *testing.T) {
	ResetGonkaModelConcurrency()
	defer ResetGonkaModelConcurrency()

	model := "zai-org/GLM-5.3-Flash"
	RecordGonkaModelConcurrencyBlocked("dahl", model, time.Minute)

	if IsGonkaModelConcurrencyBlocked("gonka24", model) {
		t.Fatal("gonka24 must not inherit dahl's model cooldown — separate clusters")
	}
	if quotaCacheBlocked("gonka24", "conn-1", model) {
		t.Fatal("quotaCacheBlocked must not report gonka24 blocked from dahl's entry")
	}

	RecordGonkaModelConcurrencyBlocked("gonka24", model, time.Minute)
	if !IsGonkaModelConcurrencyBlocked("gonka24", model) {
		t.Fatal("expected gonka24 blocked after its own record")
	}
	if !IsGonkaModelConcurrencyBlocked("dahl", model) {
		t.Fatal("dahl entry must survive gonka24's record")
	}
}
