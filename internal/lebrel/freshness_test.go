package lebrel

import (
	"testing"
	"time"
)

// The freshness marker is what tells a renewed cookie from a stale one.
//
// The marker is a moment and nothing else: it carries no credential, so a
// dashboard or a log line may hold it.
func TestSessionMarkerRendersAndReads(t *testing.T) {
	at := time.Date(2026, 12, 11, 10, 30, 0, 0, time.UTC)
	marker := SessionMarker(at)
	if marker != "2026-12-11T10:30:00Z" {
		t.Fatalf("SessionMarker() = %q, want the RFC 3339 moment", marker)
	}
	if got := MarkerTime(marker); !got.Equal(at) {
		t.Errorf("MarkerTime() = %s, want %s", got, at)
	}
}

// A zero moment has no marker at all: there was no session to time.
func TestSessionMarkerOfAZeroMomentIsEmpty(t *testing.T) {
	if marker := SessionMarker(time.Time{}); marker != "" {
		t.Errorf("SessionMarker(zero) = %q, want an empty marker", marker)
	}
}

// An unreadable marker is the oldest of all.
//
// It must never win a merge: a cookie of unknown age replacing a cookie
// the gateway timed is exactly the rollback the marker exists to prevent.
func TestAnUnreadableMarkerIsTheOldest(t *testing.T) {
	if got := MarkerTime("not a moment"); !got.IsZero() {
		t.Errorf("MarkerTime(%q) = %s, want the zero moment", "not a moment", got)
	}
	if got := MarkerTime(""); !got.IsZero() {
		t.Errorf("MarkerTime(\"\") = %s, want the zero moment", got)
	}
}

// The session that was issued last wins the merge.
//
// This is the rule that keeps a sync from rolling a cookie the gateway just
// renewed back to the Collector's older one.
func TestMergeSessionKeepsTheFresherCookie(t *testing.T) {
	older := Account{
		Email:           "a@example.com",
		Cookies:         map[string]string{SessionCookieName: "old"},
		SessionUpdatedAt: "2026-12-11T10:00:00Z",
	}
	newer := Account{
		Email:           "a@example.com",
		Cookies:         map[string]string{SessionCookieName: "new"},
		SessionUpdatedAt: "2026-12-11T11:00:00Z",
	}
	merged := MergeSession(older, newer)
	if merged.SessionCookie() != "new" {
		t.Errorf("the merged cookie = %q, want the newer one", merged.SessionCookie())
	}
	if merged.SessionUpdatedAt != newer.SessionUpdatedAt {
		t.Errorf("the merged marker = %q, want %q", merged.SessionUpdatedAt, newer.SessionUpdatedAt)
	}
}

// The merge never moves a session BACKWARDS.
func TestMergeSessionNeverMovesTheSessionBack(t *testing.T) {
	newer := Account{
		Email:           "a@example.com",
		Cookies:         map[string]string{SessionCookieName: "new"},
		SessionUpdatedAt: "2026-12-11T11:00:00Z",
	}
	older := Account{
		Email:           "a@example.com",
		Cookies:         map[string]string{SessionCookieName: "old"},
		SessionUpdatedAt: "2026-12-11T10:00:00Z",
	}
	merged := MergeSession(newer, older)
	if merged.SessionCookie() != "new" {
		t.Errorf("the merged cookie = %q, want the newer one to survive", merged.SessionCookie())
	}
}

// A cookie without a marker is the oldest of all, so a timed cookie always
// beats it. An import carries no marker, and a sync's cookie does.
func TestAnUntimedCookieLosesToATimedOne(t *testing.T) {
	untimed := Account{Email: "a@example.com", Cookies: map[string]string{SessionCookieName: "imported"}}
	timed := Account{
		Email:           "a@example.com",
		Cookies:         map[string]string{SessionCookieName: "renewed"},
		SessionUpdatedAt: "2026-12-11T11:00:00Z",
	}
	if !NewerSession(timed, untimed) {
		t.Fatal("a timed cookie is not newer than an untimed one")
	}
	merged := MergeSession(untimed, timed)
	if merged.SessionCookie() != "renewed" {
		t.Errorf("the merged cookie = %q, want the timed one", merged.SessionCookie())
	}
}

