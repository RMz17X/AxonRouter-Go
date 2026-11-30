package media

import (
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"

	"axonrouter/proxy/internal/handlers/chat"
	"axonrouter/proxy/internal/models"
)

func TestMiniMaxSearch_Success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-cp-test" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var body struct {
			Q string `json:"q"`
		}
		if err := json.UnmarshalRead(r.Body, &body); err != nil || body.Q != "golang 1.27" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"organic": [
				{"title":"Go 1.27 Release","link":"https://go.dev/doc/go1.27","snippet":"Release notes","date":"2026-11-01"},
				{"title":"Go Blog","link":"https://go.dev/blog","snippet":"Blog post","date":""}
			],
			"base_resp": {"status_code": 0, "status_msg": "success"}
		}`))
	}))
	defer srv.Close()

	prev := miniMaxSearchEndpointOverride
	miniMaxSearchEndpointOverride = srv.URL
	defer func() { miniMaxSearchEndpointOverride = prev }()

	h := NewMediaHandler(nil, nil, &chat.ChatHandler{})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/search", nil)
	conn := &models.ProviderConnection{ID: "conn-mmg-1", Provider: "minimax-code-global"}
	connData := &chat.ConnectionData{APIKey: "sk-cp-test"}

	if err := h.tryMiniMaxSearchConn(rec, req, "minimax-code-global", "golang 1.27", 1, conn, connData); err != nil {
		t.Fatalf("tryMiniMaxSearchConn error: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var out SearchResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if out.Provider != "minimax-code-global" || len(out.Results) != 1 || out.Results[0].URL != "https://go.dev/doc/go1.27" {
		t.Fatalf("unexpected search response: %+v", out)
	}
}

func TestMiniMaxSearch_BaseRespAuthError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"base_resp":{"status_code":1004,"status_msg":"login fail"}}`))
	}))
	defer srv.Close()

	prev := miniMaxSearchEndpointOverride
	miniMaxSearchEndpointOverride = srv.URL
	defer func() { miniMaxSearchEndpointOverride = prev }()

	h := NewMediaHandler(nil, nil, &chat.ChatHandler{})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/search", nil)
	conn := &models.ProviderConnection{ID: "conn-mm-1", Provider: "minimax"}
	connData := &chat.ConnectionData{APIKey: "bad-key"}

	err := h.tryMiniMaxSearchConn(rec, req, "minimax", "test", 5, conn, connData)
	if err == nil || err.Status != http.StatusUnauthorized {
		t.Fatalf("expected 401 searchUpstreamError, got %+v", err)
	}
}
