package executor

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"axonrouter/proxy/internal/models"
	"axonrouter/proxy/internal/providers"
)

func makeTestJWT(exp int64) string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	payload, _ := json.Marshal(map[string]any{"exp": exp})
	return header + "." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
}

type mockConnUpdater struct {
	mu   sync.Mutex
	conn *models.ProviderConnection
	data string
}

func (m *mockConnUpdater) GetProviderConnectionByID(id string) (*models.ProviderConnection, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.conn == nil || m.conn.ID != id {
		return nil, nil
	}
	cp := *m.conn
	return &cp, nil
}

func (m *mockConnUpdater) UpdateConnectionData(id, data string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data = data
	if m.conn != nil && m.conn.ID == id {
		m.conn.Data = data
	}
	return nil
}

func TestInfinallRefreshTokenFromPaste(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "bare token",
			raw:  "rt-bare-123",
			want: "rt-bare-123",
		},
		{
			name: "cookie header",
			raw:  "foo=bar; refresh_token=rt-cookie-456; Path=/",
			want: "rt-cookie-456",
		},
		{
			name: "credential.example.json object cookies",
			raw:  `{"cookies":{"refresh_token":"rt-json-789"},"email":"a@b.com"}`,
			want: "rt-json-789",
		},
		{
			name: "cookies array",
			raw:  `{"cookies":[{"name":"refresh_token","value":"rt-arr-000"}]}`,
			want: "rt-arr-000",
		},
		{
			name: "flat json refreshToken",
			raw:  `{"refreshToken":"rt-flat-111"}`,
			want: "rt-flat-111",
		},
		{
			name: "empty",
			raw:  "   ",
			want: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := InfinallRefreshTokenFromPaste(tt.raw); got != tt.want {
				t.Errorf("InfinallRefreshTokenFromPaste() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestInfinallSplitMessages(t *testing.T) {
	raw := []infinallRawMsg{
		{Role: "system", Content: []byte(`"Be concise."`)},
		{Role: "user", Content: []byte(`"First question"`)},
		{Role: "assistant", Content: []byte(`"First answer"`)},
		{Role: "user", Content: []byte(`[{"type":"text","text":"Second"},{"type":"input_text","text":"question"}]`)},
	}
	msg, hist, userSeq, title, ok := infinallSplitMessages(raw, "")
	if !ok {
		t.Fatalf("expected ok=true")
	}
	if msg != "Second\nquestion" {
		t.Errorf("message = %q, want %q", msg, "Second\nquestion")
	}
	if userSeq != 1 {
		t.Errorf("userSeq = %d, want 1", userSeq)
	}
	if title != "First question" {
		t.Errorf("title = %q, want %q", title, "First question")
	}
	if len(hist) != 2 || hist[0].Content != "Be concise.\n\nFirst question" {
		t.Errorf("unexpected history: %+v", hist)
	}
}

func TestForwardInfinall_ToolCalls(t *testing.T) {
	accessJWT := makeTestJWT(time.Now().Add(15 * time.Minute).Unix())
	var capturedMsg, capturedHistory string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/refresh":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"accessToken":"` + accessJWT + `"}}`))
		case "/chat/api/chat":
			_ = r.ParseMultipartForm(1 << 20)
			capturedMsg = r.FormValue("message")
			capturedHistory = r.FormValue("history")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"run_id":"run-tool-1"}`))
		case "/chat/api/runs/run-tool-1/events":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"type\":\"model\",\"model\":\"claude-opus-5-5\"}\n\n"))
			_, _ = w.Write([]byte(`data: "Let me check that.\n{\"name\":\"get_weather\",\"arguments\":{\"city\":\"Jakarta\"}}"` + "\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	body := []byte(`{
		"model": "claude-opus-5-5",
		"tools": [{"type":"function","function":{"name":"get_weather","description":"Get weather","parameters":{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}}}],
		"messages": [
			{"role":"user","content":"Check Tokyo first"},
			{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Tokyo\"}"}}]},
			{"role":"tool","tool_call_id":"call_1","content":"22C sunny"},
			{"role":"user","content":"Now Jakarta"}
		],
		"stream": true
	}`)

	rec := httptest.NewRecorder()
	err := ForwardInfinall(rec, &Request{
		Ctx:          context.Background(),
		Client:       srv.Client(),
		Config:       &providers.ProviderConfig{BaseURL: srv.URL},
		Provider:     "infinall",
		APIKey:       "rt-tool-test",
		ConnectionID: "conn-inf-tool",
		ModelName:    "claude-opus-5-5",
		Body:         body,
		IsStream:     true,
	})
	if err != nil {
		t.Fatalf("ForwardInfinall tool stream error: %v", err)
	}
	if !strings.Contains(capturedHistory, "get_weather") || !strings.Contains(capturedHistory, "22C sunny") {
		t.Errorf("expected tool prompt + tool result in history, got: %s (msg=%s)", capturedHistory, capturedMsg)
	}
	out := rec.Body.String()
	if !strings.Contains(out, `"get_weather"`) || !strings.Contains(out, `"finish_reason":"tool_calls"`) {
		t.Fatalf("expected streamed tool_calls, got: %s", out)
	}
}

func TestForwardInfinall_StreamAndNonStream(t *testing.T) {
	accessJWT := makeTestJWT(time.Now().Add(15 * time.Minute).Unix())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/refresh":
			if r.Header.Get("Cookie") != "refresh_token=rt-init" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "refresh_token", Value: "rt-rotated", Path: "/"})
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"accessToken":"` + accessJWT + `"}}`))
		case "/chat/api/chat":
			if r.Header.Get("Authorization") != "Bearer "+accessJWT {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if r.FormValue("model") != "claude-opus-5-5" || r.FormValue("message") != "hi" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"run_id":"run-123"}`))
		case "/chat/api/runs/run-123/events":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"type\":\"model\",\"model\":\"claude-opus-5-5\"}\n\n"))
			_, _ = w.Write([]byte("data: \"Hello \"\n\n"))
			_, _ = w.Write([]byte("data: \"world!\"\n\n"))
			_, _ = w.Write([]byte("data: {\"type\":\"context\",\"used\":42}\n\n"))
			_, _ = w.Write([]byte("data: {\"type\":\"run_end\",\"status\":\"completed\"}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	updater := &mockConnUpdater{
		conn: &models.ProviderConnection{
			ID:       "conn-inf-1",
			Provider: "infinall",
			Data:     `{"apiKey":"rt-init"}`,
		},
	}

	// 1. Non-stream call triggers refresh, rotation persistence, and collects text.
	rec := httptest.NewRecorder()
	err := ForwardInfinall(rec, &Request{
		Ctx:          context.Background(),
		Client:       srv.Client(),
		Config:       &providers.ProviderConfig{BaseURL: srv.URL},
		Provider:     "infinall",
		APIKey:       "rt-init",
		ConnectionID: "conn-inf-1",
		ConnUpdater:  updater,
		ModelName:    "claude-opus-5-5",
		Body:         []byte(`{"model":"claude-opus-5-5","messages":[{"role":"user","content":"hi"}]}`),
		IsStream:     false,
	})
	if err != nil {
		t.Fatalf("ForwardInfinall non-stream error: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var resp struct {
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens int `json:"prompt_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if len(resp.Choices) != 1 || resp.Choices[0].Message.Content != "Hello world!" {
		t.Fatalf("unexpected choices: %+v", resp.Choices)
	}
	if resp.Usage.PromptTokens != 42 {
		t.Errorf("prompt_tokens = %d, want 42", resp.Usage.PromptTokens)
	}
	if !strings.Contains(updater.data, "rt-rotated") {
		t.Errorf("expected rotated refresh_token to be persisted, got %s", updater.data)
	}

	// 2. Stream call reuses cached accessToken without hitting /auth/refresh again.
	streamRec := httptest.NewRecorder()
	err = ForwardInfinall(streamRec, &Request{
		Ctx:          context.Background(),
		Client:       srv.Client(),
		Config:       &providers.ProviderConfig{BaseURL: srv.URL},
		Provider:     "infinall",
		APIKey:       "rt-init",
		ConnectionID: "conn-inf-1",
		ModelName:    "claude-opus-5-5",
		Body:         []byte(`{"model":"claude-opus-5-5","messages":[{"role":"user","content":"hi"}],"stream":true}`),
		IsStream:     true,
	})
	if err != nil {
		t.Fatalf("ForwardInfinall stream error: %v", err)
	}
	body := streamRec.Body.String()
	if !strings.Contains(body, `"Hello "`) || !strings.Contains(body, `"world!"`) || !strings.Contains(body, "data: [DONE]") {
		t.Fatalf("unexpected stream body: %s", body)
	}
}
