package translator

import (
	json "encoding/json/v2"
	"strings"
	"testing"
)

func TestExtractMiniMaxToolCalls(t *testing.T) {
	tests := []struct {
		name      string
		input     string
		wantProse string
		wantName  string
		wantArgs  map[string]any
	}{
		{
			name:      "minimax delimiter with direct arg tags",
			input:     `Now I understand the picture. Let me read the full runner to make precise changes.]<]minimax[>[<tool_call>]<]minimax[>[<invoke name="read">]<]minimax[>[<file_path>/workspaces/petanian/workers/runner.py]<]minimax[>[</file_path>]<]minimax[>[<intent>Read runner head]<]minimax[>[</intent>]<]minimax[>[<limit>50</limit>]<]minimax[>[</invoke>]<]minimax[>[</tool_call>`,
			wantProse: "Now I understand the picture. Let me read the full runner to make precise changes.",
			wantName:  "read",
			wantArgs: map[string]any{
				"file_path": "/workspaces/petanian/workers/runner.py",
				"intent":    "Read runner head",
				"limit":     float64(50),
			},
		},
		{
			name:      "minimax:tool_call with parameter tags",
			input:     `<minimax:tool_call><invoke name="bash"><parameter name="command">ls -la</parameter><parameter name="timeout">5000</parameter></invoke></minimax:tool_call>`,
			wantProse: "",
			wantName:  "bash",
			wantArgs: map[string]any{
				"command": "ls -la",
				"timeout": float64(5000),
			},
		},
		{
			name:      "plain tool_call with invoke",
			input:     `Checking file.<tool_call><invoke name="read"><file_path>go.mod</file_path></invoke></tool_call>`,
			wantProse: "Checking file.",
			wantName:  "read",
			wantArgs: map[string]any{
				"file_path": "go.mod",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			prose, calls := ExtractMiniMaxToolCalls(tt.input)
			if prose != tt.wantProse {
				t.Errorf("prose = %q, want %q", prose, tt.wantProse)
			}
			if len(calls) != 1 {
				t.Fatalf("len(calls) = %d, want 1", len(calls))
			}
			if calls[0].Name != tt.wantName {
				t.Errorf("name = %q, want %q", calls[0].Name, tt.wantName)
			}
			var gotArgs map[string]any
			if err := json.Unmarshal([]byte(calls[0].Arguments), &gotArgs); err != nil {
				t.Fatalf("unmarshal args %q: %v", calls[0].Arguments, err)
			}
			for k, wantV := range tt.wantArgs {
				if gotArgs[k] != wantV {
					t.Errorf("arg[%q] = %#v, want %#v", k, gotArgs[k], wantV)
				}
			}
		})
	}
}

func TestMiniMaxToolStreamFilter_SplitChunks(t *testing.T) {
	f := NewMiniMaxToolStreamFilter()

	chunks := []string{
		`{"id":"1","choices":[{"index":0,"delta":{"content":"Let me check.]<]"}}]}`,
		`{"id":"1","choices":[{"index":0,"delta":{"content":"minimax[>[<tool_call>]<]minimax[>[<invoke name=\"read\">]"}}]}`,
		`{"id":"1","choices":[{"index":0,"delta":{"content":"<]minimax[>[<file_path>/tmp/a.py]<]minimax[>[</file_path>"}}]}`,
		`{"id":"1","choices":[{"index":0,"delta":{"content":"]<]minimax[>[</invoke>]<]minimax[>[</tool_call>"}}]}`,
		`{"id":"1","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
	}

	var prose strings.Builder
	var emittedToolCalls int
	var finalFinishReason string

	for _, raw := range chunks {
		out, _ := f.FilterSSEPayload([]byte(raw))
		if strings.Contains(string(out), "minimax[>[") || strings.Contains(string(out), "<tool_call>") {
			t.Fatalf("raw minimax markup leaked in output: %s", out)
		}
		var parsed map[string]any
		if err := json.Unmarshal(out, &parsed); err != nil {
			t.Fatalf("unmarshal output: %v", err)
		}
		choice := parsed["choices"].([]any)[0].(map[string]any)
		if fr, ok := choice["finish_reason"].(string); ok && fr != "" {
			finalFinishReason = fr
		}
		if delta, ok := choice["delta"].(map[string]any); ok {
			if c, ok := delta["content"].(string); ok {
				prose.WriteString(c)
			}
			if tcs, ok := delta["tool_calls"].([]any); ok {
				emittedToolCalls += len(tcs)
			}
		}
	}

	if prose.String() != "Let me check." {
		t.Errorf("prose = %q, want %q", prose.String(), "Let me check.")
	}
	if emittedToolCalls != 1 {
		t.Errorf("emittedToolCalls = %d, want 1", emittedToolCalls)
	}
	if finalFinishReason != "tool_calls" {
		t.Errorf("finish_reason = %q, want tool_calls", finalFinishReason)
	}
}

func TestMiniMaxToolStreamFilter_BenignTrailingBracketFlushes(t *testing.T) {
	f := NewMiniMaxToolStreamFilter()
	out1, _ := f.FilterSSEPayload([]byte(`{"id":"1","choices":[{"index":0,"delta":{"content":"array [1]"}}]}`))
	out2, _ := f.FilterSSEPayload([]byte(`{"id":"1","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`))

	var p1, p2 map[string]any
	_ = json.Unmarshal(out1, &p1)
	_ = json.Unmarshal(out2, &p2)
	c1, _ := p1["choices"].([]any)[0].(map[string]any)["delta"].(map[string]any)["content"].(string)
	c2, _ := p2["choices"].([]any)[0].(map[string]any)["delta"].(map[string]any)["content"].(string)
	if c1+c2 != "array [1]" {
		t.Errorf("combined prose = %q, want %q", c1+c2, "array [1]")
	}
}

func TestFilterMiniMaxOpenAIJSON(t *testing.T) {
	raw := []byte(`{"id":"1","choices":[{"index":0,"message":{"role":"assistant","content":"Ok.]<]minimax[>[<tool_call>]<]minimax[>[<invoke name=\"read\">]<]minimax[>[<file_path>a.go</file_path>]<]minimax[>[</invoke>]<]minimax[>[</tool_call>"},"finish_reason":"stop"}]}`)
	out, changed := FilterMiniMaxOpenAIJSON(raw)
	if !changed {
		t.Fatal("expected FilterMiniMaxOpenAIJSON to report changed=true")
	}
	if strings.Contains(string(out), "minimax[>[") {
		t.Fatalf("minimax delimiter leaked: %s", out)
	}
	var parsed map[string]any
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	choice := parsed["choices"].([]any)[0].(map[string]any)
	if choice["finish_reason"] != "tool_calls" {
		t.Errorf("finish_reason = %v, want tool_calls", choice["finish_reason"])
	}
	msg := choice["message"].(map[string]any)
	if msg["content"] != "Ok." {
		t.Errorf("content = %v, want Ok.", msg["content"])
	}
	tcs := msg["tool_calls"].([]any)
	if len(tcs) != 1 {
		t.Fatalf("len(tool_calls) = %d, want 1", len(tcs))
	}
}
