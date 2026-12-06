package executor

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
)

// mcodeClaudeSSE is the Claude Messages turn a mcode lane produced when it
// leaked its raw chat-template tool markup into the assistant text. It is the
// real shape captured from mmg/MiniMax-M3.1-Flash, streamed the way the upstream
// actually sent it: the first content_block_delta ends in the middle of the
// `]<]minimax[>[` delimiter, so the markup only becomes recognizable once the
// next frame arrives. A filter that reads frames one at a time sees two harmless
// fragments and forwards both.
func mcodeClaudeSSE() string {
	return strings.Join([]string{
		mmSSE("message_start", `{"type":"message_start","message":{"id":"msg_mm","type":"message","role":"assistant","model":"MiniMax-M3.1-Flash","content":[],"usage":{"input_tokens":10,"output_tokens":1}}}`),
		mmSSE("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`),
		mmSSE("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"I read the runner.]<]minim"}}`),
		mmSSE("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ax[>[<tool_call>]<]minimax[>[<invoke name=\"read\">]<]minimax[>[<file_path>/workspaces/petanian/workers/runner.py]<]minimax[>[</file_path>]<]minimax[>[<limit>50</limit>]<]minimax[>[</invoke>]<]minimax[>[</tool_call>"}}`),
		mmSSE("content_block_stop", `{"type":"content_block_stop","index":0}`),
		mmSSE("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":42}}`),
		mmSSE("message_stop", `{"type":"message_stop"}`),
	}, "")
}

func mmSSE(event, data string) string {
	return "event: " + event + "\ndata: " + data + "\n\n"
}

// mcodeRequest is the request a mcode connection carries: the provider and model
// both name MiniMax, and the caller declared tools.
func mcodeRequest(clientIsClaude bool) *Request {
	return &Request{
		Ctx:           context.Background(),
		Provider:      "minimax-code-global",
		ModelName:     "MiniMax-M3.1-Flash",
		Body:          []byte(`{"model":"MiniMax-M3.1-Flash","tools":[{"type":"function"}]}`),
		IsStream:      true,
		ClaudeClient:  clientIsClaude,
		TranslateResp: clientIsClaude,
	}
}

// TestHandleClaudeMessagesStream_McodeLaneRecoversToolCall covers the reported
// leak on the path that bypassed the filter entirely: minimax-code-global
// answers in Claude Messages format, so its stream never reached the Chat
// Completions lane where the MiniMax filter was wired.
func TestHandleClaudeMessagesStream_McodeLaneRecoversToolCall(t *testing.T) {
	rec := httptest.NewRecorder()
	if err := handleClaudeMessagesStream(rec, mcodeRequest(false), strings.NewReader(mcodeClaudeSSE())); err != nil {
		t.Fatalf("handleClaudeMessagesStream: %v", err)
	}
	got := rec.Body.String()

	assertNoMiniMaxMarkup(t, got)
	if !strings.Contains(got, "I read the runner.") {
		t.Errorf("prose before the markup was lost:\n%s", got)
	}
	if !strings.Contains(got, `"tool_calls"`) {
		t.Errorf("no delta.tool_calls emitted:\n%s", got)
	}
	if !strings.Contains(got, `"name":"read"`) {
		t.Errorf("recovered call lost its name:\n%s", got)
	}
	if !strings.Contains(got, `runner.py`) {
		t.Errorf("recovered call lost its argument:\n%s", got)
	}
	if !strings.Contains(got, `"finish_reason":"tool_calls"`) {
		t.Errorf("finish_reason was not retargeted to tool_calls:\n%s", got)
	}
}

// TestHandleClaudeMessagesStream_McodeLaneClaudeClient covers the /v1/messages
// client, whose stream is relayed in Claude's own frames rather than translated.
// The markup must come back as a real tool_use block, not as stripped text: a
// Claude-native caller dispatches on the block and stalls on prose.
func TestHandleClaudeMessagesStream_McodeLaneClaudeClient(t *testing.T) {
	rec := httptest.NewRecorder()
	if err := handleClaudeMessagesStream(rec, mcodeRequest(true), strings.NewReader(mcodeClaudeSSE())); err != nil {
		t.Fatalf("handleClaudeMessagesStream: %v", err)
	}
	got := rec.Body.String()

	assertNoMiniMaxMarkup(t, got)
	if !strings.Contains(got, `"type":"tool_use"`) {
		t.Errorf("no tool_use block emitted:\n%s", got)
	}
	if !strings.Contains(got, `"name":"read"`) {
		t.Errorf("tool_use block lost its name:\n%s", got)
	}
	if !strings.Contains(got, `"type":"input_json_delta"`) {
		t.Errorf("tool_use block carried no arguments:\n%s", got)
	}
	if !strings.Contains(got, `"stop_reason":"tool_use"`) {
		t.Errorf("stop_reason was not retargeted to tool_use:\n%s", got)
	}
	if !strings.Contains(got, "I read the runner.") {
		t.Errorf("prose before the markup was lost:\n%s", got)
	}
}

// TestHandleClaudeMessagesStream_OtherProviderUnaffected pins the gate. The
// filter keys off the MiniMax provider and model, never off the shape of the
// text, so an unrelated Claude upstream that happens to carry these tags is
// relayed untouched. Widening it would be the cross-provider hijack the
// provider-isolation rule forbids.
func TestHandleClaudeMessagesStream_OtherProviderUnaffected(t *testing.T) {
	req := mcodeRequest(true)
	req.Provider = "claude"
	req.ModelName = "claude-sonnet-4-5"

	rec := httptest.NewRecorder()
	if err := handleClaudeMessagesStream(rec, req, strings.NewReader(mcodeClaudeSSE())); err != nil {
		t.Fatalf("handleClaudeMessagesStream: %v", err)
	}
	if !strings.Contains(rec.Body.String(), "<tool_call>") {
		t.Errorf("a non-MiniMax provider was rewritten:\n%s", rec.Body.String())
	}
}

func assertNoMiniMaxMarkup(t *testing.T, got string) {
	t.Helper()
	for _, marker := range []string{"]<]minimax[>[", "<tool_call>", "<invoke name=", "</invoke>"} {
		if strings.Contains(got, marker) {
			t.Errorf("raw MiniMax markup %q reached the client:\n%s", marker, got)
		}
	}
}
