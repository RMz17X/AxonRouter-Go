package dashboard

import (
	"fmt"
	"log"
	"os"
	"time"

	"axonrouter/proxy/internal/db"
)

// LeaseScopeMiniMaxClaim namespaces the auto-claim coordination key space. One
// key per WIB check-in day, so the guard resets at the same instant the
// upstream reward does and a sweep that ran late yesterday never blocks the
// first sweep of the new day.
const LeaseScopeMiniMaxClaim = "minimax-claim"

// The lease lifetime is derived from the scheduler interval; these bound it.
const (
	miniMaxClaimLeaseFloor   = 5 * time.Minute
	miniMaxClaimLeaseCeiling = 3 * time.Hour
)

// claimLeaseStore is the slice of *db.Repo this guard needs. Narrow on purpose:
// the coordination logic is then testable without a database, and the guard
// never depends on the rest of the repository surface.
type claimLeaseStore interface {
	AcquireLease(scope, key, value string, ttl time.Duration) (bool, error)
	ReleaseLease(scope, key, value string) error
}

// MiniMaxClaimLease serialises the daily auto-claim sweep across replicas that
// share one database.
//
// The sweep itself is idempotent — the ledger records the claimed day and the
// upstream sign-in endpoint refuses a second claim — so this guard is an
// efficiency measure, not a correctness one. Without it every replica starts
// its own scheduler (docker-compose.cluster.yml runs APP_REPLICAS, default 2),
// each replica performs one upstream credit read per account N times over, and
// they race the same claim call in the same instant.
//
// The sweep runs in the background and always must, so both failure modes
// resolve toward "sweep anyway": an unreachable lease table fails open (a
// duplicated sweep costs upstream calls, a skipped one costs the day's reward).
type MiniMaxClaimLease struct {
	store      claimLeaseStore
	instanceID string
}

// NewMiniMaxClaimLease is the fx constructor for the sweep guard.
func NewMiniMaxClaimLease(repo *db.Repo) *MiniMaxClaimLease {
	return &MiniMaxClaimLease{store: repo, instanceID: claimLeaseInstanceID()}
}

// claimLeaseInstanceID identifies this process in the lease row. A release is a
// compare-and-delete on this value, so it must never collide with another
// process's id.
func claimLeaseInstanceID() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "unknown"
	}
	return fmt.Sprintf("%s-%d", host, os.Getpid())
}

// TryAcquire reports whether this process should run the sweep for the WIB
// check-in day containing now. A nil guard (a caller built without the fx
// provider) sweeps, which is the same fail-open the error path takes.
func (l *MiniMaxClaimLease) TryAcquire(now time.Time, ttl time.Duration) bool {
	if l == nil || l.store == nil {
		return true
	}
	key := db.MinimaxClaimDateAt(now)
	ok, err := l.store.AcquireLease(LeaseScopeMiniMaxClaim, key, l.instanceID, ttl)
	if err != nil {
		log.Printf("[minimax-claim] lease acquire failed (%v); running the sweep anyway", err)
		return true
	}
	if !ok {
		log.Printf("[minimax-claim] another replica holds today's (%s) sweep lease; skipping", key)
	}
	return ok
}

// Release drops the day's lease when this process still holds it. Callers use
// it after a sweep that did not run to completion, so a failed sweep does not
// hold the guard for a window in which nothing useful happened.
func (l *MiniMaxClaimLease) Release(now time.Time) {
	if l == nil || l.store == nil {
		return
	}
	if err := l.store.ReleaseLease(LeaseScopeMiniMaxClaim, db.MinimaxClaimDateAt(now), l.instanceID); err != nil {
		log.Printf("[minimax-claim] lease release failed: %v", err)
	}
}

// MiniMaxClaimLeaseTTL derives the lease lifetime from the scheduler interval.
// It must outlast one sweep (a slow upstream must not let a second replica take
// over mid-run) and sit well below the tick interval (a lease taken on one tick
// must never block the next).
func MiniMaxClaimLeaseTTL(interval time.Duration) time.Duration {
	ttl := interval / 4
	if ttl < miniMaxClaimLeaseFloor {
		ttl = miniMaxClaimLeaseFloor
	}
	if ttl > miniMaxClaimLeaseCeiling {
		ttl = miniMaxClaimLeaseCeiling
	}
	return ttl
}
