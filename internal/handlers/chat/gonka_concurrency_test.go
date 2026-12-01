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

	RecordGonkaModelConcurrencyBlocked("dahl", model)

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
	RecordGonkaModelConcurrencyBlocked("dahl", model)

	if IsGonkaModelConcurrencyBlocked("gonka24", model) {
		t.Fatal("gonka24 must not inherit dahl's model cooldown — separate clusters")
	}
	if quotaCacheBlocked("gonka24", "conn-1", model) {
		t.Fatal("quotaCacheBlocked must not report gonka24 blocked from dahl's entry")
	}

	RecordGonkaModelConcurrencyBlocked("gonka24", model)
	if !IsGonkaModelConcurrencyBlocked("gonka24", model) {
		t.Fatal("expected gonka24 blocked after its own record")
	}
	if !IsGonkaModelConcurrencyBlocked("dahl", model) {
		t.Fatal("dahl entry must survive gonka24's record")
	}
}

// A model that keeps saturating the same cluster is parked on an escalating
// ladder instead of being retried every 10 seconds forever; one clean
// success resets the ladder to the bottom.
func TestGonkaStallEscalation(t *testing.T) {
	ResetGonkaModelConcurrency()
	defer ResetGonkaModelConcurrency()

	const model = "minimax-m2.7"
	want := []time.Duration{10 * time.Second, 60 * time.Second, 5 * time.Minute, 5 * time.Minute}
	for i, w := range want {
		got := RecordGonkaModelConcurrencyBlocked("gonka24", model)
		if got != w {
			t.Fatalf("saturation %d: cooldown = %v, want %v", i+1, got, w)
		}
		if !IsGonkaModelConcurrencyBlocked("gonka24", model) {
			t.Fatalf("saturation %d: model should be blocked", i+1)
		}
		// Expire the block so the next record can be observed.
		gonkaConcurrencyMu.Lock()
		gonkaModelBlockedUntil[gonkaCacheKey("gonka24", model)] = time.Time{}
		gonkaConcurrencyMu.Unlock()
	}

	RecordGonkaModelSuccess("gonka24", model)
	if got := RecordGonkaModelConcurrencyBlocked("gonka24", model); got != 10*time.Second {
		t.Fatalf("after a clean success: cooldown = %v, want the ladder reset to 10s", got)
	}

	// The ladder is per provider+model: dahl's strikes stay at zero.
	if got := RecordGonkaModelConcurrencyBlocked("dahl", model); got != 10*time.Second {
		t.Fatalf("dahl cooldown = %v, want 10s — gonka24's strikes must not leak across nodes", got)
	}
}

// Saturations hours apart are unrelated transients: the decay window starts
// the ladder over instead of parking the model for 5 minutes on the third
// unrelated strike.
func TestGonkaStallDecay(t *testing.T) {
	ResetGonkaModelConcurrency()
	defer ResetGonkaModelConcurrency()

	const model = "deepseek-v4-flash-0731"
	key := gonkaCacheKey("gonka24", model)

	// Two fresh strikes climb the ladder.
	if got := RecordGonkaModelConcurrencyBlocked("gonka24", model); got != 10*time.Second {
		t.Fatalf("first strike cooldown = %v, want 10s", got)
	}
	gonkaConcurrencyMu.Lock()
	gonkaModelBlockedUntil[key] = time.Time{}
	gonkaConcurrencyMu.Unlock()
	if got := RecordGonkaModelConcurrencyBlocked("gonka24", model); got != 60*time.Second {
		t.Fatalf("second strike cooldown = %v, want 60s", got)
	}

	// Push the last strike past the decay window: the next strike is a
	// fresh first, not a third.
	gonkaConcurrencyMu.Lock()
	gonkaModelBlockedUntil[key] = time.Time{}
	gonkaLastStrike[key] = time.Now().Add(-11 * time.Minute)
	gonkaConcurrencyMu.Unlock()
	if got := RecordGonkaModelConcurrencyBlocked("gonka24", model); got != 10*time.Second {
		t.Fatalf("stale strike decayed: cooldown = %v, want the ladder restarted at 10s", got)
	}
}
