package chat

import (
	"testing"
	"time"

	"axonrouter/proxy/internal/lebrel"
	"axonrouter/proxy/internal/models"
	"axonrouter/proxy/internal/providers"
)

// lebrelSelectorRow builds a lebrel account row with the given counters and
// marks.
//
// The row IS the account: the pool used to live in a single row, and the
// accounts became rows so the selector could rotate over them like every
// other provider's accounts.
func lebrelSelectorRow(t *testing.T, email string, turnsUsed int, day string, deadAt string) *models.ProviderConnection {
	t.Helper()
	account := lebrel.Account{
		Email:      email,
		Password:   "pw",
		Cookies:    map[string]string{lebrel.SessionCookieName: "the-session-value"},
		TurnsUsed:  turnsUsed,
		Day:        day,
		ImagesUsed: turnsUsed,
		ImageDay:   day,
		DeadAt:     deadAt,
	}
	data, err := lebrel.EncodeRowData(account)
	if err != nil {
		t.Fatalf("encode the account row: %v", err)
	}
	return &models.ProviderConnection{
		ID:       lebrel.AccountRowID(email),
		Provider: providers.LebrelID,
		AuthType: providers.AuthTypeSessions,
		IsActive: 1,
		Data:     data,
	}
}

// An account that spent its daily allowance must not be selected: it can
// answer nothing until the 00:00 UTC reset, and the selector has to keep it
// out of the rotation instead of burning a turn on the refusal.
//
// The instant it comes back is the next UTC midnight — not "in an hour" and
// not "tomorrow, some time" — because that is when the upstream resets the
// allowance.
func TestLebrelAccountBlockedUntilTheDailyReset(t *testing.T) {
	today := time.Now().UTC().Format("2006-01-02")
	row := lebrelSelectorRow(t, "a@example.com", lebrel.TurnsPerDay, today, "")

	until, blocked := lebrelAccountBlockedUntil(row, time.Now())
	if !blocked {
		t.Fatal("a spent account was not blocked")
	}
	want := lebrel.NextReset(time.Now())
	if !until.Equal(want) {
		t.Errorf("the account comes back at %s, want the next UTC midnight %s",
			until.Format(time.RFC3339), want.Format(time.RFC3339))
	}
}

// An account with turns left is selectable: the selector must not skip it.
func TestLebrelAccountWithTurnsLeftIsNotBlocked(t *testing.T) {
	today := time.Now().UTC().Format("2006-01-02")
	row := lebrelSelectorRow(t, "a@example.com", 3, today, "")

	if until, blocked := lebrelAccountBlockedUntil(row, time.Now()); blocked {
		t.Errorf("an account with turns left was blocked until %s", until)
	}
}

// Yesterday's counter is yesterday's allowance: the row comes back at the
// UTC day roll-over, exactly like the pool's own admission rule.
func TestLebrelAccountFromYesterdayIsNotBlocked(t *testing.T) {
	yesterday := time.Now().UTC().AddDate(0, 0, -1).Format("2006-01-02")
	row := lebrelSelectorRow(t, "a@example.com", lebrel.TurnsPerDay, yesterday, "")

	if until, blocked := lebrelAccountBlockedUntil(row, time.Now()); blocked {
		t.Errorf("an account whose day rolled over was blocked until %s", until)
	}
}

// A dead account must not be selected.
//
// The account's session was refused and could not be renewed, so it stays
// out of the rotation until a sync brings a session fresher than its death
// mark. The instant it comes back is therefore "not before a sync", not a
// timer: a timer would put the account back into the rotation with the
// cookie that could not work.
func TestLebrelDeadAccountStaysOutOfTheRotation(t *testing.T) {
	today := time.Now().UTC().Format("2006-01-02")
	row := lebrelSelectorRow(t, "a@example.com", 0, today, "2026-12-11T10:00:00Z")

	until, blocked := lebrelAccountBlockedUntil(row, time.Now())
	if !blocked {
		t.Fatal("a dead account was not blocked")
	}
	// The instant is the far future: no timer produces a working session.
	if until.Before(time.Now().AddDate(10, 0, 0)) {
		t.Errorf("a dead account comes back at %s, want no timer at all", until.Format(time.RFC3339))
	}
}

// Another provider's rows are untouched: the lebrel rule must not skip a
// deepseek connection that happens to carry a cooldown-shaped payload.
func TestLebrelAccountRuleLeavesOtherProvidersAlone(t *testing.T) {
	row := &models.ProviderConnection{
		ID:       "deepseek-conn",
		Provider: "deepseek",
		AuthType: providers.AuthTypeAPIKey,
		IsActive: 1,
		Data:     `{"apiKey":"sk-x"}`,
	}
	if until, blocked := lebrelAccountBlockedUntil(row, time.Now()); blocked {
		t.Errorf("another provider's row was blocked until %s", until)
	}
}

// A lebrel BRIDGE connection carries no account, so the rule has nothing to
// say about it: the operator runs the bridge themselves.
func TestLebrelAccountRuleLeavesABridgeConnectionAlone(t *testing.T) {
	row := &models.ProviderConnection{
		ID:       "lebrel-bridge",
		Provider: providers.LebrelID,
		AuthType: providers.AuthTypeSessions,
		IsActive: 1,
		Data:     `{"baseUrl":"http://127.0.0.1:8897","apiKey":"bridge-key"}`,
	}
	if until, blocked := lebrelAccountBlockedUntil(row, time.Now()); blocked {
		t.Errorf("a bridge connection was blocked until %s", until)
	}
}