// The merged account must not share the other account's cookie map: a later
// renewal would rewrite the merged account's cookie too.
func TestMergeSessionCopiesTheCookieMap(t *testing.T) {
	other := Account{
		Email:           "a@example.com",
		Cookies:         map[string]string{SessionCookieName: "new"},
		SessionUpdatedAt: "2026-12-11T11:00:00Z",
	}
	preferred := Account{Email: "a@example.com"}
	merged := MergeSession(preferred, other)
	merged.Cookies[SessionCookieName] = "changed-afterwards"
	if other.Cookies[SessionCookieName] != "new" {
		t.Error("the merge left the two accounts sharing one cookie map")
	}
}

// A dead account is marked, not paused: the mark travels with the account.
func TestMarkDeadStampsTheAccount(t *testing.T) {
	account := Account{Email: "a@example.com"}
	if account.IsDead() {
		t.Fatal("a fresh account is dead")
	}
	at := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	account.MarkDead(at)
	if !account.IsDead() {
		t.Fatal("the marked account is not dead")
	}
	if got := account.DeadSince(); !got.Equal(at) {
		t.Errorf("the death mark = %s, want %s", got, at)
	}
}

// Only a session issued AFTER the account died brings it back.
//
// A sync that carries the same stale cookie cannot revive the account: the
// stale cookie is the one that could not work.
func TestReviveNeedsASessionFresherThanTheDeathMark(t *testing.T) {
	death := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		name      string
		sessionAt time.Time
		want      bool
	}{
		{name: "a session issued before the death does not revive", sessionAt: death.Add(-time.Hour), want: false},
		{name: "a session issued at the death does not revive", sessionAt: death, want: false},
		{name: "a session issued after the death revives", sessionAt: death.Add(time.Hour), want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			account := Account{Email: "a@example.com"}
			account.MarkDead(death)
			session := Account{
				Email:           "a@example.com",
				SessionUpdatedAt: SessionMarker(tt.sessionAt),
			}
			if got := account.Revive(session); got != tt.want {
				t.Errorf("Revive() = %v, want %v", got, tt.want)
			}
			if account.IsDead() != !tt.want {
				t.Errorf("the account's dead state = %v, want %v", account.IsDead(), !tt.want)
			}
		})
	}
}

// A death mark with no readable moment cannot be compared, so the account
// stays dead. Guessing "revived" would put the account back into the
// rotation with the cookie that failed.
func TestReviveLeavesAnUnreadableDeathMarkAlone(t *testing.T) {
	account := Account{Email: "a@example.com", DeadAt: "not a moment"}
	session := Account{Email: "a@example.com", SessionUpdatedAt: "2026-12-11T11:00:00Z"}
	if account.Revive(session) {
		t.Error("an account with an unreadable death mark was revived")
	}
	if !account.IsDead() {
		t.Error("the account lost its death mark")
	}
}

// A dead account is not a candidate, and it is not alive.
//
// A ten-minute lock would put it back into the rotation with the cookie
// that could not work; the death mark does not expire.
func TestADeadAccountIsNotACandidateAndNotAlive(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	accounts := []Account{testAccount("dead@example.com"), testAccount("live@example.com")}
	pool := NewPool(accounts, WithClock(pinnedClock(now)))
	pool.MarkDead("dead@example.com", now)

	candidates := pool.Candidates(now)
	if len(candidates) != 1 || candidates[0].Email != "live@example.com" {
		t.Fatalf("candidates = %v, want only the live account", candidates)
	}
	if got := pool.Alive(now); got != 1 {
		t.Errorf("Alive() = %d, want 1 — a dead account cannot serve", got)
	}
	if got := pool.DeadCount(); got != 1 {
		t.Errorf("DeadCount() = %d, want 1", got)
	}
	// The lock that used to park a dead account does not bring it back:
	// the death mark outlives the lock.
	later := now.Add(time.Hour)
	if got := len(pool.Candidates(later)); got != 1 {
		t.Errorf("candidates after the lock window = %d, want 1", got)
	}
}

