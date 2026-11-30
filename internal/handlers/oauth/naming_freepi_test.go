package oauth

import "testing"

func TestPickFreePiName(t *testing.T) {
	tests := []struct {
		name  string
		taken []string
		want  string
	}{
		{name: "first account takes the base label", taken: nil, want: "free-pi"},
		{name: "second account takes the next number", taken: []string{"free-pi"}, want: "free-pi 2"},
		{name: "third account skips a gap", taken: []string{"free-pi", "free-pi 2"}, want: "free-pi 3"},
		{name: "removed middle label is reused", taken: []string{"free-pi", "free-pi 3"}, want: "free-pi 2"},
		{name: "unrelated labels are ignored", taken: []string{"ZCode", "CodeBuddy"}, want: "free-pi"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			taken := make(map[string]bool, len(tt.taken))
			for _, n := range tt.taken {
				taken[n] = true
			}
			if got := pickFreePiName(taken); got != tt.want {
				t.Fatalf("pickFreePiName(%v) = %q, want %q", tt.taken, got, tt.want)
			}
		})
	}
}
