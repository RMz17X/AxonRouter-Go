package lebrel

import (
	"testing"
	"time"
)

// pinnedClock returns a clock frozen at the given instant.
func pinnedClock(at time.Time) func() time.Time {
	return func() time.Time { return at }
}

// testAccount builds an account with a session cookie.
func testAccount(email string) Account {
	return Account{
		Email: email,
		Cookies: map[string]string{
			"__Secure-lebrel_identity.session_token": "token-" + email,
		},
	}
}

// The rotation spreads the allowance over the pool instead of always
// hitting the first account.
func TestPoolCandidatesRotate(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	accounts := []Account{testAccount("a@example.com"), testAccount("b@example.com"), testAccount("c@example.com")}
	pool := NewPool(accounts, WithClock(pinnedClock(now)))

	first := pool.Candidates(now)
	if len(first) != 3 {
		t.Fatalf("first Candidates() returned %d accounts, want 3", len(first))
	}
	if first[0].Email != "a@example.com" {
		t.Errorf("first candidate = %s, want a@example.com", first[0].Email)
	}
	second := pool.Candidates(now)
	if second[0].Email != "b@example.com" {
		t.Errorf("second candidate = %s, want b@example.com", second[0].Email)
	}
	third := pool.Candidates(now)
	if third[0].Email != "c@example.com" {
		t.Errorf("third candidate = %s, want c@example.com", third[0].Email)
	}
	fourth := pool.Candidates(now)
	if fourth[0].Email != "a@example.com" {
		t.Errorf("fourth candidate = %s, want a@example.com", fourth[0].Email)
	}
}

// An account without a session cookie cannot spend the free allowance, so
// it is not in the pool at all.
func TestPoolDropsAccountsWithoutSession(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	accounts := []Account{
		{Email: "no-session@example.com", Cookies: map[string]string{}},
		testAccount("with-session@example.com"),
	}
	pool := NewPool(accounts, WithClock(pinnedClock(now)))
	if pool.Len() != 1 {
		t.Fatalf("pool holds %d accounts, want 1", pool.Len())
	}
	candidates := pool.Candidates(now)
	if len(candidates) != 1 || candidates[0].Email != "with-session@example.com" {
		t.Fatalf("candidates = %v, want the account with a session", candidates)
	}
}

// The allowance is 20 turns per account per day, and the counter comes back
// at the UTC day boundary.
func TestPoolQuotaResetsAtUTCDayBoundary(t *testing.T) {
	day1 := time.Date(2026, 12, 11, 23, 59, 0, 0, time.UTC)
	day2 := time.Date(2026, 12, 12, 0, 1, 0, 0, time.UTC)
	account := testAccount("a@example.com")
	account.TurnsUsed = TurnsPerDay
	account.Day = day1.Format("2006-01-02")
	pool := NewPool([]Account{account}, WithClock(pinnedClock(day1)))

	if got := pool.Alive(day1); got != 0 {
		t.Fatalf("Alive() = %d, want 0 — the account spent its allowance", got)
	}
	if len(pool.Candidates(day1)) != 0 {
		t.Fatalf("Candidates() returned an exhausted account")
	}
	// The next UTC day the allowance is back.
	if got := pool.Alive(day2); got != 1 {
		t.Fatalf("Alive() = %d, want 1 — the allowance resets at 00:00 UTC", got)
	}
	candidates := pool.Candidates(day2)
	if len(candidates) != 1 {
		t.Fatalf("Candidates() returned %d accounts, want 1", len(candidates))
	}
	snapshot := pool.Snapshot()
	if snapshot[0].TurnsUsed != 0 {
		t.Errorf("turn counter = %d, want 0 after the day rolled", snapshot[0].TurnsUsed)
	}
}

// An account that spent its turns is skipped; the rest of the pool serves.
func TestPoolSkipsExhaustedAccounts(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	spent := testAccount("spent@example.com")
	spent.TurnsUsed = TurnsPerDay
	spent.Day = now.Format("2006-01-02")
	fresh := testAccount("fresh@example.com")
	pool := NewPool([]Account{spent, fresh}, WithClock(pinnedClock(now)))

	candidates := pool.Candidates(now)
	if len(candidates) != 1 || candidates[0].Email != "fresh@example.com" {
		t.Fatalf("candidates = %v, want only the fresh account", candidates)
	}
}

// A locked account is skipped until its lock runs out.
func TestPoolSkipsLockedAccounts(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	pool := NewPool([]Account{testAccount("a@example.com"), testAccount("b@example.com")}, WithClock(pinnedClock(now)))
	pool.Lock("a@example.com", "boom", now.Add(time.Minute))

	candidates := pool.Candidates(now)
	if len(candidates) != 1 || candidates[0].Email != "b@example.com" {
		t.Fatalf("candidates = %v, want only the unlocked account", candidates)
	}
	if got := pool.LockedCount(now); got != 1 {
		t.Errorf("LockedCount() = %d, want 1", got)
	}
	// Once the lock runs out the account is back.
	later := now.Add(2 * time.Minute)
	candidates = pool.Candidates(later)
	if len(candidates) != 2 {
		t.Fatalf("candidates = %v, want both accounts", candidates)
	}
}

// A failure that was upstream-wide takes the whole pool out of service if
// every account keeps its lock, so the pool is unlocked as a whole.
func TestPoolUnlockAllReleasesEveryLock(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	pool := NewPool([]Account{testAccount("a@example.com"), testAccount("b@example.com")}, WithClock(pinnedClock(now)))
	pool.Lock("a@example.com", "boom", now.Add(time.Hour))
	pool.Lock("b@example.com", "boom", now.Add(time.Hour))
	if got := pool.LockedCount(now); got != 2 {
		t.Fatalf("LockedCount() = %d, want 2", got)
	}
	pool.UnlockAll()
	if got := pool.LockedCount(now); got != 0 {
		t.Errorf("LockedCount() = %d, want 0 after UnlockAll", got)
	}
	if len(pool.Candidates(now)) != 2 {
		t.Errorf("Candidates() did not return both accounts after UnlockAll")
	}
}

