package handlers

import (
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

// TestSuggestedModelsFreePiFree covers free-pi's allowance filter against the
// real GET /client-version shape: an envelope carrying `models[]`, where each row
// declares its access tier (`free`, `access: "free_unlimited"`,
// `access: "premium_only"`) instead of a pricing block.
//
// Three properties matter and each is pinned below: an allowance-covered row
// survives whether it is flagged by `free` or by `access`; a premium_only row is
// dropped; and a `section: "defense"` row is dropped even when it is free,
// because the CLI serves that section as a separate provider this gateway does
// not register. `display_name` wins over `name`, which carries a marketing
// suffix the dashboard row should not repeat.
func TestSuggestedModelsFreePiFree(t *testing.T) {
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{
			"min":"0.6.28","latest":"0.6.28","default_model":"particle",
			"models":[
				{"id":"particle","name":"Particle-1 · 🔥 Free Unlimited: limited time","display_name":"Particle-1","free":true,"access":"free_unlimited"},
				{"id":"deepseek-v4.1-flash","name":"DeepSeek V4.1 Flash · 🔥 Free Unlimited","display_name":"DeepSeek V4.1 Flash","free":true,"access":"free_unlimited"},
				{"id":"solar-mini-4","name":"Solar Mini 4","display_name":"Solar Mini 4","free":false,"access":"free"},
				{"id":"deepseek-v4-pro","name":"DeepSeek V4 Pro","display_name":"DeepSeek V4 Pro","free":false,"access":"premium_only"},
				{"id":"abliterated-large-v2","name":"Abliterated Large V2","display_name":"Abliterated Large V2","free":false,"access":"premium_only","section":"defense"},
				{"id":"private-free-seat","name":"Private Free Seat","display_name":"Private Free Seat","free":true,"access":"free_unlimited","section":"private"}
			]
		}`))
	}))
	defer feed.Close()
	allowSuggestedModelsFeedForTest(t, feed.URL, feed.Client())

	req := httptest.NewRequest(http.MethodGet,
		"/api/providers/suggested-models?url="+url.QueryEscape(feed.URL)+"&type=freepi-free", nil)
	rec := httptest.NewRecorder()
	HandleSuggestedModels(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var out struct {
		Data []suggestedModel `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("failed to unmarshal: %v", err)
	}

	want := []string{"particle", "deepseek-v4.1-flash", "solar-mini-4"}
	got := make([]string, 0, len(out.Data))
	for _, m := range out.Data {
		got = append(got, m.ID)
	}
	if len(got) != len(want) {
		t.Fatalf("expected %v, got %v", want, got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("expected %v, got %v", want, got)
		}
	}

	// display_name is what the dashboard row shows; `name` carries the ad copy.
	if out.Data[0].Name != "Particle-1" {
		t.Fatalf("expected the display_name Particle-1, got %q", out.Data[0].Name)
	}
}
