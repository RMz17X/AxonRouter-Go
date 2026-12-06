package translator

import (
	"encoding/json"
	"strings"
	"testing"
)

// mmClaudeProse and mmClaudeMarkupTail are the real mmg/MiniMax-M3.1-Flash
// capture, split where the stream actually split it: the model emitted the
// prose and the start of the delimiter in one text_delta and the rest of the
// markup in the next. Nothing about the markup is recognizable in the first
// frame alone, which is why a per-frame reader leaked it.
const (
	mmClaudeProse      = "Now I understand the picture. Let me read the full runner to make precise changes."
	mmClaudeSplitAt    = "]<]minim"
	mmClaudeMarkup     = mmClaudeSplitAt + "ax[>[<tool_call>]<]minimax[>[<invoke name=\"read\">]<]minimax[>[<file_path>/workspaces/petanian/workers/runner.py]<]minimax[>[</file_path>]<]minimax[>[<intent>Read runner head]<]minimax[>[</intent>]<]minimax[>[<limit>50</limit>]<]minimax[>[</invoke>]<]minimax[>[</tool_call>"
	mmClaudeLeakedText = mmClaudeProse + mmClaudeMarkup
)

func TestMiniMaxClaudeStreamFilter_SplitMarkupRecoversToolUse(t *testing.T) {
	filter := NewMiniMaxClaudeStreamFilter()
	var frames []MiniMaxClaudeFrame

	frames = append(frames, filter.Process("message_start", mmClaudeJSON(t, map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id": "msg_mm", "type": "message", "role": "assistant",
			"model": "MiniMax-M3.1-Flash", "content": []any{},
		},
	}))...)
	frames = append(frames, filter.Process("content_block_start", mmClaudeJSON(t, map[string]any{
		"type": "content_block_start", "index": 0,
		"content_block": map[string]any{"type": "text", "text": ""},
	}))...)
	frames = append(frames, filter.Process("content_block_delta", mmClaudeTextDelta(t, 0, mmClaudeProse+mmClaudeSplitAt))...)
	frames = append(frames, filter.Process("content_block_delta", mmClaudeTextDelta(t, 0, mmClaudeMarkup[len(mmClaudeSplitAt):]))...)
	frames = append(frames, filter.Process("content_block_stop", mmClaudeJSON(t, map[string]any{
		"type": "content_block_stop", "index": 0,
	}))...)
	frames = append(frames, filter.Process("message_delta", mmClaudeJSON(t, map[string]any{
		"type":  "message_delta",
		"delta": map[string]any{"stop_reason": "end_turn"},
		"usage": map[string]any{"output_tokens": 42},
	}))...)

	out := joinClaudeFrames(frames)
	for _, marker := range []string{miniMaxDelimiter, "<tool_call>", "</invoke>"} {
		if strings.Contains(out, marker) {
			t.Errorf("markup %q reached the client:\n%s", marker, out)
		}
	}
	if !strings.Contains(out, mmClaudeProse) {
		t.Errorf("prose was lost or altered:\n%s", out)
	}
	if !strings.Contains(out, `"type":"tool_use"`) {
		t.Errorf("no tool_use block emitted:\n%s", out)
	}
	if !strings.Contains(out, `"name":"read"`) {
		t.Errorf("tool_use block lost its name:\n%s", out)
	}
	// The text block already occupies index 0, so the synthesized block must take
	// the next free index rather than collide with it.
	if !strings.Contains(out, `"index":1`) {
		t.Errorf("synthesized block did not take the next free index:\n%s", out)
	}
	if !strings.Contains(out, `"stop_reason":"tool_use"`) {
		t.Errorf("stop_reason was not retargeted:\n%s", out)
	}
	if strings.Contains(out, `"stop_reason":"end_turn"`) {
		t.Errorf("the upstream stop_reason survived alongside the rewrite:\n%s", out)
	}

	input := mmClaudeToolUseInput(t, frames)
	want := map[string]any{
		"file_path": "/workspaces/petanian/workers/runner.py",
		"intent":    "Read runner head",
		"limit":     float64(50),
	}
	for key, value := range want {
		if input[key] != value {
			t.Errorf("recovered argument %s = %v, want %v", key, input[key], value)
		}
	}
}

