package lebrel

import (
	"testing"
	"time"
)

// The picture allowance is a second counter on the same account, and it comes
// back at the UTC day boundary independently of the chat counter.
func TestAccountImageCounterRollsAtUTCDayBoundary(t *testing.T) {
	day1 := time.Date(2026, 12, 11, 23, 59, 0, 0, time.UTC)
	day2 := time.Date(2026, 12, 12, 0, 1, 0, 0, time.UTC)

	account := testAccount("a@example.com")
	account.RollDay(day1)
	account.NoteImage(day1)
	account.NoteImage(day1)
	account.NoteTurn(day1)

	if got := account.ImagesRemaining(day1); got != ImagesPerDay-2 {
		t.Fatalf("ImagesRemaining() = %d, want %d", got, ImagesPerDay-2)
	}
	if got := account.ImagesRemaining(day2); got != ImagesPerDay {
		t.Fatalf("ImagesRemaining() after the reset = %d, want %d", got, ImagesPerDay)
	}
	if account.ImagesUsed != 0 {
		t.Errorf("ImagesUsed after the reset = %d, want 0", account.ImagesUsed)
	}
}

// Spending every picture does not touch the chat allowance, and spending every
// chat turn does not touch the pictures: the upstream meters them separately,
// so an account out of one still serves the other in full.
func TestAccountImageAndChatAllowancesAreSeparate(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)

	imagesSpent := testAccount("images@example.com")
	imagesSpent.RollDay(now)
	for i := 0; i < ImagesPerDay; i++ {
		imagesSpent.NoteImage(now)
	}
	if !imagesSpent.ImagesExhausted(now) {
		t.Fatal("the account should be out of pictures")
	}
	if imagesSpent.Exhausted(now) {
		t.Error("spending the picture allowance exhausted the chat turns")
	}
	if got := imagesSpent.Remaining(now); got != TurnsPerDay {
		t.Errorf("Remaining() = %d, want the full chat allowance %d", got, TurnsPerDay)
	}

	turnsSpent := testAccount("turns@example.com")
	turnsSpent.RollDay(now)
	for i := 0; i < TurnsPerDay; i++ {
		turnsSpent.NoteTurn(now)
	}
	if !turnsSpent.Exhausted(now) {
		t.Fatal("the account should be out of chat turns")
	}
	if turnsSpent.ImagesExhausted(now) {
		t.Error("spending the chat turns exhausted the picture allowance")
	}
	if got := turnsSpent.ImagesRemaining(now); got != ImagesPerDay {
		t.Errorf("ImagesRemaining() = %d, want the full picture allowance %d", got, ImagesPerDay)
	}
}

// The picture lane has its own rotation. Advancing the chat rotation must not
// decide where the picture lane starts, or the two lanes interleave and one
// lane's traffic skews the other's spread.
func TestPoolImageCandidatesRotateIndependently(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	pool := NewPool([]Account{
		testAccount("a@example.com"),
		testAccount("b@example.com"),
		testAccount("c@example.com"),
	}, WithClock(pinnedClock(now)))

	// Three chat rotations: the chat cursor is back where it started.
	for i := 0; i < 3; i++ {
		pool.Candidates(now)
	}
	first := pool.ImageCandidates(now)
	if len(first) != 3 || first[0].Email != "a@example.com" {
		t.Fatalf("first ImageCandidates() = %v, want the rotation to start at a@example.com", first)
	}
	second := pool.ImageCandidates(now)
	if len(second) != 3 || second[0].Email != "b@example.com" {
		t.Fatalf("second ImageCandidates() = %v, want b@example.com first", second)
	}
	// And the picture rotation left the chat one where it was.
	chat := pool.Candidates(now)
	if len(chat) != 3 || chat[0].Email != "a@example.com" {
		t.Fatalf("Candidates() = %v, want the chart rotation untouched by the picture lane", chat)
	}
}

// An account out of pictures is skipped by the picture lane and still offered
// by the chat lane.
func TestPoolImageCandidatesSkipExhaustedAccounts(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	spent := testAccount("spent@example.com")
	spent.RollDay(now)
	spent.ImagesUsed = ImagesPerDay
	spent.ImageDay = now.Format("2006-01-02")

	pool := NewPool([]Account{spent, testAccount("fresh@example.com")}, WithClock(pinnedClock(now)))

	images := pool.ImageCandidates(now)
	if len(images) != 1 || images[0].Email != "fresh@example.com" {
		t.Fatalf("ImageCandidates() = %v, want only the account with pictures left", images)
	}
	chat := pool.Candidates(now)
	if len(chat) != 2 {
		t.Fatalf("Candidates() = %v, want both accounts — the picture allowance does not gate chat", chat)
	}
}

// A picture-lane lock parks the account for pictures only.
func TestPoolLockImageLeavesChatUsable(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	pool := NewPool([]Account{testAccount("a@example.com")}, WithClock(pinnedClock(now)))

	pool.LockImage("a@example.com", "out of pictures", now.Add(time.Hour))

	if got := pool.ImageCandidates(now); len(got) != 0 {
		t.Fatalf("ImageCandidates() = %v, want none — the account is parked for the picture lane", got)
	}
	if got := pool.Candidates(now); len(got) != 1 {
		t.Fatalf("Candidates() = %v, want the account still serving chat", got)
	}
}

// A fresh session clears both lanes' locks: the account was wrong, not the
// allowance.
func TestPoolUpdateSessionClearsTheImageLock(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	pool := NewPool([]Account{testAccount("a@example.com")}, WithClock(pinnedClock(now)))
	pool.LockImage("a@example.com", "stale session", now.Add(time.Hour))

	pool.UpdateSession("a@example.com", map[string]string{SessionCookieName: "fresh"}, now)

	if got := pool.ImageCandidates(now); len(got) != 1 {
		t.Fatalf("ImageCandidates() = %v, want the account back after a fresh session", got)
	}
}

// NoteImage counts against the account the picture was served by.
func TestPoolNoteImage(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	pool := NewPool([]Account{testAccount("a@example.com")}, WithClock(pinnedClock(now)))

	pool.NoteImage("a@example.com", now)

	snapshot := pool.Snapshot()
	if len(snapshot) != 1 {
		t.Fatalf("Snapshot() holds %d accounts, want 1", len(snapshot))
	}
	if snapshot[0].ImagesUsed != 1 {
		t.Errorf("ImagesUsed = %d, want 1", snapshot[0].ImagesUsed)
	}
	if snapshot[0].TurnsUsed != 0 {
		t.Errorf("TurnsUsed = %d, want 0 — a picture is not a chat turn", snapshot[0].TurnsUsed)
	}
}
