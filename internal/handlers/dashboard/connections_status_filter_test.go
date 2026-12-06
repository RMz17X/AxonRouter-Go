package dashboard

import (
	"testing"
	"time"

	"axonrouter/proxy/internal/models"
)

func TestParseConnectionStatusFilter(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want connectionStatusFilter
	}{
		{name: "empty defaults to all", raw: "", want: connectionStatusAll},
		{name: "all maps to all", raw: "all", want: connectionStatusAll},
		{name: "ready normalized", raw: " Ready ", want: connectionStatusReady},
		{name: "disabled normalized", raw: "DISABLED", want: connectionStatusDisabled},
		{name: "unknown maps to all", raw: "something", want: connectionStatusAll},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := parseConnectionStatusFilter(tt.raw); got != tt.want {
				t.Errorf("parseConnectionStatusFilter(%q) = %q, want %q", tt.raw, got, tt.want)
			}
		})
	}
}

func TestFilterConnectionsByStatus(t *testing.T) {
	now := time.Now().UTC()
	future := now.Add(10 * time.Minute).Format(time.RFC3339)
	past := now.Add(-10 * time.Minute).Format(time.RFC3339)

	conns := []*models.ProviderConnection{
		{ID: "ready-new", IsActive: 1, Data: `{}`},
		{ID: "ready-success", IsActive: 1, Data: `{"testStatus":"active"}`},
		{ID: "ready-expired-lock", IsActive: 1, Data: `{"modelLock_m1":"` + past + `"}`},
		{ID: "disabled-toggle", IsActive: 0, Data: `{"testStatus":"disabled"}`},
		{ID: "disabled-status", IsActive: 1, Data: `{"testStatus":"disabled"}`},
		{ID: "disabled-fatal", IsActive: 1, Data: `{"lastError":{"message":"invalid_grant: token revoked"}}`},
		{ID: "locked-future", IsActive: 1, Data: `{"rateLimitedUntil":"` + future + `"}`},
		{ID: "error-conn", IsActive: 1, Data: `{"testStatus":"error"}`},
		{ID: "validation-conn", IsActive: 0, Data: `{"status":"validation_required"}`},
	}

	tests := []struct {
		name    string
		filter  connectionStatusFilter
		wantIDs []string
	}{
		{
			name:    "ready returns only active healthy connections",
			filter:  connectionStatusReady,
			wantIDs: []string{"ready-new", "ready-success", "ready-expired-lock"},
		},
		{
			name:    "disabled returns toggled off and fatally disabled connections",
			filter:  connectionStatusDisabled,
			wantIDs: []string{"disabled-toggle", "disabled-status", "disabled-fatal"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := filterConnectionsByStatus(conns, tt.filter, now)
			if len(got) != len(tt.wantIDs) {
				gotIDs := make([]string, len(got))
				for i, c := range got {
					gotIDs[i] = c.ID
				}
				t.Fatalf("filterConnectionsByStatus() got %v, want %v", gotIDs, tt.wantIDs)
			}
			for i, wantID := range tt.wantIDs {
				if got[i].ID != wantID {
					t.Errorf("got[%d].ID = %q, want %q", i, got[i].ID, wantID)
				}
			}
		})
	}
}
