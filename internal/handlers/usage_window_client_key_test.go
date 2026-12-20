package handlers

import (
	"testing"

	"axonrouter/proxy/internal/db"
	"axonrouter/proxy/internal/handlerutil"
)

// The raw window fold buckets byApiKey on the CALLER's key
// (usageHistory.clientKey), never on the upstream provider credential. The
// upstream credential belongs to the provider account and must never surface
// in the gateway's key breakdown.

// apiKeyBucketKeys returns the byAPIKey bucket keys of a folded window.
func apiKeyBucketKeys(t *testing.T, agg *rawAggregate) []string {
	t.Helper()
	out := make([]string, 0, len(agg.byAPIKey))
	for k := range agg.byAPIKey {
		out = append(out, k)
	}
	return out
}

// hasPrefix reports whether s starts with prefix, without the slice panic a
// short s would cause.
func hasPrefix(s, prefix string) bool {
	return len(s) >= len(prefix) && s[:len(prefix)] == prefix
}

// Two rows with the same client key and different upstream credentials are
// ONE bucket: the caller key is what the breakdown groups on.
func TestRawAggregate_ByAPIKeyGroupsOnClientKey(t *testing.T) {
	const clientKey = "sk-8b71f86e0a1f2fb5-nhz496-cfa1c800"
	const upstreamA = "sk-upstream-aaaaaaaaaaaa-bbbb"
	const upstreamB = "sk-upstream-bbbbbbbbbbbb-cccc"

	agg := newRawAggregate()
	agg.foldRow(db.UsageHistoryRow{
		Timestamp: "2026-03-01T10:00:00Z", Provider: "openai", Model: "gpt-5.5",
		ConnectionID: "conn-1", APIKey: upstreamA, ClientKey: clientKey,
		PromptTokens: 10, CompletionTokens: 5, Cost: 0.1, Status: "success",
	})
	agg.foldRow(db.UsageHistoryRow{
		Timestamp: "2026-03-01T10:01:00Z", Provider: "openai", Model: "gpt-5.5",
		ConnectionID: "conn-2", APIKey: upstreamB, ClientKey: clientKey,
		PromptTokens: 20, CompletionTokens: 6, Cost: 0.2, Status: "success",
	})

	keys := apiKeyBucketKeys(t, agg)
	if len(keys) != 1 {
		t.Fatalf("byAPIKey buckets = %v, want 1: one client key is one bucket", keys)
	}
	if !hasPrefix(keys[0], clientKey+"|") {
		t.Errorf("byAPIKey bucket %q does not start with the client key %q", keys[0], clientKey)
	}
	totals := agg.byAPIKey[keys[0]]
	if totals.requests != 2 {
		t.Errorf("requests = %d, want 2", totals.requests)
	}
	if totals.promptTokens != 30 {
		t.Errorf("promptTokens = %d, want 30", totals.promptTokens)
	}
}

// Two different client keys on ONE upstream account are two buckets.
func TestRawAggregate_TwoClientKeysOnOneAccountAreTwoBuckets(t *testing.T) {
	const keyA = "sk-8b71f86e0a1f2fb5-nhz496-cfa1c800"
	const keyB = "sk-8b71f86e0a1f2fb5-s59ir7-9362e34f"
	const upstream = "sk-upstream-aaaaaaaaaaaa-bbbb"

	agg := newRawAggregate()
	agg.foldRow(db.UsageHistoryRow{
		Timestamp: "2026-03-01T10:00:00Z", Provider: "openai", Model: "gpt-5.5",
		ConnectionID: "conn-1", APIKey: upstream, ClientKey: keyA,
		PromptTokens: 10, CompletionTokens: 5, Cost: 0.1, Status: "success",
	})
	agg.foldRow(db.UsageHistoryRow{
		Timestamp: "2026-03-01T10:01:00Z", Provider: "openai", Model: "gpt-5.5",
		ConnectionID: "conn-1", APIKey: upstream, ClientKey: keyB,
		PromptTokens: 20, CompletionTokens: 6, Cost: 0.2, Status: "success",
	})

	if keys := apiKeyBucketKeys(t, agg); len(keys) != 2 {
		t.Fatalf("byAPIKey buckets = %v, want 2 (one per client key)", keys)
	}
}

// A row with no caller attribution lands in the keyless bucket.
func TestRawAggregate_KeylessRowIsLocalNoKey(t *testing.T) {
	agg := newRawAggregate()
	agg.foldRow(db.UsageHistoryRow{
		Timestamp: "2026-03-01T10:00:00Z", Provider: "openai", Model: "gpt-5.5",
		ConnectionID: "conn-1", APIKey: "sk-upstream-aaaaaaaaaaaa-bbbb", ClientKey: "",
		PromptTokens: 10, CompletionTokens: 5, Cost: 0.1, Status: "success",
	})

	keys := apiKeyBucketKeys(t, agg)
	if len(keys) != 1 {
		t.Fatalf("byAPIKey buckets = %v, want 1", keys)
	}
	want := "local-no-key|gpt-5.5|openai"
	if keys[0] != want {
		t.Errorf("byAPIKey bucket = %q, want %q", keys[0], want)
	}
}

// The unfold (a row aging out of a sliding window) must remove the row from
// the SAME bucket the fold put it in, or the window drifts.
func TestRawAggregate_UnfoldRemovesTheClientKeyBucket(t *testing.T) {
	const clientKey = "sk-8b71f86e0a1f2fb5-nhz496-cfa1c800"

	agg := newRawAggregate()
	row := db.UsageHistoryRow{
		Timestamp: "2026-03-01T10:00:00Z", Provider: "openai", Model: "gpt-5.5",
		ConnectionID: "conn-1", APIKey: "sk-upstream-aaaaaaaaaaaa-bbbb", ClientKey: clientKey,
		PromptTokens: 10, CompletionTokens: 5, Cost: 0.1, Status: "success",
	}
	agg.foldRow(row)
	agg.unfoldRow(row)

	if keys := apiKeyBucketKeys(t, agg); len(keys) != 0 {
		t.Fatalf("byAPIKey buckets = %v, want 0 after the unfold", keys)
	}
}

// The key name is the CALLER's key's name, and a keyless request reads as
// "Local (No Key)".
func TestAPIKeyDisplayName(t *testing.T) {
	const clientKey = "sk-8b71f86e0a1f2fb5-nhz496-cfa1c800"
	masked := handlerutil.MaskAPIKey(clientKey)
	keyNames := map[string]string{
		clientKey: "Laptop",
		masked:    "Laptop",
	}

	if got := apiKeyDisplayName(masked, keyNames); got != "Laptop" {
		t.Errorf("apiKeyDisplayName(%q) = %q, want Laptop", masked, got)
	}
	if got := apiKeyDisplayName(clientKey, keyNames); got != "Laptop" {
		t.Errorf("apiKeyDisplayName(%q) = %q, want Laptop", clientKey, got)
	}
	if got := apiKeyDisplayName("local-no-key", keyNames); got != "Local (No Key)" {
		t.Errorf("apiKeyDisplayName(local-no-key) = %q, want Local (No Key)", got)
	}
	if got := apiKeyDisplayName("", keyNames); got != "Local (No Key)" {
		t.Errorf("apiKeyDisplayName(empty) = %q, want Local (No Key)", got)
	}
	// An unknown key falls back to its mask, never to a raw key.
	unknown := "sk-unknown-key-99999999-zzzz"
	if got := apiKeyDisplayName(unknown, keyNames); got == unknown {
		t.Errorf("apiKeyDisplayName(%q) = %q, want the masked form", unknown, got)
	}
}
