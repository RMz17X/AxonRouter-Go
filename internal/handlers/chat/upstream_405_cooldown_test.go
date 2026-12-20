package chat

import (
	"testing"

	"axonrouter/proxy/internal/providers"
)

// Both failover paths (plain fallback and combo) turn a classification
// into parked seconds through cooldownSecForClassification. For the
// 405-HTML class that must be exactly one day (owner rule, 2026-12-20),
// unclamped by any reset reading scraped from the HTML page, and the
// classification must never deactivate the account: only 401 /
// invalid_grant may disable.
func TestUpstream405HTMLCooldownExactlyOneDay(t *testing.T) {
	body := []byte("<!doctypehtml><html lang=\"zh-cn\"><head><title>405</title></head><body>errors.aliyun.com retry in 30 seconds</body></html>")
	cls := providers.ClassifyErrorWithPolicyAndBody(405, "", body, 0, "minimax-code-global", nil)
	if !cls.ShouldFallback {
		t.Fatalf("405 HTML must rotate: %+v", cls)
	}
	if cls.DeactivateKey {
		t.Fatalf("405 HTML must never disable the account: %+v", cls)
	}
	ue := &upstreamError{StatusCode: 405, Body: body}
	if got := cooldownSecForClassification(405, cls, ue, "minimax-code-global"); got != 24*60*60 {
		t.Fatalf("405 HTML cooldown = %ds, want exactly %ds", got, 24*60*60)
	}
}