// TestMiniMaxClaudeStreamFilter_StopReasonRewrite pins which upstream stop
// reasons may be replaced. Claiming tool_use after a truncated or refused turn
// would tell the client to dispatch a call the model never finished making.
func TestMiniMaxClaudeStreamFilter_StopReasonRewrite(t *testing.T) {
	tests := []struct {
		name     string
		upstream string
		want     string
	}{
		{name: "end_turn becomes tool_use", upstream: "end_turn", want: "tool_use"},
		{name: "stop_sequence becomes tool_use", upstream: "stop_sequence", want: "tool_use"},
		{name: "absent stop reason becomes tool_use", upstream: "", want: "tool_use"},
		{name: "max_tokens is preserved", upstream: "max_tokens", want: "max_tokens"},
		{name: "refusal is preserved", upstream: "refusal", want: "refusal"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			filter := NewMiniMaxClaudeStreamFilter()
			filter.Process("content_block_delta", mmClaudeTextDelta(t, 0, mmClaudeMarkup))
			delta := map[string]any{"stop_reason": tt.upstream}
			if tt.upstream == "" {
				delta = map[string]any{}
			}
			frames := filter.Process("message_delta", mmClaudeJSON(t, map[string]any{
				"type": "message_delta", "delta": delta,
			}))

			var terminal map[string]any
			if err := json.Unmarshal(frames[len(frames)-1].Data, &terminal); err != nil {
				t.Fatalf("terminal frame is not JSON: %v", err)
			}
			got, _ := terminal["delta"].(map[string]any)["stop_reason"].(string)
			if got != tt.want {
				t.Errorf("stop_reason = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestMiniMaxClaudeStreamFilter_MessageStopDrainsPending covers a stream that
// ends without a message_delta: the recovered call must still be emitted rather
// than lost with the stream.
func TestMiniMaxClaudeStreamFilter_MessageStopDrainsPending(t *testing.T) {
	filter := NewMiniMaxClaudeStreamFilter()
	filter.Process("content_block_delta", mmClaudeTextDelta(t, 0, mmClaudeProse+mmClaudeMarkup))
	frames := filter.Process("message_stop", []byte(`{"type":"message_stop"}`))

	if last := frames[len(frames)-1].Event; last != "message_stop" {
		t.Errorf("last frame is %q, want the upstream message_stop", last)
	}
	out := joinClaudeFrames(frames)
	if !strings.Contains(out, `"name":"read"`) {
		t.Errorf("call was dropped when the stream ended early:\n%s", out)
	}
	if strings.Contains(out, miniMaxDelimiter) {
		t.Errorf("markup reached the client:\n%s", out)
	}
}

// TestMiniMaxClaudeStreamFilter_IrrelevantEventsPassThrough pins the zero-cost
// path: an event with no markup relevance is forwarded with its original bytes,
// so a healthy stream is not re-encoded frame by frame.
func TestMiniMaxClaudeStreamFilter_IrrelevantEventsPassThrough(t *testing.T) {
	tests := []struct {
		name  string
		event string
		data  string
	}{
		{name: "message_start", event: "message_start", data: `{"type":"message_start","message":{"id":"m","role":"assistant"}}`},
		{name: "ping", event: "ping", data: `{"type":"ping"}`},
		{name: "content_block_start without markup", event: "content_block_start", data: `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"Hello"}}`},
		{name: "non-text delta", event: "content_block_delta", data: `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"hmm"}}`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			filter := NewMiniMaxClaudeStreamFilter()
			frames := filter.Process(tt.event, []byte(tt.data))
			if len(frames) != 1 {
				t.Fatalf("got %d frames, want 1", len(frames))
			}
			if frames[0].Event != tt.event {
				t.Errorf("event = %q, want %q", frames[0].Event, tt.event)
			}
			if string(frames[0].Data) != tt.data {
				t.Errorf("payload was re-encoded:\ngot  %s\nwant %s", frames[0].Data, tt.data)
			}
		})
	}
}

func TestFilterMiniMaxClaudeJSON(t *testing.T) {
	textBlock := func(text string) []any {
		return []any{map[string]any{"type": "text", "text": text}}
	}
	message := func(stopReason string, content any) map[string]any {
		return map[string]any{
			"id": "msg_1", "type": "message", "role": "assistant",
			"stop_reason": stopReason, "content": content,
		}
	}

	tests := []struct {
		name        string
		message     map[string]any
		wantChanged bool
		assert      func(t *testing.T, root map[string]any)
	}{
		{
			name:        "markup becomes a tool_use block",
			message:     message("end_turn", textBlock(mmClaudeLeakedText)),
			wantChanged: true,
			assert: func(t *testing.T, root map[string]any) {
				blocks := root["content"].([]any)
				if len(blocks) != 2 {
					t.Fatalf("got %d content blocks, want text + tool_use", len(blocks))
				}
				text := blocks[0].(map[string]any)["text"].(string)
				if text != mmClaudeProse {
					t.Errorf("text block = %q, want the prose alone", text)
				}
				call, ok := blocks[1].(map[string]any)
				if !ok || call["type"] != "tool_use" || call["name"] != "read" {
					t.Fatalf("second block is not the recovered read call: %v", blocks[1])
				}
				input := call["input"].(map[string]any)
				if input["file_path"] != "/workspaces/petanian/workers/runner.py" {
					t.Errorf("input lost file_path: %v", input)
				}
				if root["stop_reason"] != "tool_use" {
					t.Errorf("stop_reason = %v, want tool_use", root["stop_reason"])
				}
			},
		},
		{
			name:        "markup-only text block is dropped",
			message:     message("end_turn", textBlock(mmClaudeMarkup)),
			wantChanged: true,
			assert: func(t *testing.T, root map[string]any) {
				blocks := root["content"].([]any)
				if len(blocks) != 1 {
					t.Fatalf("got %d content blocks, want only the tool_use", len(blocks))
				}
				if blocks[0].(map[string]any)["type"] != "tool_use" {
					t.Errorf("an empty text block was kept: %v", blocks[0])
				}
			},
		},
		{
			name:        "truncated turn keeps max_tokens",
			message:     message("max_tokens", textBlock(mmClaudeMarkup)),
			wantChanged: true,
			assert: func(t *testing.T, root map[string]any) {
				if root["stop_reason"] != "max_tokens" {
					t.Errorf("stop_reason = %v, want max_tokens preserved", root["stop_reason"])
				}
			},
		},
		{
			name:        "no markup is left alone",
			message:     message("end_turn", textBlock("All done.")),
			wantChanged: false,
		},
		{
			name: "existing tool_use blocks are not duplicated",
			message: message("tool_use", []any{
				map[string]any{"type": "tool_use", "id": "t1", "name": "read", "input": map[string]any{}},
			}),
			wantChanged: false,
		},
		{
			// The markup is present, so the filter gets past its cheap gate and has
			// to reject the response on shape alone.
			name:        "content that is not a block list is left alone",
			message:     message("end_turn", mmClaudeMarkup),
			wantChanged: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := mmClaudeJSON(t, tt.message)

			out, changed := FilterMiniMaxClaudeJSON(body)
			if changed != tt.wantChanged {
				t.Fatalf("changed = %v, want %v", changed, tt.wantChanged)
			}
			if !changed {
				if string(out) != string(body) {
					t.Errorf("untouched body was rewritten:\ngot  %s\nwant %s", out, body)
				}
				return
			}
			var root map[string]any
			if err := json.Unmarshal(out, &root); err != nil {
				t.Fatalf("rewritten body is not JSON: %v", err)
			}
			if tt.assert == nil {
				t.Fatalf("a changed body needs an assertion")
			}
			tt.assert(t, root)
		})
	}
}

func mmClaudeJSON(t *testing.T, value map[string]any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal fixture: %v", err)
	}
	return data
}

func mmClaudeTextDelta(t *testing.T, index int, text string) []byte {
	t.Helper()
	return mmClaudeJSON(t, map[string]any{
		"type":  "content_block_delta",
		"index": index,
		"delta": map[string]any{"type": "text_delta", "text": text},
	})
}

func joinClaudeFrames(frames []MiniMaxClaudeFrame) string {
	var b strings.Builder
	for _, frame := range frames {
		b.WriteString(frame.Event)
		b.WriteByte(' ')
		b.Write(frame.Data)
		b.WriteByte('\n')
	}
	return b.String()
}

// mmClaudeToolUseInput returns the arguments carried by the first synthesized
// input_json_delta, decoded, so a test can compare them as data rather than as
// an escaped JSON string.
func mmClaudeToolUseInput(t *testing.T, frames []MiniMaxClaudeFrame) map[string]any {
	t.Helper()
	for _, frame := range frames {
		var raw map[string]any
		if err := json.Unmarshal(frame.Data, &raw); err != nil {
			continue
		}
		delta, _ := raw["delta"].(map[string]any)
		if delta == nil {
			continue
		}
		if deltaType, _ := delta["type"].(string); deltaType != "input_json_delta" {
			continue
		}
		partial, _ := delta["partial_json"].(string)
		var input map[string]any
		if err := json.Unmarshal([]byte(partial), &input); err != nil {
			t.Fatalf("partial_json %q is not valid JSON: %v", partial, err)
		}
		return input
	}
	t.Fatalf("no input_json_delta frame in:\n%s", joinClaudeFrames(frames))
	return nil
}
