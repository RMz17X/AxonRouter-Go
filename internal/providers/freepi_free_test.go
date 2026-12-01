package providers

import "testing"

// TestFreePiFreeModels covers the badge's source of truth: the allowance seats
// and the credit-only seats are disjoint, both are routed, and the predicate used
// by the dashboard agrees with the table.
func TestFreePiFreeModels(t *testing.T) {
	inCatalog := make(map[string]bool, len(FreePiModels))
	for _, m := range FreePiModels {
		if inCatalog[m] {
			t.Fatalf("duplicate catalogue entry %q", m)
		}
		inCatalog[m] = true
	}

	if len(FreePiFreeModels)+len(FreePiPremiumModels) != len(FreePiModels) {
		t.Fatalf("free (%d) + premium (%d) != catalogue (%d)",
			len(FreePiFreeModels), len(FreePiPremiumModels), len(FreePiModels))
	}

	for _, m := range FreePiFreeModels {
		if !inCatalog[m] {
			t.Fatalf("allowance seat %q is not routed", m)
		}
		if !IsFreePiFreeModel(m) {
			t.Fatalf("IsFreePiFreeModel(%q) = false, want true", m)
		}
	}
	for _, m := range FreePiPremiumModels {
		if !inCatalog[m] {
			t.Fatalf("premium seat %q is not routed", m)
		}
		if IsFreePiFreeModel(m) {
			t.Fatalf("IsFreePiFreeModel(%q) = true, want false (credit-only seat)", m)
		}
	}

	// An unknown seat must never be advertised as allowance-covered.
	if IsFreePiFreeModel("some-future-seat") {
		t.Fatal("an unknown seat was marked free")
	}
	if IsFreePiFreeModel("") {
		t.Fatal("the empty id was marked free")
	}
	if IsFreePiFreeModel(" particle ") == false {
		t.Fatal("whitespace around a known seat should still match")
	}
}
