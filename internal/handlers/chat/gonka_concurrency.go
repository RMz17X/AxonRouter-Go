package chat

import (
	"sync"
	"time"
)

var (
	gonkaConcurrencyMu     sync.RWMutex
	gonkaModelBlockedUntil = make(map[string]time.Time)
)

// gonkaCacheKey builds the cooldown key. canonicalLockModel normalises the
// model id but does not carry the provider, and two Gonka nodes run separate
// clusters — dahl's saturated GLM slot says nothing about gonka24's — so the
// provider id is part of the key here.
func gonkaCacheKey(provider, model string) string {
	return provider + "\x00" + canonicalLockModel(provider, model)
}

// RecordGonkaModelConcurrencyBlocked records that a model on a Gonka node
// (dahl, gonka24) is saturated across that node's cluster, cooling it down
// for the specified duration (default 10s). The key carries the provider id,
// so two Gonka nodes serving the same model id cool down independently —
// their clusters are separate.
func RecordGonkaModelConcurrencyBlocked(provider, model string, duration time.Duration) {
	if model == "" {
		return
	}
	if duration <= 0 {
		duration = 10 * time.Second
	}
	key := gonkaCacheKey(provider, model)
	until := time.Now().Add(duration)

	gonkaConcurrencyMu.Lock()
	defer gonkaConcurrencyMu.Unlock()
	now := time.Now()
	for key, expiry := range gonkaModelBlockedUntil {
		if !now.Before(expiry) {
			delete(gonkaModelBlockedUntil, key)
		}
	}
	gonkaModelBlockedUntil[key] = until
}

// IsGonkaModelConcurrencyBlocked reports whether a model on a Gonka node is
// currently blocked due to cluster-wide concurrency saturation on free tier.
func IsGonkaModelConcurrencyBlocked(provider, model string) bool {
	if model == "" {
		return false
	}
	key := gonkaCacheKey(provider, model)

	gonkaConcurrencyMu.RLock()
	until, ok := gonkaModelBlockedUntil[key]
	gonkaConcurrencyMu.RUnlock()
	if !ok {
		return false
	}
	now := time.Now()
	if now.Before(until) {
		return true
	}

	gonkaConcurrencyMu.Lock()
	defer gonkaConcurrencyMu.Unlock()
	until, ok = gonkaModelBlockedUntil[key]
	if !ok {
		return false
	}
	if now.Before(until) {
		return true
	}
	delete(gonkaModelBlockedUntil, key)
	return false
}

// ResetGonkaModelConcurrency clears the Gonka model concurrency cache (used in tests).
func ResetGonkaModelConcurrency() {
	gonkaConcurrencyMu.Lock()
	defer gonkaConcurrencyMu.Unlock()
	gonkaModelBlockedUntil = make(map[string]time.Time)
}
