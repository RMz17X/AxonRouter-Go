package tokensaver

import (
	"container/list"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
)

func TestCompressMessages_UnchangedPayloadIsNotRewritten(t *testing.T) {
	content := `{"value":"` + strings.Repeat("x", MinCompressSize) + `"}`
	body := []byte("{ \n\"messages\":[{\"role\":\"tool\",\"content\":" + fmt.Sprintf("%q", content) + "}] \n}")

	out, changed := CompressMessages(body)
	if changed {
		t.Fatal("changed = true for structured content that remains unchanged")
	}
	if string(out) != string(body) {
		t.Fatalf("unchanged payload was rewritten:\n got: %s\nwant: %s", out, body)
	}
}

func TestProcessRequestMessages_BypassUsesFinalMessageState(t *testing.T) {
	tests := []struct {
		name       string
		messages   []map[string]string
		wantBypass bool
		wantInput  bool
	}{
		{
			name: "last messages retain detail request after prompt compression",
			messages: []map[string]string{
				{"role": "user", "content": "Please explain in detail how this works"},
			},
			wantBypass: true,
			wantInput:  true,
		},
		{
			name: "detail request outside last three messages does not bypass",
			messages: []map[string]string{
				{"role": "user", "content": "explain in detail"},
				{"role": "user", "content": "one"},
				{"role": "user", "content": "two"},
				{"role": "user", "content": "three"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body, err := json.Marshal(map[string]any{"messages": tt.messages})
			if err != nil {
				t.Fatal(err)
			}
			_, _, inputChanged, bypass := ProcessRequestMessages(body, RTKConfig{}, "", false, true, true)
			if bypass != tt.wantBypass {
				t.Errorf("bypass = %t, want %t", bypass, tt.wantBypass)
			}
			if inputChanged != tt.wantInput {
				t.Errorf("inputChanged = %t, want %t", inputChanged, tt.wantInput)
			}
		})
	}
}

func TestProcessRequestMessages_BypassFallsBackToInput(t *testing.T) {
	body := []byte(`{"messages":"not-an-array","input":[{"role":"user","content":"DROP TABLE users"}]}`)

	_, _, _, bypass := ProcessRequestMessages(body, RTKConfig{}, "", false, true, true)
	if !bypass {
		t.Fatal("bypass did not fall back to input when messages was not an array")
	}
}

func TestCompressText_DefaultCapPreservesSingleLineHeadAndTail(t *testing.T) {
	text := "important header " + strings.Repeat("x", RawCap) + " important tail"

	got := CompressTextDetailed(text, DefaultRTKConfig()).Text
	if len(got) > RawCap {
		t.Fatalf("compressed output has %d bytes, cap is %d", len(got), RawCap)
	}
	if !strings.HasPrefix(got, "important header ") {
		t.Error("head context was not preserved")
	}
	if !strings.HasSuffix(got, "important tail") {
		t.Error("tail context was not preserved")
	}
	if !strings.Contains(got, "tail preserved") {
		t.Error("truncation marker missing")
	}
}

func TestCompressMessages_OversizedErrorKeepsHeadAndTail(t *testing.T) {
	content := "Error: initial context\n" + strings.Repeat("stack frame\n", RawCap/12) + "final diagnostic context"
	body := []byte(fmt.Sprintf(`{"messages":[{"role":"tool","content":%q}]}`, content))

	out, changed := CompressMessages(body)
	if !changed {
		t.Fatal("expected oversized error output to be truncated")
	}
	var decoded struct {
		Messages []struct {
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(out, &decoded); err != nil {
		t.Fatalf("decode compressed request: %v", err)
	}
	if len(decoded.Messages) != 1 {
		t.Fatalf("got %d messages, want one", len(decoded.Messages))
	}
	got := decoded.Messages[0].Content
	if len(got) > RawCap {
		t.Fatalf("error output has %d bytes, cap is %d", len(got), RawCap)
	}
	if !strings.HasPrefix(got, "Error: initial context") {
		t.Error("error header was not preserved")
	}
	if !strings.HasSuffix(got, "final diagnostic context") {
		t.Error("final diagnostic context was not preserved")
	}
}

func TestCompressMessages_ProtectedOversizedErrorRemainsUntouched(t *testing.T) {
	content := "Error: " + strings.Repeat("trace frame\n", RawCap/12)
	body := []byte(fmt.Sprintf(`{"messages":[{"role":"tool","name":"Read","content":%q}]}`, content))

	out, changed := CompressMessages(body)
	if changed {
		t.Fatal("protected tool error was changed")
	}
	if string(out) != string(body) {
		t.Fatal("protected tool error request bytes changed")
	}
}

func TestCompressMessages_OversizedStructuredJSONIsPreserved(t *testing.T) {
	content := `{"value":"` + strings.Repeat("x", RawCap) + `"}`
	body := []byte(fmt.Sprintf(`{"messages":[{"role":"tool","content":%q}]}`, content))

	out, changed := CompressMessages(body)
	if changed {
		t.Fatal("structured JSON should not be truncated or rewritten")
	}
	if string(out) != string(body) {
		t.Fatal("structured JSON request bytes changed")
	}
}

func TestCompressionCacheKeyIncludesCommandAndConfig(t *testing.T) {
	base := DefaultRTKConfig()
	baseKey, ok := compressionCacheKey("repeated output", "shell", base)
	if !ok {
		t.Fatal("base cache key was not created")
	}
	tests := []struct {
		name    string
		command string
		config  RTKConfig
	}{
		{name: "command", command: "git status", config: base},
		{name: "max chars", command: "shell", config: func() RTKConfig {
			cfg := base
			cfg.MaxChars++
			return cfg
		}()},
		{name: "intensity", command: "shell", config: func() RTKConfig {
			cfg := base
			cfg.Intensity = "aggressive"
			return cfg
		}()},
		{name: "line cap", command: "shell", config: func() RTKConfig {
			cfg := base
			cfg.MaxLines++
			return cfg
		}()},
		{name: "category", command: "shell", config: func() RTKConfig {
			cfg := base
			cfg.Categories = map[string]bool{"git": false}
			return cfg
		}()},
		{name: "filter override", command: "shell", config: func() RTKConfig {
			cfg := base
			cfg.Filters = map[string]bool{"generic-output": false}
			return cfg
		}()},
		{name: "deduplication", command: "shell", config: func() RTKConfig {
			cfg := base
			cfg.Deduplicate = !cfg.Deduplicate
			return cfg
		}()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			key, ok := compressionCacheKey("repeated output", tt.command, tt.config)
			if !ok {
				t.Fatal("cache key was not created")
			}
			if key == baseKey {
				t.Fatal("cache key ignored command or output-affecting configuration")
			}
		})
	}
}

func TestMatchFilterBoundsContentScanButHonorsCommand(t *testing.T) {
	text := strings.Repeat("x", 8*1024) + "\nOn branch main\nChanges not staged for commit:"
	cfg := DefaultRTKConfig()

	if got := MatchFilter(text, "", cfg); got == nil || got.ID != "generic-output" {
		t.Fatalf("content match outside prefix selected %v, want generic-output", got)
	}
	if got := MatchFilter(text, "git status", cfg); got == nil || got.ID != "git-status" {
		t.Fatalf("command match = %v, want git-status", got)
	}
}

func TestCompressTextCacheRespectsMaxCharsConfig(t *testing.T) {
	text := strings.Repeat("x", 5000)
	shortConfig := DefaultRTKConfig()
	shortConfig.MaxChars = 1024
	longConfig := DefaultRTKConfig()
	longConfig.MaxChars = 2048

	short := CompressTextWithCommand(text, "shell", shortConfig)
	long := CompressTextWithCommand(text, "shell", longConfig)
	if len(short) > shortConfig.MaxChars || len(long) > longConfig.MaxChars {
		t.Fatalf("outputs exceeded their configured caps: short=%d long=%d", len(short), len(long))
	}
	if len(short) == len(long) {
		t.Fatalf("cache returned same-sized result for distinct caps: %d", len(short))
	}
}

func TestCompressionTextCacheIsBoundedAndConcurrentSafe(t *testing.T) {
	cache := compressionTextCache{
		entries: make(map[[sha256.Size]byte]*list.Element),
	}
	var workers sync.WaitGroup
	for worker := range 8 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for i := range 100 {
				text := fmt.Sprintf("worker-%d-entry-%d", worker, i)
				key := sha256.Sum256([]byte(text))
				cache.put(key, text)
				_, _ = cache.get(key)
			}
		}()
	}
	workers.Wait()

	cache.mu.Lock()
	defer cache.mu.Unlock()
	if len(cache.entries) > compressionCacheMaxEntries {
		t.Errorf("cache has %d entries, max is %d", len(cache.entries), compressionCacheMaxEntries)
	}
	if cache.bytes > compressionCacheMaxBytes {
		t.Errorf("cache uses %d bytes, max is %d", cache.bytes, compressionCacheMaxBytes)
	}
}

func BenchmarkCompressMessagesRepeatedMultiTurn(b *testing.B) {
	content := strings.Repeat("service healthy\n", 500) + "ERROR final diagnostic\n"
	messages := make([]map[string]any, 0, 12)
	for range 6 {
		messages = append(messages,
			map[string]any{"role": "assistant", "content": "checking service"},
			map[string]any{"role": "tool", "name": "shell", "content": content},
		)
	}
	body, err := json.Marshal(map[string]any{"messages": messages})
	if err != nil {
		b.Fatal(err)
	}
	cfg := DefaultRTKConfig()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = CompressMessagesWithConfig(body, cfg)
	}
}

func BenchmarkCompressLargeSingleLineOutput(b *testing.B) {
	text := "start " + strings.Repeat("x", RawCap*2) + " end"
	cfg := DefaultRTKConfig()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = CompressTextDetailed(text, cfg)
	}
}
