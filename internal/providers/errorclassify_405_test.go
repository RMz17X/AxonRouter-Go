package providers

import "testing"

// A 405 carrying an HTML edge page is an account failure: fallback with
// cooldown, so the request rotates and the account rests. Measured live
// 2026-12-20: MiniMax Code answered `<!doctypehtml>…errors.aliyun.com…`
// for one account while the lane served 200s on others, and the request
// died retrying the same connection.
func TestClassify405HTMLRotatesWithCooldown(t *testing.T) {
	body := []byte("<!doctypehtml><html lang=\"zh-cn\"><head><title>405</title></head><body>errors.aliyun.com</body></html>")
	cls := ClassifyErrorWithPolicyAndBody(405, "", body, 0, "minimax-code-global", nil)
	if !cls.ShouldFallback {
		t.Fatalf("405 HTML must fall back to the next candidate: %+v", cls)
	}
	if cls.CooldownMs != 24*60*60*1000 {
		t.Fatalf("405 HTML cooldown must be exactly one day, got %dms", cls.CooldownMs)
	}
	if cls.DeactivateKey {
		t.Fatalf("405 HTML must not deactivate the account: %+v", cls)
	}
}

// A 405 carrying a JSON API error stays request-scoped, exactly as before.
func TestClassify405JSONStaysRequestScoped(t *testing.T) {
	body := []byte(`{"error":{"message":"method not allowed"}}`)
	cls := ClassifyErrorWithPolicyAndBody(405, "method not allowed", body, 0, "minimax-code-global", nil)
	if cls.ShouldFallback || cls.CooldownMs != 0 {
		t.Fatalf("405 JSON must stay request-scoped: %+v", cls)
	}
}

// Genuine client errors are untouched by the 405 rule.
func TestClassify400JSONUnchanged(t *testing.T) {
	body := []byte(`{"error":{"message":"bad request"}}`)
	cls := ClassifyErrorWithPolicyAndBody(400, "bad request", body, 0, "minimax-code-global", nil)
	if cls.ShouldFallback {
		t.Fatalf("400 JSON must stay request-scoped: %+v", cls)
	}
}

func TestIsUpstreamMethodNotAllowed(t *testing.T) {
	cases := []struct {
		status int
		body   string
		want   bool
	}{
		{405, "<!doctype html><html></html>", true},
		{405, "<!doctypehtml><html lang=\"zh-cn\">", true},
		{405, "  <HTML><BODY>nope</BODY></HTML>", true},
		{405, `{"error":"method not allowed"}`, false},
		{405, "", false},
		{405, "Method Not Allowed", false},
		{404, "<html></html>", false},
		{500, "<html></html>", false},
	}
	for _, c := range cases {
		if got := IsUpstreamMethodNotAllowed(c.status, []byte(c.body)); got != c.want {
			t.Errorf("IsUpstreamMethodNotAllowed(%d, %q) = %v, want %v", c.status, c.body, got, c.want)
		}
	}
}
