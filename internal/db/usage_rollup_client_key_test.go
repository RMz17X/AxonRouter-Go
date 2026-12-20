package db

import (
	"testing"

	"axonrouter/proxy/internal/handlerutil"
)

// The retention rollup folds the ledger into the daily aggregate, and the
// per-key bucket it writes is what the dashboard's "usage by API key" reads.
// The bucket must key on the CALLER's key (usageHistory.clientKey), never on
// the upstream provider credential: an upstream credential is the provider
// account's business and must never appear in the gateway's key breakdown.

// rollupByApiKeyBuckets returns the byApiKey bucket keys of a rolled-up day.
func rollupByApiKeyBuckets(t *testing.T, data map[string]any) []string {
	t.Helper()
	buckets, ok := data["byApiKey"].(map[string]any)
	if !ok {
		t.Fatalf("byApiKey missing or wrong type: %#v", data["byApiKey"])
	}
	out := make([]string, 0, len(buckets))
	for k := range buckets {
		out = append(out, k)
	}
	return out
}

// hasPrefix reports whether s starts with prefix, without the slice panic a
// short s would cause.
func hasPrefix(s, prefix string) bool {
	return len(s) >= len(prefix) && s[:len(prefix)] == prefix
}

// The rollup attributes a row to the caller's key, so two rows with the same
// client key and different upstream credentials are one bucket.
func TestMergeDailyUsageItem_ByApiKeyUsesClientKey(t *testing.T) {
	const clientKey = "sk-8b71f86e0a1f2fb5-nhz496-cfa1c800"
	const upstreamA = "sk-upstream-aaaaaaaaaaaa-bbbb"
	const upstreamB = "sk-upstream-bbbbbbbbbbbb-cccc"

	data := map[string]any{}
	mergeDailyUsageItem(data, "openai", "gpt-5.5", "/v1/chat/completions", "conn-1", upstreamA, clientKey, 10, 5, 0, 0.1, "success")
	mergeDailyUsageItem(data, "openai", "gpt-5.5", "/v1/chat/completions", "conn-2", upstreamB, clientKey, 20, 6, 0, 0.2, "success")

	buckets := rollupByApiKeyBuckets(t, data)
	if len(buckets) != 1 {
		t.Fatalf("byApiKey buckets = %v, want 1: one client key is one bucket", buckets)
	}
	if !hasPrefix(buckets[0], handlerutil.MaskAPIKey(clientKey)+"|") {
		t.Errorf("byApiKey bucket %q does not start with the masked client key", buckets[0])
	}
	entry := data["byApiKey"].(map[string]any)[buckets[0]].(map[string]any)
	if got := getMapIntVal(entry, "requests"); got != 2 {
		t.Errorf("requests = %d, want 2", got)
	}
	if got := getMapIntVal(entry, "promptTokens"); got != 30 {
		t.Errorf("promptTokens = %d, want 30", got)
	}
}

// Two different client keys on one upstream account are two buckets.
func TestMergeDailyUsageItem_TwoClientKeysAreTwoBuckets(t *testing.T) {
	const keyA = "sk-8b71f86e0a1f2fb5-nhz496-cfa1c800"
	const keyB = "sk-8b71f86e0a1f2fb5-s59ir7-9362e34f"
	const upstream = "sk-upstream-aaaaaaaaaaaa-bbbb"

	data := map[string]any{}
	mergeDailyUsageItem(data, "openai", "gpt-5.5", "/v1/chat/completions", "conn-1", upstream, keyA, 10, 5, 0, 0.1, "success")
	mergeDailyUsageItem(data, "openai", "gpt-5.5", "/v1/chat/completions", "conn-1", upstream, keyB, 20, 6, 0, 0.2, "success")

	if buckets := rollupByApiKeyBuckets(t, data); len(buckets) != 2 {
		t.Fatalf("byApiKey buckets = %v, want 2 (one per client key)", buckets)
	}
	for _, b := range rollupByApiKeyBuckets(t, data) {
		if hasPrefix(b, upstream+"|") {
			t.Errorf("byApiKey bucket %q carries the UPSTREAM credential", b)
		}
	}
}

// A row with no caller attribution (written before #365, or a keyless call)
// lands in the keyless bucket.
func TestMergeDailyUsageItem_KeylessRowIsLocalNoKey(t *testing.T) {
	data := map[string]any{}
	mergeDailyUsageItem(data, "openai", "gpt-5.5", "/v1/chat/completions", "conn-1", "sk-upstream-aaaaaaaaaaaa-bbbb", "", 10, 5, 0, 0.1, "success")

	buckets := rollupByApiKeyBuckets(t, data)
	if len(buckets) != 1 {
		t.Fatalf("byApiKey buckets = %v, want 1", buckets)
	}
	want := "local-no-key|gpt-5.5|openai"
	if buckets[0] != want {
		t.Errorf("byApiKey bucket = %q, want %q", buckets[0], want)
	}
}

// The rollup's account grain is connection + model + provider, the same as the
// raw path: one account serving two models keeps BOTH buckets.
func TestMergeDailyUsageItem_ByAccountKeepsOneBucketPerModel(t *testing.T) {
	const clientKey = "sk-8b71f86e0a1f2fb5-nhz496-cfa1c800"

	data := map[string]any{}
	mergeDailyUsageItem(data, "openai", "gpt-5.5", "/v1/chat/completions", "conn-1", "sk-upstream-aaaaaaaaaaaa-bbbb", clientKey, 10, 5, 0, 0.1, "success")
	mergeDailyUsageItem(data, "openai", "claude-3-5-sonnet", "/v1/chat/completions", "conn-1", "sk-upstream-aaaaaaaaaaaa-bbbb", clientKey, 20, 6, 0, 0.2, "success")

	buckets, ok := data["byAccount"].(map[string]any)
	if !ok {
		t.Fatalf("byAccount missing or wrong type: %#v", data["byAccount"])
	}
	if len(buckets) != 2 {
		t.Fatalf("byAccount buckets = %v, want 2 (one per model)", buckets)
	}
	want1 := DailyAccountKey("conn-1", "gpt-5.5", "openai")
	want2 := DailyAccountKey("conn-1", "claude-3-5-sonnet", "openai")
	for _, want := range []string{want1, want2} {
		if _, ok := buckets[want]; !ok {
			t.Errorf("byAccount bucket %q missing (have %v)", want, buckets)
		}
	}
}
