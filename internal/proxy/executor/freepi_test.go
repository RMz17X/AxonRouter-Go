package executor

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"axonrouter/proxy/internal/providers"
)

func TestForwardFreePi_RewritesDeveloperRoleToSystem(t *testing.T) {
	RegisterAll()
	if Get("free-pi") == nil || Get("fp") == nil {
		t.Fatal("free-pi and fp must be registered in executor registry")
	}

	var received []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var err error
		received, err = io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read request body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"c1","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()

	body := []byte(`{"model":"particle","temperature":0.2,"messages":[{"role":"developer","content":"Be concise."},{"role":"user","content":"hi"}]}`)
	rec := httptest.NewRecorder()
	if err := ForwardFreePi(rec, &Request{
		Ctx:      t.Context(),
		Client:   srv.Client(),
		Config:   &providers.ProviderConfig{BaseURL: srv.URL + "/chat/completions"},
		APIKey:   "tok",
		Provider: "free-pi",
		Body:     body,
	}); err != nil {
		t.Fatalf("ForwardFreePi failed: %v", err)
	}

	var got struct {
		Temperature float64                    `json:"temperature"`
		Messages    []map[string]jsontext.Value `json:"messages"`
	}
	if err := json.Unmarshal(received, &got); err != nil {
		t.Fatalf("unmarshal received body: %v", err)
	}
	if got.Temperature != 0.2 {
		t.Errorf("temperature = %v, want 0.2 (untouched fields must survive)", got.Temperature)
	}
	if len(got.Messages) != 2 {
		t.Fatalf("messages len = %d, want 2", len(got.Messages))
	}
	if string(got.Messages[0]["role"]) != `"system"` {
		t.Errorf("messages[0].role = %s, want \"system\"", got.Messages[0]["role"])
	}
	if string(got.Messages[1]["role"]) != `"user"` {
		t.Errorf("messages[1].role = %s, want \"user\"", got.Messages[1]["role"])
	}
}

func TestRewriteDeveloperRoleToSystem_FastPath(t *testing.T) {
	in := []byte(`{"model":"particle","messages":[{"role":"system","content":"hi"},{"role":"user","content":"yo"}]}`)
	out := rewriteDeveloperRoleToSystem(in)
	if &out[0] != &in[0] {
		t.Fatal("expected zero-alloc fast path when body does not contain \"developer\"")
	}
}
