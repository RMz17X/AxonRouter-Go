package chat

import (
	"testing"

	"axonrouter/proxy/internal/db"
	"axonrouter/proxy/internal/models"
)

func TestNormalizeConnRotationStrategy(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{input: "sticky-round-robin", want: "sticky"},
		{input: "Sticky-Round-Robin", want: "sticky"},
		{input: " sticky_round_robin ", want: "sticky"},
		{input: "sticky", want: "sticky"},
		{input: "roundrobin", want: "round-robin"},
		{input: " ROUND-ROBIN ", want: "round-robin"},
		{input: "random", want: "random"},
		{input: "failover", want: "failover"},
		{input: "", want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			if got := normalizeConnRotationStrategy(tt.input); got != tt.want {
				t.Fatalf("normalizeConnRotationStrategy(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestApplyConnectionStrategy_StickyRoundRobinAlias(t *testing.T) {
	h := NewChatHandler(nil)

	conns := []*models.ProviderConnection{
		{ID: "conn-1"},
		{ID: "conn-2"},
	}
	strat := db.ProviderStrategy{RotateStrategy: "sticky-round-robin", StickyLimit: 2}

	for i := range 2 {
		rotated := h.ApplyConnectionStrategy(conns, strat)
		if rotated[0].ID != "conn-1" {
			t.Fatalf("call %d: expected conn-1 (sticky), got %s", i+1, rotated[0].ID)
		}
	}

	rotated := h.ApplyConnectionStrategy(conns, strat)
	if rotated[0].ID != "conn-2" {
		t.Fatalf("call 3: expected conn-2 after sticky limit, got %s", rotated[0].ID)
	}
}

func TestIsAffinityEligibleStrategy_StickyRoundRobinAlias(t *testing.T) {
	if !isAffinityEligibleStrategy("sticky-round-robin") {
		t.Fatal("sticky-round-robin must be affinity-eligible: it is a load-balancing strategy")
	}
	if !isAffinityEligibleStrategy("STICKY-ROUND-ROBIN") {
		t.Fatal("strategy matching must be case-insensitive")
	}
	if isAffinityEligibleStrategy("failover") {
		t.Fatal("failover must not be affinity-eligible")
	}
}