// A turn is counted against the account that served it.
func TestPoolNoteTurnCountsAgainstTheAccount(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	pool := NewPool([]Account{testAccount("a@example.com"), testAccount("b@example.com")}, WithClock(pinnedClock(now)))
	pool.NoteTurn("a@example.com", now)
	snapshot := pool.Snapshot()
	if snapshot[0].TurnsUsed != 1 {
		t.Errorf("turns used = %d, want 1", snapshot[0].TurnsUsed)
	}
	if snapshot[1].TurnsUsed != 0 {
		t.Errorf("turns used = %d, want 0", snapshot[1].TurnsUsed)
	}
}

// A fresh session replaces the stale one and clears the account's lock.
func TestPoolUpdateSession(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	pool := NewPool([]Account{testAccount("a@example.com")}, WithClock(pinnedClock(now)))
	pool.Lock("a@example.com", "expired", now.Add(time.Hour))
	fresh := map[string]string{"__Secure-lebrel_identity.session_token": "fresh"}
	if !pool.UpdateSession("a@example.com", fresh, now) {
		t.Fatalf("UpdateSession() reported no such account")
	}
	snapshot := pool.Snapshot()
	if snapshot[0].SessionCookie() != "fresh" {
		t.Errorf("session cookie = %q, want the fresh one", snapshot[0].SessionCookie())
	}
	if got := snapshot[0].SessionUpdatedAt; got != SessionMarker(now) {
		t.Errorf("the freshness marker = %q, want %q", got, SessionMarker(now))
	}
	if got := pool.LockedCount(now); got != 0 {
		t.Errorf("LockedCount() = %d, want 0 — a fresh session clears the lock", got)
	}
	if pool.UpdateSession("missing@example.com", fresh, now) {
		t.Errorf("UpdateSession() reported success for an unknown account")
	}
}

// The account file the bridge reads parses into the pool's accounts, and a
// malformed line costs the pool only that line.
func TestParseAccountsJSONL(t *testing.T) {
	data := []byte(`{"email":"a@example.com","password":"pw","cookies":{"__Secure-lebrel_identity.session_token":"tok-a"},"api_key":"leb_live_a","turns_used":3,"day":"2026-12-11"}
not json at all
{"email":"","password":"pw"}
{"email":"b@example.com","password":"pw","cookies":{"__Secure-lebrel_identity.session_token":"tok-b"}}
`)
	accounts, err := ParseAccountsJSONL(data)
	if err != nil {
		t.Fatalf("ParseAccountsJSONL: %v", err)
	}
	if len(accounts) != 2 {
		t.Fatalf("parsed %d accounts, want 2", len(accounts))
	}
	if accounts[0].Email != "a@example.com" {
		t.Errorf("first account = %s, want a@example.com", accounts[0].Email)
	}
	if accounts[0].TurnsUsed != 3 {
		t.Errorf("turns used = %d, want 3", accounts[0].TurnsUsed)
	}
	if accounts[0].APIKey != "leb_live_a" {
		t.Errorf("api key = %q, want leb_live_a", accounts[0].APIKey)
	}
	if accounts[0].SessionCookie() != "tok-a" {
		t.Errorf("session cookie = %q, want tok-a", accounts[0].SessionCookie())
	}
	if accounts[1].SessionCookie() != "tok-b" {
		t.Errorf("session cookie = %q, want tok-b", accounts[1].SessionCookie())
	}
}

// The pool's own file format round-trips.
func TestMarshalAccountsJSONLRoundTrip(t *testing.T) {
	accounts := []Account{
		{Email: "a@example.com", Password: "pw", Cookies: map[string]string{"__Secure-lebrel_identity.session_token": "tok-a"}, TurnsUsed: 4, Day: "2026-12-11"},
	}
	encoded, err := MarshalAccountsJSONL(accounts)
	if err != nil {
		t.Fatalf("MarshalAccountsJSONL: %v", err)
	}
	back, err := ParseAccountsJSONL(encoded)
	if err != nil {
		t.Fatalf("ParseAccountsJSONL: %v", err)
	}
	if len(back) != 1 {
		t.Fatalf("parsed %d accounts, want 1", len(back))
	}
	if back[0].Email != accounts[0].Email || back[0].TurnsUsed != accounts[0].TurnsUsed {
		t.Errorf("round trip lost data: %+v", back[0])
	}
	if back[0].SessionCookie() != "tok-a" {
		t.Errorf("round trip lost the session cookie")
	}
}

// The session cookie is read from the upstream's own name, and from a
// variant of it.
func TestSessionCookieValue(t *testing.T) {
	tests := []struct {
		name    string
		cookies map[string]string
		want    string
	}{
		{name: "the secure name wins", cookies: map[string]string{
			"__Secure-lebrel_identity.session_token": "secure",
			"lebrel_identity.session_token":          "plain",
		}, want: "secure"},
		{name: "the plain name is the fallback", cookies: map[string]string{
			"lebrel_identity.session_token": "plain",
		}, want: "plain"},
		{name: "any session_token name is accepted", cookies: map[string]string{
			"some_other.session_token": "other",
		}, want: "other"},
		{name: "no cookie at all", cookies: map[string]string{"other": "x"}, want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := sessionCookieValue(tt.cookies); got != tt.want {
				t.Errorf("sessionCookieValue() = %q, want %q", got, tt.want)
			}
		})
	}
}
