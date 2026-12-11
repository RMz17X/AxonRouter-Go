package dashboard

import (
	"testing"

	jsontext "encoding/json/jsontext"

	"axonrouter/proxy/internal/lebrel"
)

// The sync reads the picture counters out of the payload in both spellings the
// connection rows use, so an operator's hand-written file and the sync job's
// payload land the same way.
func TestLebrelSyncParseAccountsReadsImageCounters(t *testing.T) {
	payload := `[
		{"email":"a@example.com","cookies":{"` + lebrel.SessionCookieName + `":"tok"},"turns_used":3,"day":"2026-12-11","images_used":5,"image_day":"2026-12-11"},
		{"email":"b@example.com","cookies":{"` + lebrel.SessionCookieName + `":"tok"},"turnsUsed":1,"day":"2026-12-11","imagesUsed":2,"imageDay":"2026-12-11"}
	]`
	accounts, invalid := lebrelSyncParseAccounts(jsontext.Value([]byte(payload)))
	if invalid != 0 {
		t.Fatalf("skipped %d entries, want 0", invalid)
	}
	if len(accounts) != 2 {
		t.Fatalf("parsed %d accounts, want 2", len(accounts))
	}
	first := accounts[0]
	if first.ImagesUsed != 5 || first.ImageDay != "2026-12-11" {
		t.Errorf("snake_case picture counter = %d/%q, want 5/2026-12-11", first.ImagesUsed, first.ImageDay)
	}
	second := accounts[1]
	if second.ImagesUsed != 2 || second.ImageDay != "2026-12-11" {
		t.Errorf("camelCase picture counter = %d/%q, want 2/2026-12-11", second.ImagesUsed, second.ImageDay)
	}
}

// The sync merges the two allowances independently: a source that knows only
// the chat counter must not drag the picture counter backwards, and the
// reverse. Both follow the never-backwards rule.
func TestLebrelMergeAccountCountersKeepsBothAllowances(t *testing.T) {
	tests := []struct {
		name         string
		incoming     lebrel.Account
		stored       *lebrel.Account
		live         *lebrel.Account
		wantTurns    int
		wantDay      string
		wantImages   int
		wantImageDay string
	}{
		{
			name:      "no prior reading keeps the incoming counters",
			incoming:  lebrel.Account{Email: "a@example.com", TurnsUsed: 2, Day: "2026-12-11", ImagesUsed: 1, ImageDay: "2026-12-11"},
			wantTurns: 2, wantDay: "2026-12-11", wantImages: 1, wantImageDay: "2026-12-11",
		},
		{
			name:      "a source that knows only chat keeps the stored pictures",
			incoming:  lebrel.Account{Email: "a@example.com", TurnsUsed: 2, Day: "2026-12-11"},
			stored:    &lebrel.Account{Email: "a@example.com", TurnsUsed: 7, Day: "2026-12-11", ImagesUsed: 4, ImageDay: "2026-12-11"},
			wantTurns: 7, wantDay: "2026-12-11", wantImages: 4, wantImageDay: "2026-12-11",
		},
		{
			name:       "a higher incoming picture counter wins",
			incoming:   lebrel.Account{Email: "a@example.com", ImagesUsed: 9, ImageDay: "2026-12-11"},
			stored:     &lebrel.Account{Email: "a@example.com", ImagesUsed: 3, ImageDay: "2026-12-11"},
			wantImages: 9, wantImageDay: "2026-12-11",
		},
		{
			name:       "a newer day resets the picture counter",
			incoming:   lebrel.Account{Email: "a@example.com", ImagesUsed: 0, ImageDay: "2026-12-12"},
			stored:     &lebrel.Account{Email: "a@example.com", ImagesUsed: 20, ImageDay: "2026-12-11"},
			wantImages: 0, wantImageDay: "2026-12-12",
		},
		{
			name:       "the live pool is ahead of the stored row",
			incoming:   lebrel.Account{Email: "a@example.com", ImagesUsed: 1, ImageDay: "2026-12-11"},
			stored:     &lebrel.Account{Email: "a@example.com", ImagesUsed: 1, ImageDay: "2026-12-11"},
			live:       &lebrel.Account{Email: "a@example.com", ImagesUsed: 3, ImageDay: "2026-12-11"},
			wantImages: 3, wantImageDay: "2026-12-11",
		},
		{
			name:      "the chat and picture counters never mix",
			incoming:  lebrel.Account{Email: "a@example.com", TurnsUsed: 5, Day: "2026-12-11", ImagesUsed: 0, ImageDay: "2026-12-11"},
			stored:    &lebrel.Account{Email: "a@example.com", TurnsUsed: 5, Day: "2026-12-11", ImagesUsed: 6, ImageDay: "2026-12-11"},
			wantTurns: 5, wantDay: "2026-12-11", wantImages: 6, wantImageDay: "2026-12-11",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := lebrelMergeAccountCounters(tt.incoming, tt.stored, tt.live)
			if got.TurnsUsed != tt.wantTurns || got.Day != tt.wantDay {
				t.Errorf("chat counter = %d/%q, want %d/%q", got.TurnsUsed, got.Day, tt.wantTurns, tt.wantDay)
			}
			if got.ImagesUsed != tt.wantImages || got.ImageDay != tt.wantImageDay {
				t.Errorf("picture counter = %d/%q, want %d/%q", got.ImagesUsed, got.ImageDay, tt.wantImages, tt.wantImageDay)
			}
		})
	}
}
