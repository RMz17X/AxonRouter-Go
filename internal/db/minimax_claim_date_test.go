package db

import (
	"testing"
	"time"
)

// TestMinimaxClaimDateAt pins the WIB day boundary the check-in ledger and the
// sweep lease both key on. The upstream reward resets at Jakarta midnight, so
// the day label must roll over at 17:00 UTC, not 00:00 UTC: a UTC-keyed label
// would reset the guard seven hours after the reward and let a stale lease
// block the new day's first sweep.
func TestMinimaxClaimDateAt(t *testing.T) {
	pst := time.FixedZone("PST", -8*3600)

	tests := []struct {
		name string
		at   time.Time
		want string
	}{
		{
			name: "midnight WIB is the new day",
			at:   time.Date(2026, 12, 5, 17, 0, 0, 0, time.UTC),
			want: "2026-12-06",
		},
		{
			name: "one second before midnight WIB is the old day",
			at:   time.Date(2026, 12, 5, 16, 59, 59, 0, time.UTC),
			want: "2026-12-05",
		},
		{
			name: "midnight UTC is already 07:00 WIB same day",
			at:   time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC),
			want: "2026-12-05",
		},
		{
			name: "late-evening UTC rolls to the next WIB day",
			at:   time.Date(2026, 12, 5, 18, 30, 0, 0, time.UTC),
			want: "2026-12-06",
		},
		{
			name: "instant is converted, not the wall clock",
			at:   time.Date(2026, 12, 5, 9, 0, 0, 0, pst),
			want: "2026-12-06",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := MinimaxClaimDateAt(tt.at); got != tt.want {
				t.Errorf("MinimaxClaimDateAt(%s) = %q, want %q", tt.at.Format(time.RFC3339), got, tt.want)
			}
		})
	}
}
