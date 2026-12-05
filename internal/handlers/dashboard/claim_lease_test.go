package dashboard

import (
	"errors"
	"testing"
	"time"

	"axonrouter/proxy/internal/db"
)

// fakeLeaseStore records the coordination calls a lease makes and answers with
// a canned result, so the guard's decision logic is testable without a
// database.
type fakeLeaseStore struct {
	acquired bool
	acqErr   error
	relErr   error

	scope, key, value string
	ttl               time.Duration
	acquires          int
	releases          int
}

func (f *fakeLeaseStore) AcquireLease(scope, key, value string, ttl time.Duration) (bool, error) {
	f.acquires++
	f.scope, f.key, f.value, f.ttl = scope, key, value, ttl
	return f.acquired, f.acqErr
}

func (f *fakeLeaseStore) ReleaseLease(scope, key, value string) error {
	f.releases++
	f.scope, f.key, f.value = scope, key, value
	return f.relErr
}

// TestMiniMaxClaimLeaseScope pins the key space to the db package's registry
// constant: a local literal here would let the guard and the registry drift.
func TestMiniMaxClaimLeaseScope(t *testing.T) {
	if leaseScope != db.LeaseScopeMiniMaxClaim {
		t.Fatalf("leaseScope = %q, want the registry constant %q", leaseScope, db.LeaseScopeMiniMaxClaim)
	}
}

func TestMiniMaxClaimLease_TryAcquire(t *testing.T) {
	wibNoon := time.Date(2026, 12, 5, 5, 0, 0, 0, time.UTC) // 12:00 WIB, 2026-12-05

	tests := []struct {
		name     string
		lease    *MiniMaxClaimLease
		want     bool
		wantCall bool
	}{
		{
			name:  "nil guard sweeps unguarded",
			lease: nil,
			want:  true,
		},
		{
			name:  "guard without a store sweeps unguarded",
			lease: &MiniMaxClaimLease{},
			want:  true,
		},
		{
			name:     "free lease is taken",
			lease:    &MiniMaxClaimLease{store: &fakeLeaseStore{acquired: true}, instanceID: "a-1"},
			want:     true,
			wantCall: true,
		},
		{
			name:     "lease held by another replica is skipped",
			lease:    &MiniMaxClaimLease{store: &fakeLeaseStore{acquired: false}, instanceID: "a-1"},
			want:     false,
			wantCall: true,
		},
		{
			name:     "unreachable lease table fails open",
			lease:    &MiniMaxClaimLease{store: &fakeLeaseStore{acqErr: errors.New("db down")}, instanceID: "a-1"},
			want:     true,
			wantCall: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.lease.TryAcquire(wibNoon, 3*time.Hour)
			if got != tt.want {
				t.Fatalf("TryAcquire() = %v, want %v", got, tt.want)
			}
			if !tt.wantCall {
				return
			}
			store := tt.lease.store.(*fakeLeaseStore)
			if store.acquires != 1 {
				t.Fatalf("AcquireLease calls = %d, want 1", store.acquires)
			}
			if store.scope != leaseScope {
				t.Errorf("scope = %q, want %q", store.scope, leaseScope)
			}
			if store.key != "2026-12-05" {
				t.Errorf("key = %q, want the WIB day 2026-12-05", store.key)
			}
			if store.value != "a-1" {
				t.Errorf("value = %q, want this instance id a-1", store.value)
			}
			if store.ttl != 3*time.Hour {
				t.Errorf("ttl = %v, want 3h", store.ttl)
			}
		})
	}
}

func TestMiniMaxClaimLease_Release(t *testing.T) {
	day := time.Date(2026, 12, 5, 18, 30, 0, 0, time.UTC) // 2026-12-06 WIB

	t.Run("releases the day's lease for this instance", func(t *testing.T) {
		store := &fakeLeaseStore{}
		lease := &MiniMaxClaimLease{store: store, instanceID: "b-2"}
		lease.Release(day)

		if store.releases != 1 {
			t.Fatalf("ReleaseLease calls = %d, want 1", store.releases)
		}
		if store.key != "2026-12-06" {
			t.Errorf("key = %q, want the WIB day 2026-12-06", store.key)
		}
		if store.value != "b-2" {
			t.Errorf("value = %q, want this instance id b-2", store.value)
		}
		if store.scope != leaseScope {
			t.Errorf("scope = %q, want %q", store.scope, leaseScope)
		}
	})

	t.Run("nil guard and storeless guard are no-ops", func(t *testing.T) {
		(*MiniMaxClaimLease)(nil).Release(day)
		(&MiniMaxClaimLease{}).Release(day)
	})

	t.Run("release failure does not panic", func(t *testing.T) {
		lease := &MiniMaxClaimLease{store: &fakeLeaseStore{relErr: errors.New("db down")}, instanceID: "c-3"}
		lease.Release(day)
	})
}

// TestMiniMaxClaimLeaseTTL pins the bounds: the lease must outlast one sweep so
// a second replica cannot take over mid-run, and stay under the tick interval
// so a lease taken on one tick never blocks the next.
//
// The second property only holds above the floor. At or below it (interval
// <= 20m) the floor wins by design, and a tick may be skipped — a cadence
// nobody reaches in production, and the case the sub-floor entry records.
func TestMiniMaxClaimLeaseTTL(t *testing.T) {
	tests := []struct {
		name     string
		interval time.Duration
		want     time.Duration
	}{
		{name: "12h interval gives 3h", interval: 12 * time.Hour, want: 3 * time.Hour},
		{name: "1h interval gives 15m", interval: time.Hour, want: 15 * time.Minute},
		{name: "20m interval floors at 5m", interval: 20 * time.Minute, want: 5 * time.Minute},
		{name: "5m interval floors at 5m, which reaches the next tick", interval: 5 * time.Minute, want: 5 * time.Minute},
		{name: "24h interval caps at 3h", interval: 24 * time.Hour, want: 3 * time.Hour},
		{name: "zero interval floors at 5m", interval: 0, want: 5 * time.Minute},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := MiniMaxClaimLeaseTTL(tt.interval)
			if got != tt.want {
				t.Fatalf("MiniMaxClaimLeaseTTL(%v) = %v, want %v", tt.interval, got, tt.want)
			}
			if got < miniMaxClaimLeaseFloor || got > miniMaxClaimLeaseCeiling {
				t.Errorf("ttl %v outside [%v, %v]", got, miniMaxClaimLeaseFloor, miniMaxClaimLeaseCeiling)
			}
			// Above the floor, interval/4 is always smaller than the interval,
			// so a lease can never outlive the tick that follows it.
			if tt.interval > miniMaxClaimLeaseFloor && got >= tt.interval {
				t.Errorf("ttl %v must stay below the %v interval", got, tt.interval)
			}
		})
	}
}
