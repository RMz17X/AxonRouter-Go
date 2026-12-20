package chat

import (
	"testing"

	"axonrouter/proxy/internal/db"
)

// The per-key usage breakdown groups on the CALLER's key (the AxonRouter key
// the client presented), never on the upstream provider credential. Before the
// correction the daily fold keyed byApiKey on the upstream credential, so the
// dashboard's "usage by API key" showed backend accounts and never the
// gateway's own keys.
//
// The account breakdown has the mirror defect on the daily path: it keyed on
// the connection id alone, so an account that served two models collapsed into
// one bucket and the first model/provider won for the whole day. The raw path
// already used connection + model + provider, and the daily path now matches.

// dailyByApiKeyBuckets returns the byApiKey bucket keys of a folded day.
func dailyByApiKeyBuckets(t *testing.T, data map[string]any) []string {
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

// dailyByAccountBuckets returns the byAccount bucket keys of a folded day.
func dailyByAccountBuckets(t *testing.T, data map[string]any) []string {
	t.Helper()
	buckets, ok := data["byAccount"].(map[string]any)
	if !ok {
		t.Fatalf("byAccount missing or wrong type: %#v", data["byAccount"])
	}
	out := make([]string, 0, len(buckets))
	for k := range buckets {
		out = append(out, k)
	}
	return out
}

func hasBucket(buckets []string, want string) bool {
	for _, b := range buckets {
		if b == want {
			return true
		}
	}
	return false
}

// hasPrefix reports whether s starts with prefix, without the slice panic a
// short s would cause.
func hasPrefix(s, prefix string) bool {
	return len(s) >= len(prefix) && s[:len(prefix)] == prefix
}

// The daily fold attributes a request to the CALLER's key. Two requests with
// the same client key and DIFFERENT upstream credentials are one bucket; the
// upstream credential must not appear in the bucket key at all.
func TestMergeDailyUsage_ByApiKeyGroupsOnClientKey(t *testing.T) {
	const clientKey = "sk-8b71f86e0a1f2fb5-nhz496-cfa1c800"
	const upstreamA = "sk-upstream-aaaaaaaaaaaa-bbbb"
	const upstreamB = "sk-upstream-bbbbbbbbbbbb-cccc"
	// The fold stores the masked form of the caller's key.
	masked := maskAPIKey(clientKey)

	data := map[string]any{}
	mergeDailyUsage(data, "openai", "gpt-5.5", "/v1/chat/completions", "conn-1", clientKey, 10, 5, 0, 0.1)
	mergeDailyUsage(data, "anthropic", "claude-3-5-sonnet", "/v1/chat/completions", "conn-2", clientKey, 20, 6, 0, 0.2)

	// Two different upstream credentials, one client key: the upstream key
	// never enters the fold, so the two rows differ only by model/provider.
	buckets := dailyByApiKeyBuckets(t, data)
	if len(buckets) != 2 {
		t.Fatalf("byApiKey buckets = %v, want 2 (one per model/provider)", buckets)
	}
	for _, b := range buckets {
		if b == upstreamA || b == upstreamB {
			t.Errorf("byApiKey bucket %q carries the UPSTREAM credential", b)
		}
		if !hasPrefix(b, masked+"|") {
			t.Errorf("byApiKey bucket %q does not start with the masked client key %q", b, masked)
		}
	}

	// The same client key on the same model/provider is ONE bucket, even
	// though the upstream credentials differ.
	same := map[string]any{}
	mergeDailyUsage(same, "openai", "gpt-5.5", "/v1/chat/completions", "conn-1", clientKey, 10, 5, 0, 0.1)
	mergeDailyUsage(same, "openai", "gpt-5.5", "/v1/chat/completions", "conn-2", clientKey, 20, 6, 0, 0.2)
	buckets = dailyByApiKeyBuckets(t, same)
	if len(buckets) != 1 {
		t.Fatalf("byApiKey buckets = %v, want 1: two client keys on different accounts are still one key", buckets)
	}
	entry := same["byApiKey"].(map[string]any)[buckets[0]].(map[string]any)
	if got := getJSONInt(entry, "requests"); got != 2 {
		t.Errorf("requests = %d, want 2", got)
	}
	if got := getJSONInt(entry, "promptTokens"); got != 30 {
		t.Errorf("promptTokens = %d, want 30", got)
	}
}

// Two DIFFERENT client keys on ONE upstream account are two buckets: the key
// is what the breakdown groups on, so the account's traffic splits by key.
func TestMergeDailyUsage_TwoClientKeysOnOneAccountAreTwoBuckets(t *testing.T) {
	const keyA = "sk-8b71f86e0a1f2fb5-nhz496-cfa1c800"
	const keyB = "sk-8b71f86e0a1f2fb5-s59ir7-9362e34f"
	const upstream = "sk-upstream-aaaaaaaaaaaa-bbbb"

	data := map[string]any{}
	mergeDailyUsage(data, "openai", "gpt-5.5", "/v1/chat/completions", "conn-1", keyA, 10, 5, 0, 0.1)
	mergeDailyUsage(data, "openai", "gpt-5.5", "/v1/chat/completions", "conn-1", keyB, 20, 6, 0, 0.2)

	buckets := dailyByApiKeyBuckets(t, data)
	if len(buckets) != 2 {
		t.Fatalf("byApiKey buckets = %v, want 2 (one per client key)", buckets)
	}
	for _, b := range buckets {
		if hasPrefix(b, upstream+"|") {
			t.Errorf("byApiKey bucket %q carries the UPSTREAM credential", b)
		}
	}
}

// A keyless request lands in the keyless bucket, named "local-no-key".
func TestMergeDailyUsage_KeylessRequestIsLocalNoKey(t *testing.T) {
	data := map[string]any{}
	mergeDailyUsage(data, "openai", "gpt-5.5", "/v1/chat/completions", "conn-1", "", 10, 5, 0, 0.1)

	buckets := dailyByApiKeyBuckets(t, data)
	if len(buckets) != 1 {
		t.Fatalf("byApiKey buckets = %v, want 1", buckets)
	}
	want := "local-no-key|gpt-5.5|openai"
	if buckets[0] != want {
		t.Errorf("byApiKey bucket = %q, want %q", buckets[0], want)
	}
	entry := data["byApiKey"].(map[string]any)[buckets[0]].(map[string]any)
	if got, _ := entry["apiKey"].(string); got != "local-no-key" {
		t.Errorf("apiKey = %q, want local-no-key", got)
	}
}

// The daily byAccount grain is connection + model + provider, the same as the
// raw path: one account serving two models keeps BOTH buckets.
func TestMergeDailyUsage_ByAccountKeepsOneBucketPerModel(t *testing.T) {
	const clientKey = "sk-8b71f86e0a1f2fb5-nhz496-cfa1c800"

	data := map[string]any{}
	mergeDailyUsage(data, "openai", "gpt-5.5", "/v1/chat/completions", "conn-1", clientKey, 10, 5, 0, 0.1)
	mergeDailyUsage(data, "openai", "claude-3-5-sonnet", "/v1/chat/completions", "conn-1", clientKey, 20, 6, 0, 0.2)

	buckets := dailyByAccountBuckets(t, data)
	if len(buckets) != 2 {
		t.Fatalf("byAccount buckets = %v, want 2 (one per model)", buckets)
	}
	want1 := db.DailyAccountKey("conn-1", "gpt-5.5", "openai")
	want2 := db.DailyAccountKey("conn-1", "claude-3-5-sonnet", "openai")
	if !hasBucket(buckets, want1) || !hasBucket(buckets, want2) {
		t.Errorf("byAccount buckets = %v, want %q and %q", buckets, want1, want2)
	}
}

// The account bucket key round-trips: a reader recovers the connection id,
// the model and the provider from it.
func TestDailyAccountKeyRoundTrip(t *testing.T) {
	key := db.DailyAccountKey("conn-1", "gpt-5.5", "openai")
	connID, model, provider := db.SplitDailyAccountKey(key)
	if connID != "conn-1" || model != "gpt-5.5" || provider != "openai" {
		t.Errorf("SplitDailyAccountKey(%q) = %q/%q/%q, want conn-1/gpt-5.5/openai", key, connID, model, provider)
	}
}

// A legacy day keyed on the connection id alone still reads: the split
// yields the connection id and an empty model/provider, and the reader then
// takes model and provider from the entry's own fields.
func TestSplitDailyAccountKey_LegacyShape(t *testing.T) {
	connID, model, provider := db.SplitDailyAccountKey("conn-1")
	if connID != "conn-1" {
		t.Errorf("connectionID = %q, want conn-1", connID)
	}
	if model != "" || provider != "" {
		t.Errorf("model/provider = %q/%q, want empty for a legacy key", model, provider)
	}
}
