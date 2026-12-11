package lebrel

import (
	"testing"

	json "encoding/json/v2"
)

// The turn counter's round trip through a connection row.
//
// The counter is the free allowance, and it travels through a JSON document
// on the way to the database and back. The number type in a decoded document
// depends on the decoder: an `any`-shaped JSON document carries a float64,
// while a value built in Go carries an int. Reading only one of the two
// silently drops the counter, and the account then looks like it never spent
// a turn.
func TestAccountFromMapReadsTheTurnCounter(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    int
		wantDay string
	}{
		{
			name:    "a decoded json document carries the counter",
			raw:     `{"email":"a@example.com","turnsUsed":7,"day":"2026-12-11"}`,
			want:    7,
			wantDay: "2026-12-11",
		},
		{
			name:    "the bridge's own field name carries the counter",
			raw:     `{"email":"a@example.com","turns_used":3,"day":"2026-12-11"}`,
			want:    3,
			wantDay: "2026-12-11",
		},
		{
			name:    "a counter of zero is a counter, not a missing field",
			raw:     `{"email":"a@example.com","turnsUsed":0}`,
			want:    0,
			wantDay: "",
		},
		{
			name:    "an account without a counter starts fresh",
			raw:     `{"email":"a@example.com"}`,
			want:    0,
			wantDay: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var decoded map[string]any
			if err := json.Unmarshal([]byte(tt.raw), &decoded); err != nil {
				t.Fatalf("decode the account: %v", err)
			}
			account, ok := AccountFromMap(decoded)
			if !ok {
				t.Fatal("AccountFromMap rejected the account")
			}
			if account.TurnsUsed != tt.want {
				t.Errorf("TurnsUsed = %d, want %d", account.TurnsUsed, tt.want)
			}
			if account.Day != tt.wantDay {
				t.Errorf("Day = %q, want %q", account.Day, tt.wantDay)
			}
		})
	}
}

// A value built in Go carries an int, not a float64, and it must read the
// same way.
func TestAccountFromMapReadsAGoBuiltAccount(t *testing.T) {
	account, ok := AccountFromMap(map[string]any{
		"email":     "a@example.com",
		"turnsUsed": 12,
		"day":       "2026-12-11",
	})
	if !ok {
		t.Fatal("AccountFromMap rejected the account")
	}
	if account.TurnsUsed != 12 {
		t.Errorf("TurnsUsed = %d, want 12", account.TurnsUsed)
	}
}

// The session cookie is the credential that spends the allowance, so it has
// to survive the same round trip.
func TestAccountFromMapReadsTheSessionCookie(t *testing.T) {
	account, ok := AccountFromMap(map[string]any{
		"email": "a@example.com",
		"cookies": map[string]any{
			SessionCookieName: "the-session-value",
		},
	})
	if !ok {
		t.Fatal("AccountFromMap rejected the account")
	}
	if !account.HasSession() {
		t.Error("the session cookie was lost on the way through")
	}
	if account.SessionCookie() != "the-session-value" {
		t.Errorf("SessionCookie() = %q, want %q", account.SessionCookie(), "the-session-value")
	}
}
