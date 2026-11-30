package chat

import (
	"sync"
	"time"
)

var (
	dahlConcurrencyMu     sync.RWMutex
	dahlModelBlockedUntil = make(map[string]time.Time)
)

// RecordDahlModelConcurrencyBlocked records that a Dahl model is saturated across
// the provider cluster, cooling it down for the specified duration (default 10s).
func RecordDahlModelConcurrencyBlocked(model string, duration time.Duration) {
	if model == "" {
		return
	}
	if duration <= 0 {
		duration = 10 * time.Second
	}
	canonical := canonicalLockModel("dahl", model)
	until := time.Now().Add(duration)

	dahlConcurrencyMu.Lock()
	defer dahlConcurrencyMu.Unlock()
	now := time.Now()
	for key, expiry := range dahlModelBlockedUntil {
		if !now.Before(expiry) {
			delete(dahlModelBlockedUntil, key)
		}
	}
	dahlModelBlockedUntil[canonical] = until
}

// IsDahlModelConcurrencyBlocked reports whether a Dahl model is currently
// blocked due to cluster-wide concurrency saturation on free tier.
func IsDahlModelConcurrencyBlocked(model string) bool {
	if model == "" {
		return false
	}
	canonical := canonicalLockModel("dahl", model)

	dahlConcurrencyMu.RLock()
	until, ok := dahlModelBlockedUntil[canonical]
	dahlConcurrencyMu.RUnlock()
	if !ok {
		return false
	}
	now := time.Now()
	if now.Before(until) {
		return true
	}

	dahlConcurrencyMu.Lock()
	defer dahlConcurrencyMu.Unlock()
	until, ok = dahlModelBlockedUntil[canonical]
	if !ok {
		return false
	}
	if now.Before(until) {
		return true
	}
	delete(dahlModelBlockedUntil, canonical)
	return false
}

// ResetDahlModelConcurrency clears the Dahl model concurrency cache (used in tests).
func ResetDahlModelConcurrency() {
	dahlConcurrencyMu.Lock()
	defer dahlConcurrencyMu.Unlock()
	dahlModelBlockedUntil = make(map[string]time.Time)
}
