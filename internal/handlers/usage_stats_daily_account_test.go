package handlers

import (
	"testing"
)

// The daily byAccount map carries two key shapes, and the reader must handle
// both. A day folded by the current build keys on connection + model +
// provider (the grain the raw path uses), so one account serving two models
// keeps both buckets. A day folded by an older build keys on the connection id
// alone; those days are not re-attributed — they keep reading as they were
// written, with the model and provider taken from the entry's own fields.

// dailyAccountEntry builds one byAccount entry of a daily blob.
func dailyAccountEntry(rawModel, provider string, requests int) map[string]any {
	return map[string]any{
		"rawModel": rawModel,
		"provider": provider,
		"requests": float64(requests),
		"promptTokens": float64(10),
		"completionTokens": float64(5),
		"cachedTokens": float64(0),
		"cost": float64(0.25),
	}
}

// One account serving two models produces TWO buckets, each naming its own
// model and provider.
func TestReadDailyAccounts_KeepsOneBucketPerModel(t *testing.T) {
	ba := map[string]any{
		"conn-1|gpt-5.5|openai":          dailyAccountEntry("gpt-5.5", "openai", 3),
		"conn-1|claude-3-5-sonnet|openai": dailyAccountEntry("claude-3-5-sonnet", "openai", 2),
	}
	connMap := map[string]string{"conn-1": "Laptop Account"}

	out := readDailyAccounts(ba, connMap, nil)
	if len(out) != 2 {
		t.Fatalf("buckets = %d, want 2 (one per model): %+v", len(out), out)
	}
	want1 := "gpt-5.5 (openai - Laptop Account)"
	want2 := "claude-3-5-sonnet (openai - Laptop Account)"
	for _, want := range []string{want1, want2} {
		if _, ok := out[want]; !ok {
			t.Errorf("bucket %q missing (have %v)", want, out)
		}
	}
	if out[want1].Requests != 3 {
		t.Errorf("requests = %d, want 3", out[want1].Requests)
	}
	if out[want1].AccountName != "Laptop Account" {
		t.Errorf("accountName = %q, want Laptop Account", out[want1].AccountName)
	}
	if out[want1].ConnectionID != "conn-1" {
		t.Errorf("connectionId = %q, want conn-1", out[want1].ConnectionID)
	}
	if out[want1].Provider != "openai" {
		t.Errorf("provider = %q, want openai", out[want1].Provider)
	}
}

// A legacy day keyed on the connection id alone still reads: the model and
// provider come from the entry's own fields.
func TestReadDailyAccounts_LegacyKeyShapeStillReads(t *testing.T) {
	ba := map[string]any{
		"conn-1": dailyAccountEntry("gpt-5.5", "openai", 4),
	}
	connMap := map[string]string{"conn-1": "Laptop Account"}

	out := readDailyAccounts(ba, connMap, nil)
	want := "gpt-5.5 (openai - Laptop Account)"
	item, ok := out[want]
	if !ok {
		t.Fatalf("bucket %q missing (have %v)", want, out)
	}
	if item.Requests != 4 {
		t.Errorf("requests = %d, want 4", item.Requests)
	}
	if item.ConnectionID != "conn-1" {
		t.Errorf("connectionId = %q, want conn-1", item.ConnectionID)
	}
	if item.Provider != "openai" {
		t.Errorf("provider = %q, want openai", item.Provider)
	}
	if item.AccountName != "Laptop Account" {
		t.Errorf("accountName = %q, want Laptop Account", item.AccountName)
	}
}

// The provider's display name (a custom provider node's name) applies to an
// account row, as it does to every other row.
func TestReadDailyAccounts_ProviderDisplayName(t *testing.T) {
	ba := map[string]any{
		"conn-1|gpt-5.5|openai": dailyAccountEntry("gpt-5.5", "openai", 1),
	}
	out := readDailyAccounts(ba, map[string]string{"conn-1": "Laptop Account"}, map[string]string{"openai": "OpenAI Node"})
	for key, item := range out {
		if item.Provider != "OpenAI Node" {
			t.Errorf("bucket %q provider = %q, want OpenAI Node", key, item.Provider)
		}
	}
}
