package dashboard

import (
	"net/http"
	"strings"
	"testing"

	"axonrouter/proxy/internal/models"
)

func TestFreePiDiagnoseVerdict(t *testing.T) {
	tests := []struct {
		name string
		me   map[string]any
		chat map[string]any
		want string
	}{
		{
			name: "dead token",
			me:   map[string]any{"status": http.StatusUnauthorized},
			chat: map[string]any{"status": 0},
			want: "rejected the session token",
		},
		{
			name: "healthy token and lane",
			me:   map[string]any{"status": http.StatusOK},
			chat: map[string]any{"status": http.StatusOK},
			want: "healthy",
		},
		{
			name: "ip level limiter without a code",
			me:   map[string]any{"status": http.StatusOK},
			chat: map[string]any{"status": http.StatusTooManyRequests},
			want: "IP-level limiter",
		},
		{
			name: "allowance cap",
			me:   map[string]any{"status": http.StatusOK},
			chat: map[string]any{"status": http.StatusTooManyRequests, "code": "daily_cap"},
			want: "different token on the same gateway IP will hit the same limit",
		},
		{
			name: "seat scoped refusal",
			me:   map[string]any{"status": http.StatusOK},
			chat: map[string]any{"status": http.StatusForbidden, "code": "model_requires_credits"},
			want: "per model",
		},
		{
			name: "network failure",
			me:   map[string]any{"status": http.StatusOK},
			chat: map[string]any{"status": 0},
			want: "could not reach free-pi",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := freePiDiagnoseVerdict(map[string]any{"me": tt.me, "chat": tt.chat})
			if !strings.Contains(got, tt.want) {
				t.Fatalf("verdict = %q, want it to contain %q", got, tt.want)
			}
		})
	}
}

func TestFreePiConnectionStateReportsLocksAndParking(t *testing.T) {
	name := "free-pi"
	active := 1
	idle := 0
	conns := []*models.ProviderConnection{
		{
			ID:       "conn-parked",
			Name:     &name,
			IsActive: active,
			Data:     `{"apiKey":"tok","rateLimitedUntil":"2026-12-01T04:00:00Z","modelLock_particle":123}`,
		},
		{
			ID:       "conn-fine",
			Name:     &name,
			IsActive: idle,
			Data:     `{"apiKey":"tok2"}`,
		},
	}
	states := freePiConnectionState(conns)
	if len(states) != 2 {
		t.Fatalf("states = %d, want 2", len(states))
	}
	if states[0]["rateLimitedUntil"] != "2026-12-01T04:00:00Z" {
		t.Fatalf("parked connection lost its cooldown: %+v", states[0])
	}
	locks, _ := states[0]["modelLocks"].([]string)
	if len(locks) != 1 || locks[0] != "particle" {
		t.Fatalf("model locks = %v, want [particle]", states[0]["modelLocks"])
	}
	if states[0]["active"] != true || states[1]["active"] != false {
		t.Fatalf("active flags wrong: %+v vs %+v", states[0], states[1])
	}
	if _, ok := states[1]["rateLimitedUntil"]; ok {
		t.Fatalf("healthy connection reported a cooldown: %+v", states[1])
	}
}

func TestFreePiConnectionToken(t *testing.T) {
	tests := []struct {
		name string
		data string
		want string
	}{
		{name: "api key", data: `{"apiKey":"jwt-a"}`, want: "jwt-a"},
		{name: "access token fallback", data: `{"accessToken":"jwt-b"}`, want: "jwt-b"},
		{name: "no credential", data: `{"email":"x@y"}`, want: ""},
		{name: "broken json", data: `{`, want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := freePiConnectionToken(&models.ProviderConnection{Data: tt.data})
			if got != tt.want {
				t.Fatalf("token = %q, want %q", got, tt.want)
			}
		})
	}
}
