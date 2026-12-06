package executor

import (
	"bytes"
	"io"
	"mime"
	"mime/multipart"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	json "encoding/json/v2"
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

// The free lane writes raw text in its own chunk sizes, so a rune can straddle
// two reads. Every byte handed to json.Marshal must be a complete sequence, or
// the rune is replaced with U+FFFD and a Chinese or emoji answer arrives
// visibly corrupted.
func TestDeepAISplitUTF8(t *testing.T) {
	tests := []struct {
		name      string
		input     string
		wantText  string
		wantCarry string
	}{
		{name: "empty", input: "", wantText: "", wantCarry: ""},
		{name: "ascii", input: "hello", wantText: "hello", wantCarry: ""},
		{name: "complete two byte rune", input: "é", wantText: "é", wantCarry: ""},
		{name: "complete four byte rune", input: "🌍", wantText: "🌍", wantCarry: ""},
		{
			name:      "two bytes of three byte rune",
			input:     "\xe4\xbd",
			wantText:  "",
			wantCarry: "\xe4\xbd",
		},
		{
			name:      "text then two bytes of three byte rune",
			input:     "hi\xe4\xbd",
			wantText:  "hi",
			wantCarry: "\xe4\xbd",
		},
		{
			name:      "three bytes of four byte rune",
			input:     "a\xf0\x9f\x8c",
			wantText:  "a",
			wantCarry: "\xf0\x9f\x8c",
		},
		{
			name:      "invalid bytes are not held back",
			input:     "a\xff\xfe",
			wantText:  "a\xff\xfe",
			wantCarry: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			text, carry := deepaiSplitUTF8([]byte(tt.input))
			if text != tt.wantText {
				t.Errorf("text = %q, want %q", text, tt.wantText)
			}
			if string(carry) != tt.wantCarry {
				t.Errorf("carry = %q, want %q", carry, tt.wantCarry)
			}
		})
	}
}

// byteReader hands out at most step bytes per Read, which is how the split-rune
// case is forced deterministically instead of hoping a network read boundaries
// lands mid-rune.
type byteReader struct {
	data []byte
	step int
}

func (r *byteReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := r.step
	if n > len(r.data) {
		n = len(r.data)
	}
	if n > len(p) {
		n = len(p)
	}
	copy(p, r.data[:n])
	r.data = r.data[n:]
	return n, nil
}

type streamFrame struct {
	Choices []struct {
		Delta struct {
			Content string `json:"content"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
}

func decodeStreamFrames(t *testing.T, body string) []streamFrame {
	t.Helper()
	var frames []streamFrame
	for _, block := range strings.Split(body, "\n\n") {
		line := strings.TrimSpace(block)
		if line == "" || line == "data: [DONE]" {
			continue
		}
		if !strings.HasPrefix(line, "data: ") {
			t.Fatalf("frame is not an SSE data line: %q", line)
		}
		var frame streamFrame
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &frame); err != nil {
			t.Fatalf("unmarshal frame %q: %v", line, err)
		}
		frames = append(frames, frame)
	}
	return frames
}

func TestDeepAIStreamBodyPreservesSplitRunes(t *testing.T) {
	const answer = "你好世界 🌍 héllo"
	rec := httptest.NewRecorder()

	err := deepaiStreamBody(rec, rec, &byteReader{data: []byte(answer), step: 1}, "chatcmpl-test", 1, "chat-standard")
	if err != nil {
		t.Fatalf("deepaiStreamBody() error = %v", err)
	}

	frames := decodeStreamFrames(t, rec.Body.String())
	if len(frames) == 0 {
		t.Fatal("expected at least one frame")
	}

	var got strings.Builder
	for _, frame := range frames {
		if len(frame.Choices) != 1 {
			t.Fatalf("frame has %d choices, want 1", len(frame.Choices))
		}
		content := frame.Choices[0].Delta.Content
		if !utf8.ValidString(content) {
			t.Fatalf("frame content is not valid UTF-8: %q", content)
		}
		if strings.ContainsRune(content, utf8.RuneError) {
			t.Fatalf("frame content contains U+FFFD: %q", content)
		}
		got.WriteString(content)
	}
	if got.String() != answer {
		t.Errorf("reassembled content = %q, want %q", got.String(), answer)
	}
	if last := frames[len(frames)-1]; last.Choices[0].FinishReason == nil || *last.Choices[0].FinishReason != "stop" {
		t.Errorf("last frame finish_reason = %v, want stop", last.Choices[0].FinishReason)
	}
}

// A truncated sequence at EOF is emitted rather than dropped: the client sees a
// replacement character, not a silently shortened answer.
func TestDeepAIStreamBodyFlushesTruncatedTail(t *testing.T) {
	rec := httptest.NewRecorder()

	err := deepaiStreamBody(rec, rec, &byteReader{data: []byte("hi\xe4\xbd"), step: 4}, "chatcmpl-test", 1, "chat-standard")
	if err != nil {
		t.Fatalf("deepaiStreamBody() error = %v", err)
	}

	var got strings.Builder
	for _, frame := range decodeStreamFrames(t, rec.Body.String()) {
		got.WriteString(frame.Choices[0].Delta.Content)
	}
	if !strings.ContainsRune(got.String(), utf8.RuneError) {
		t.Errorf("reassembled content = %q, want a replacement character for the truncated tail", got.String())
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
