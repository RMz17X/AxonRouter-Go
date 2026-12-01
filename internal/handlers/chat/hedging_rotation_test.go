package chat

import (
	"fmt"
	"testing"
	"time"

	"axonrouter/proxy/internal/models"
	"axonrouter/proxy/internal/proxy"
)

func TestRecordHedgeCandidateFailureTokenHarbor429NoRepo(t *testing.T) {
	h := &ChatHandler{}
	err := &proxy.UpstreamError{
		StatusCode: 429,
		Body:       []byte(`{"error":{"message":"Rate limit reached. You can send your next request in 59 min 1 s.","type":"rate_limit_exceeded"}}`),
	}
	h.recordHedgeCandidateFailure(nil, "tokenharbor", "qwen3.8-flash:free", "conn-1", err)
}

func TestRecordHedgeCandidateFailureGonkaConcurrency(t *testing.T) {
	tests := []struct {
		name        string
		provider    string
		body        string
		wantBlocked bool
	}{
		{
			name:        "model concurrency blocks the canonical model on dahl",
			provider:    "dahl",
			body:        `{"error":{"code":"model_concurrency","message":"model concurrency limit reached"}}`,
			wantBlocked: true,
		},
		{
			name:        "model concurrency blocks the canonical model on gonka24",
			provider:    "gonka24",
			body:        `{"error":{"code":"model_concurrency","message":"model concurrency limit reached"}}`,
			wantBlocked: true,
		},
		{
			name:     "ordinary rate limit does not block the model",
			provider: "dahl",
			body:     `{"error":{"message":"ordinary rate limit"}}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ResetGonkaModelConcurrency()
			defer ResetGonkaModelConcurrency()

			const model = "zai-org/GLM-5.3-Flash"
			err := &proxy.UpstreamError{StatusCode: 429, Body: []byte(tt.body)}
			(&ChatHandler{}).recordHedgeCandidateFailure(nil, tt.provider, model, "conn-1", err)
			if got := IsGonkaModelConcurrencyBlocked(tt.provider, model); got != tt.wantBlocked {
				t.Fatalf("model blocked = %v, want %v", got, tt.wantBlocked)
			}
		})
	}
}

func TestTokenHarborHedgePolicy(t *testing.T) {
	h := &ChatHandler{}
	enabled, delay, maxAttempts := h.shouldHedgeProvider("tokenharbor")
	if !enabled || delay != 75*time.Millisecond || maxAttempts != 32 {
		t.Fatalf("hedge policy = (%v, %v, %d), want (true, 75ms, 32)", enabled, delay, maxAttempts)
	}
	if budget := h.hedgeAdmissionTimeout("tokenharbor"); budget != 90*time.Second {
		t.Fatalf("admission budget = %v, want 90s", budget)
	}
	if wt := tokenharborWaveTimeout("tokenharbor"); wt != 6*time.Second {
		t.Fatalf("wave budget = %v, want 6s", wt)
	}
	if wt := tokenharborWaveTimeout("mmg"); wt != 0 {
		t.Fatalf("non-tokenharbor wave budget = %v, want 0", wt)
	}
	enabled, _, maxAttempts = h.shouldHedgeProvider("mmg")
	if enabled || maxAttempts != 2 {
		t.Fatalf("non-tokenharbor hedge policy = (%v, %d), want (false, 2)", enabled, maxAttempts)
	}
}

func TestPickHedgeCandidatesTokenHarborRotates(t *testing.T) {
	conns := make([]*models.ProviderConnection, 20)
	for i := range conns {
		conns[i] = &models.ProviderConnection{ID: fmt.Sprintf("conn-%02d", i), IsActive: 1}
	}
	tokenharborHedgeCursor.Store(0)

	h := &ChatHandler{}
	first := h.pickHedgeCandidates(conns, "tokenharbor", "mimo-v2.6-flash:free", 4)
	second := h.pickHedgeCandidates(conns, "tokenharbor", "mimo-v2.6-flash:free", 4)

	if len(first) != 4 || len(second) != 4 {
		t.Fatalf("candidate counts = %d/%d, want 4/4", len(first), len(second))
	}
	if first[0].ID == second[0].ID {
		t.Fatalf("tokenharbor hedge reused the same first account %q", first[0].ID)
	}

	// Non-tokenharbor providers keep the original stable order.
	stableA := h.pickHedgeCandidates(conns, "deepseek", "deepseek-chat", 4)
	stableB := h.pickHedgeCandidates(conns, "deepseek", "deepseek-chat", 4)
	for i := range stableA {
		if stableA[i].ID != stableB[i].ID {
			t.Fatalf("non-tokenharbor rotation changed candidate %d: %q vs %q", i, stableA[i].ID, stableB[i].ID)
		}
	}
}

func TestPickHedgeCandidatesDahlRotates(t *testing.T) {
	conns := make([]*models.ProviderConnection, 20)
	for i := range conns {
		conns[i] = &models.ProviderConnection{ID: fmt.Sprintf("conn-%02d", i), IsActive: 1}
	}
	dahlHedgeCursor.Store(0)
	gonka24HedgeCursor.Store(0)

	h := &ChatHandler{}
	first := h.pickHedgeCandidates(conns, "dahl", "zai-org/GLM-5.3-Flash", 4)
	second := h.pickHedgeCandidates(conns, "dahl-inference", "zai-org/GLM-5.3-Flash", 4)

	if len(first) != 4 || len(second) != 4 {
		t.Fatalf("candidate counts = %d/%d, want 4/4", len(first), len(second))
	}
	if first[0].ID == second[0].ID {
		t.Fatalf("Dahl hedge reused the same first account %q", first[0].ID)
	}
}

func TestPickHedgeCandidatesGonka24Rotates(t *testing.T) {
	conns := make([]*models.ProviderConnection, 20)
	for i := range conns {
		conns[i] = &models.ProviderConnection{ID: fmt.Sprintf("conn-%02d", i), IsActive: 1}
	}
	gonka24HedgeCursor.Store(0)

	h := &ChatHandler{}
	first := h.pickHedgeCandidates(conns, "gonka24", "zai-org/GLM-5.3-Flash", 4)
	second := h.pickHedgeCandidates(conns, "gonka24", "zai-org/GLM-5.3-Flash", 4)

	if len(first) != 4 || len(second) != 4 {
		t.Fatalf("candidate counts = %d/%d, want 4/4", len(first), len(second))
	}
	if first[0].ID == second[0].ID {
		t.Fatalf("gonka24 hedge reused the same first account %q", first[0].ID)
	}
}

func TestPickHedgeCandidatesFreePIRotates(t *testing.T) {
	conns := make([]*models.ProviderConnection, 20)
	for i := range conns {
		conns[i] = &models.ProviderConnection{ID: fmt.Sprintf("conn-%02d", i), IsActive: 1}
	}
	freepiHedgeCursor.Store(0)

	h := &ChatHandler{}
	first := h.pickHedgeCandidates(conns, "free-pi", "deepseek-v4.1-flash", 4)
	second := h.pickHedgeCandidates(conns, "fp", "deepseek-v4.1-flash", 4)

	if len(first) != 4 || len(second) != 4 {
		t.Fatalf("candidate counts = %d/%d, want 4/4", len(first), len(second))
	}
	if first[0].ID == second[0].ID {
		t.Fatalf("free-pi hedge reused the same first account %q", first[0].ID)
	}
}
