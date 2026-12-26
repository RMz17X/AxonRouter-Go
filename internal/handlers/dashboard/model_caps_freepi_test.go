package dashboard

import "testing"

// TestIsModelFreeFreePi pins the dashboard side: the FREE badge comes from the
// catalogue's access tier, because free-pi ids carry no `:free` suffix and the
// credit-only seats are the ones that answer model_requires_credits.
func TestIsModelFreeFreePi(t *testing.T) {
	free := []string{"particle", "deepseek-v4.1-flash", "glm-5.3-flash", "solar-mini-4"}
	premium := []string{"deepseek-v4-pro", "gpt-6.2-astra", "claude-opus-5.6", "ling-3.0-flash", "ultra-ultra-fast-credits"}

	for _, m := range free {
		if !isModelFree("free-pi", m) {
			t.Fatalf("isModelFree(free-pi, %q) = false, want true", m)
		}
		// The alias must resolve to the same table.
		if !isModelFree("fp", m) {
			t.Fatalf("isModelFree(fp, %q) = false, want true (alias)", m)
		}
	}
	for _, m := range premium {
		if isModelFree("free-pi", m) {
			t.Fatalf("isModelFree(free-pi, %q) = true, want false (credit-only)", m)
		}
	}
	// Another provider's free tier is unaffected by this table.
	if !isModelFree("opencode", "glm-5.3-flash-free") {
		t.Fatal("opencode's :free suffix stopped being honoured")
	}
}
