package chat

import (
	"testing"
	"time"
)

func TestDahlConcurrencyCache(t *testing.T) {
	ResetDahlModelConcurrency()
	defer ResetDahlModelConcurrency()

	model := "zai-org/GLM-5.3-Flash"

	if IsDahlModelConcurrencyBlocked(model) {
		t.Fatal("expected model not to be blocked initially")
	}
	if quotaCacheBlocked("dahl", "conn-1", model) {
		t.Fatal("expected quotaCacheBlocked to return false initially")
	}

	RecordDahlModelConcurrencyBlocked(model, time.Minute)

	if !IsDahlModelConcurrencyBlocked(model) {
		t.Fatal("expected model to be blocked after recording concurrency saturation")
	}
	if !quotaCacheBlocked("dahl", "conn-1", model) {
		t.Fatal("expected quotaCacheBlocked to return true while model is concurrency-blocked")
	}
	otherModel := "MiniMaxAI/MiniMax-M2.7"
	if IsDahlModelConcurrencyBlocked(otherModel) {
		t.Fatal("other model must NOT be blocked")
	}
	if quotaCacheBlocked("dahl", "conn-1", otherModel) {
		t.Fatal("other model must NOT be quotaCacheBlocked")
	}

	canonical := canonicalLockModel("dahl", model)
	dahlConcurrencyMu.RLock()
	cacheEntries := len(dahlModelBlockedUntil)
	dahlConcurrencyMu.RUnlock()
	if cacheEntries != 1 {
		t.Fatalf("cache entries = %d, want one canonical entry", cacheEntries)
	}

	dahlConcurrencyMu.Lock()
	dahlModelBlockedUntil[canonical] = time.Time{}
	dahlConcurrencyMu.Unlock()

	if IsDahlModelConcurrencyBlocked(model) {
		t.Fatal("expected expired model block to be unblocked")
	}
	dahlConcurrencyMu.RLock()
	_, stillCached := dahlModelBlockedUntil[canonical]
	dahlConcurrencyMu.RUnlock()
	if stillCached {
		t.Fatal("expired model block should be lazily removed from the cache")
	}
	if quotaCacheBlocked("dahl", "conn-1", model) {
		t.Fatal("expected quotaCacheBlocked to return false after expiration")
	}
}