// A revived account comes back into the rotation.
func TestARevivedAccountIsACandidateAgain(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	pool := NewPool([]Account{testAccount("a@example.com")}, WithClock(pinnedClock(now)))
	pool.MarkDead("a@example.com", now)
	if len(pool.Candidates(now)) != 0 {
		t.Fatal("a dead account is a candidate")
	}
	session := Account{
		Email:           "a@example.com",
		SessionUpdatedAt: SessionMarker(now.Add(time.Hour)),
	}
	if !pool.ApplySession("a@example.com", session) {
		t.Fatal("the account was not revived by a fresher session")
	}
	if len(pool.Candidates(now)) != 1 {
		t.Error("a revived account is not a candidate")
	}
}

// A revived account serves with the NEW cookie.
//
// The account was dead because its cookie could not work. A revival that
// leaves the old cookie in the pool would put the account back into the
// rotation with exactly the cookie that killed it.
func TestARevivedAccountCarriesTheNewCookie(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	account := testAccount("a@example.com")
	account.Cookies = map[string]string{SessionCookieName: "stale"}
	pool := NewPool([]Account{account}, WithClock(pinnedClock(now)))
	pool.MarkDead("a@example.com", now)

	session := Account{
		Email:           "a@example.com",
		Cookies:         map[string]string{SessionCookieName: "refreshed"},
		SessionUpdatedAt: SessionMarker(now.Add(time.Hour)),
	}
	if !pool.ApplySession("a@example.com", session) {
		t.Fatal("the account was not revived by a fresher session")
	}
	candidates := pool.Candidates(now)
	if len(candidates) != 1 {
		t.Fatalf("candidates = %d, want 1", len(candidates))
	}
	if got := candidates[0].SessionCookie(); got != "refreshed" {
		t.Errorf("the candidate's cookie = %q, want the refreshed one", got)
	}
}

// A session that is NOT fresher does not replace the account's cookie.
//
// The pool may hold a cookie the row does not know about yet, and an older
// sync payload must not undo it.
func TestApplySessionKeepsTheFresherCookie(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	account := testAccount("a@example.com")
	account.Cookies = map[string]string{SessionCookieName: "fresh"}
	account.SessionUpdatedAt = SessionMarker(now)
	pool := NewPool([]Account{account}, WithClock(pinnedClock(now)))

	older := Account{
		Email:           "a@example.com",
		Cookies:         map[string]string{SessionCookieName: "older"},
		SessionUpdatedAt: SessionMarker(now.Add(-time.Hour)),
	}
	// The account is not dead, so nothing is revived.
	pool.ApplySession("a@example.com", older)
	snapshot := pool.Snapshot()
	if got := snapshot[0].SessionCookie(); got != "fresh" {
		t.Errorf("the account's cookie = %q, want the fresher one to survive", got)
	}
}

// The pool's counts are counts: a dead account is not connected.
func TestPoolStatsLeaveADeadAccountOutOfConnected(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	spent := testAccount("spent@example.com")
	spent.TurnsUsed = TurnsPerDay
	spent.Day = now.Format("2006-01-02")
	dead := testAccount("dead@example.com")
	dead.DeadAt = SessionMarker(now)
	accounts := []Account{testAccount("live@example.com"), spent, dead}

	stats := Stats(accounts, now)
	if stats.Total != 3 {
		t.Errorf("Total = %d, want 3", stats.Total)
	}
	if stats.Connected != 1 {
		t.Errorf("Connected = %d, want 1 — a dead account is not connected", stats.Connected)
	}
	if stats.Exhausted != 1 {
		t.Errorf("Exhausted = %d, want 1", stats.Exhausted)
	}
	if stats.Dead != 1 {
		t.Errorf("Dead = %d, want 1", stats.Dead)
	}
}
