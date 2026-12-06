package executor

import (
	"bytes"
	"io"
	"mime"
	"mime/multipart"
	"testing"
)

func TestDeepAIIslandHash(t *testing.T) {
	// Verify island hash calculation is non-empty and stable
	h1 := deepaiIslandHash("test-string-input")
	h2 := deepaiIslandHash("test-string-input")
	if h1 == "" {
		t.Fatalf("expected non-empty hash, got empty string")
	}
	if h1 != h2 {
		t.Fatalf("expected stable hash, got %q != %q", h1, h2)
	}

	key := deepaiGenerateKey(deepaiUA, "123456789012")
	if key == "" {
		t.Fatalf("expected non-empty key, got empty string")
	}
}

func TestDeepAIMapModel(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"chat-standard", "chat_standard"},
		{"chat-genius", "chat_genius"},
		{"super-genius", "super_genius"},
		{"standard", "standard"},
		{"unknown-model", "chat_standard"},
	}

	for _, tt := range tests {
		got := deepaiMapModel(tt.input)
		if got != tt.expected {
			t.Errorf("deepaiMapModel(%q) = %q, expected %q", tt.input, got, tt.expected)
		}
	}
}

// The multipart envelope is the whole contract with the free lane: the page
// reads chat_style, chatHistory and model, and nothing else.
func TestDeepAIFormBodyEnvelope(t *testing.T) {
	history := []byte(`[{"role":"user","content":"hi"}]`)

	body, contentType, err := deepaiFormBody("chat_standard", history)
	if err != nil {
		t.Fatalf("deepaiFormBody() error = %v", err)
	}

	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		t.Fatalf("parse content type %q: %v", contentType, err)
	}
	if mediaType != "multipart/form-data" {
		t.Fatalf("media type = %q, want multipart/form-data", mediaType)
	}

	reader := multipart.NewReader(bytes.NewReader(body.Bytes()), params["boundary"])
	fields := map[string]string{}
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("read part: %v", err)
		}
		raw, err := io.ReadAll(part)
		if err != nil {
			t.Fatalf("read part body: %v", err)
		}
		fields[part.FormName()] = string(raw)
	}

	want := map[string]string{
		"chat_style":  "chat",
		"chatHistory": string(history),
		"model":       "chat_standard",
	}
	if len(fields) != len(want) {
		t.Errorf("envelope has %d fields (%v), want %d", len(fields), fields, len(want))
	}
	for key, value := range want {
		if fields[key] != value {
			t.Errorf("field %q = %q, want %q", key, fields[key], value)
		}
	}
}
