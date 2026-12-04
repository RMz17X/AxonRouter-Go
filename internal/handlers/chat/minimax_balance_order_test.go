package chat

import (
	"testing"

	"axonrouter/proxy/internal/db"
	"axonrouter/proxy/internal/models"
)

func connWithID(id string) *models.ProviderConnection {
	return &models.ProviderConnection{ID: id}
}

func TestOrderMiniMaxCandidatesByBalance(t *testing.T) {
	conns := []*models.ProviderConnection{
		connWithID("empty-known"),
		connWithID("unknown-a"),
		connWithID("rich-7000"),
		connWithID("unknown-b"),
		connWithID("mid-500"),
	}
	snaps := []db.MiniMaxBalanceState{
		{ConnectionID: "empty-known", Balance: 0},
		{ConnectionID: "rich-7000", Balance: 7000},
		{ConnectionID: "mid-500", Balance: 500},
		{ConnectionID: "stale-ignored", Balance: 999999},
	}

	got := orderMiniMaxCandidatesByBalance(conns, snaps)
	want := []string{"rich-7000", "mid-500", "empty-known", "unknown-a", "unknown-b"}
	if len(got) != len(want) {
		t.Fatalf("got %d rows, want %d", len(got), len(want))
	}
	for i, id := range want {
		if got[i].ID != id {
			t.Fatalf("position %d = %s, want %s (full: %v)", i, got[i].ID, id, connIDs(got))
		}
	}
}

func TestOrderMiniMaxCandidatesByBalanceKeepsOrderWithoutSolventSnapshots(t *testing.T) {
	conns := []*models.ProviderConnection{connWithID("a"), connWithID("b")}
	snaps := []db.MiniMaxBalanceState{
		{ConnectionID: "a", Balance: 0},
		{ConnectionID: "c", Balance: 5000},
	}
	got := orderMiniMaxCandidatesByBalance(conns, snaps)
	if got[0].ID != "a" || got[1].ID != "b" {
		t.Fatalf("no solvent known account: order changed to %v", connIDs(got))
	}
}

func TestOrderMiniMaxCandidatesByBalanceEmptySnapshots(t *testing.T) {
	conns := []*models.ProviderConnection{connWithID("a"), connWithID("b")}
	if got := orderMiniMaxCandidatesByBalance(conns, nil); got[0].ID != "a" || got[1].ID != "b" {
		t.Fatalf("empty snapshots changed the order: %v", connIDs(got))
	}
}

func TestMinimaxBalanceOrderedProvidersScope(t *testing.T) {
	if !minimaxBalanceOrderedProviders()["minimax-code-global"] {
		t.Fatal("minimax-code-global must be balance-ordered")
	}
	if minimaxBalanceOrderedProviders()["free-pi"] {
		t.Fatal("other providers must not be balance-ordered (provider isolation)")
	}
}

func connIDs(conns []*models.ProviderConnection) []string {
	out := make([]string, 0, len(conns))
	for _, c := range conns {
		out = append(out, c.ID)
	}
	return out
}
