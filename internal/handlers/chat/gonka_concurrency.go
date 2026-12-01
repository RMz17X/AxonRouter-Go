package chat

import (
	"sync"
	"time"
)

var (
	gonkaConcurrencyMu     sync.RWMutex
	gonkaModelBlockedUntil = make(map[string]time.Time)
	gonkaModelStrikes      = make(map[string]int)
	gonkaLastStrike        = make(map[string]time.Time)
)

// gonkaStallCooldowns is the escalation ladder for a model that keeps
// saturating the same cluster: the first saturation costs the standing 10s,
// a repeat within an unexpired observation costs 60s, and a chronic one is
// parked for 5 minutes instead of being retried every 10 seconds forever
// (the tiered-stall treatment OBF gives its egresses). One clean success
// resets the ladder — see RecordGonkaModelSuccess.
var gonkaStallCooldowns = []time.Duration{10 * time.Second, 60 * time.Second, 5 * time.Minute}

// gonkaStrikeDecayAfter is how long a saturation memory stays fresh. Two
// saturations hours apart are unrelated transients, not one chronic
// condition — only strikes inside this window climb the ladder.
const gonkaStrikeDecayAfter = 10 * time.Minute

// gonkaCacheKey builds the cooldown key. canonicalLockModel normalises the
// model id but does not carry the provider, and two Gonka nodes run separate
// clusters — dahl's saturated GLM slot says nothing about gonka24's — so the
// provider id is part of the key here.
func gonkaCacheKey(provider, model string) string {
	return provider + "\x00" + canonicalLockModel(provider, model)
}

// RecordGonkaModelConcurrencyBlocked records that a model on a Gonka node
// (dahl, gonka24) is saturated across that node's cluster, cooling it down
// on an escalating ladder (10s → 60s → 5min; see gonkaStallCooldowns). The
// key carries the provider id, so two Gonka nodes serving the same model id
// cool down independently — their clusters are separate.
func RecordGonkaModelConcurrencyBlocked(provider, model string) time.Duration {
	if model == "" {
		return 0
	}
	key := gonkaCacheKey(provider, model)

	gonkaConcurrencyMu.Lock()
	now := time.Now()
	if last, ok := gonkaLastStrike[key]; ok && now.Sub(last) > gonkaStrikeDecayAfter {
		// The previous saturation is stale history: start the ladder over
		// instead of letting hours-apart transients park the model for 5
		// minutes.
		gonkaModelStrikes[key] = 0
	}
	gonkaModelStrikes[key]++
	gonkaLastStrike[key] = now
	strikes := gonkaModelStrikes[key]
	gonkaConcurrencyMu.Unlock()

	idx := strikes - 1
	if idx >= len(gonkaStallCooldowns) {
		idx = len(gonkaStallCooldowns) - 1
	}
	duration := gonkaStallCooldowns[idx]
	until := time.Now().Add(duration)

	gonkaConcurrencyMu.Lock()
	defer gonkaConcurrencyMu.Unlock()
	for key, expiry := range gonkaModelBlockedUntil {
		if !now.Before(expiry) {
			delete(gonkaModelBlockedUntil, key)
		}
	}
	gonkaModelBlockedUntil[key] = until
	return duration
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

// RecordGonkaModelSuccess clears the escalation ladder for a model that just
// served a real upstream success: whatever saturated it before is history.
func RecordGonkaModelSuccess(provider, model string) {
	if model == "" {
		return
	}
	key := gonkaCacheKey(provider, model)
	gonkaConcurrencyMu.Lock()
	defer gonkaConcurrencyMu.Unlock()
	delete(gonkaModelStrikes, key)
	delete(gonkaLastStrike, key)
}

// ResetGonkaModelConcurrency clears the Gonka model concurrency cache (used in tests).
func ResetGonkaModelConcurrency() {
	gonkaConcurrencyMu.Lock()
	defer gonkaConcurrencyMu.Unlock()
	gonkaModelBlockedUntil = make(map[string]time.Time)
	gonkaModelStrikes = make(map[string]int)
	gonkaLastStrike = make(map[string]time.Time)
}
