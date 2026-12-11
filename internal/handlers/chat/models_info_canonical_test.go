package chat

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

// GET /v1/models/info must answer with the one published id for a model,
// whichever accepted spelling the caller used: the canonical lebrel/<model>,
// the storage alias lb/<model>, or a legacy doubled id left over from the old
// composition. Before the fix the canonical spelling 404'd because the
// catalogue stores the prefixed id and the lookup compared it against the bare
// remainder.
func TestHandleModelsInfoPublishesCanonicalLebrelID(t *testing.T) {
	const wantID = "lebrel/deepseek-v4.1-flash-uncensored"
	tests := []struct {
		name    string
		request string
		wantID  string
		want    int
	}{
		{name: "catalogue id", request: "lebrel/deepseek-v4.1-flash-uncensored", wantID: wantID, want: http.StatusOK},
		{name: "bare model under the published prefix", request: "lebrel/glm-5.3-flash-uncensored", wantID: "lebrel/glm-5.3-flash-uncensored", want: http.StatusOK},
		{name: "storage alias", request: "lb/qwen3.8-27b-uncensored", wantID: "lebrel/qwen3.8-27b-uncensored", want: http.StatusOK},
		{name: "storage alias onto the catalogue id", request: "lb/lebrel/deepseek-v4.1-flash-uncensored", wantID: wantID, want: http.StatusOK},
		{name: "legacy doubled id", request: "lebrel/lebrel/deepseek-v4.1-flash-uncensored", wantID: wantID, want: http.StatusOK},
		{name: "unknown model", request: "lebrel/does-not-exist", want: http.StatusNotFound},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := &ChatHandler{}
			rec := httptest.NewRecorder()
			h.HandleModelsInfo(rec, httptest.NewRequest(http.MethodGet, "/v1/models/info?"+url.Values{"id": {tt.request}}.Encode(), nil))
			if rec.Code != tt.want {
				t.Fatalf("HandleModelsInfo(%q) status = %d, want %d: %s", tt.request, rec.Code, tt.want, rec.Body.String())
			}
			if tt.want != http.StatusOK {
				return
			}
			var info struct {
				ID      string `json:"id"`
				OwnedBy string `json:"owned_by"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
				t.Fatalf("decode body: %v (%s)", err, rec.Body.String())
			}
			if info.ID != tt.wantID {
				t.Errorf("id = %q, want %q", info.ID, tt.wantID)
			}
			if info.OwnedBy != "lebrel" {
				t.Errorf("owned_by = %q, want %q", info.OwnedBy, "lebrel")
			}
		})
	}
}
