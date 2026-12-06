package dashboard

import (
	"net/http"
	"net/url"
	"testing"
)

// The roster's `status` query parameter is normalized to the two buckets the
// SQL page query understands, and anything unrecognized means "no status
// filter" — a typo in a bookmarked URL must not silently show an empty list.
func TestConnectionStatusFilterParam(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{name: "absent means no filter", raw: "", want: ""},
		{name: "all means no filter", raw: "all", want: ""},
		{name: "unknown means no filter", raw: "something-else", want: ""},
		{name: "active", raw: "active", want: "active"},
		{name: "active is trimmed and case-folded", raw: "  ACTIVE ", want: "active"},
		{name: "enabled is an alias for active", raw: "enabled", want: "active"},
		{name: "ready is an alias for active", raw: "ready", want: "active"},
		{name: "inactive", raw: "inactive", want: "inactive"},
		{name: "disabled is an alias for inactive", raw: "Disabled", want: "inactive"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target := "/api/connections?provider=x"
			if tt.raw != "" {
				target += "&status=" + url.QueryEscape(tt.raw)
			}
			r, err := http.NewRequest(http.MethodGet, target, nil)
			if err != nil {
				t.Fatalf("NewRequest: %v", err)
			}
			if got := connectionStatusFilterParam(r); got != tt.want {
				t.Errorf("connectionStatusFilterParam(status=%q) = %q, want %q", tt.raw, got, tt.want)
			}
		})
	}
}
