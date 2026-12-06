package translator

import (
	"bytes"
	"encoding/json"
)

// FilterMiniMaxClaudeJSON rewrites a non-streaming Claude Messages response:
// recovered MiniMax tool calls become `tool_use` content blocks, the raw markup
// leaves the text, and `stop_reason` becomes `tool_use` so the client dispatches
// the call instead of treating the turn as a finished answer.
//
// The streaming half of the same job lives in minimax_claude.go; this is the
// body-shaped half, where the whole reply is available at once and a recovered
// call can simply be appended as a block.
func FilterMiniMaxClaudeJSON(body []byte) ([]byte, bool) {
	// Same cheap gate FilterMiniMaxOpenAIJSON uses: the markup always carries
	// either the provider's own delimiter or a bare <tool_call>.
	if !bytes.Contains(body, []byte("minimax")) && !bytes.Contains(body, []byte("<tool_call>")) {
		return body, false
	}
	var root map[string]any
	if err := json.Unmarshal(body, &root); err != nil {
		return body, false
	}
	blocks, ok := root["content"].([]any)
	if !ok {
		return body, false
	}

	rewritten, calls := rewriteClaudeTextBlocks(blocks)
	if len(calls) == 0 {
		return body, false
	}
	for _, call := range calls {
		rewritten = append(rewritten, claudeToolUseBlock(call))
	}
	root["content"] = rewritten
	patchClaudeMessageStopReason(root)

	out, err := json.Marshal(root)
	if err != nil {
		return body, false
	}
	return out, true
}

// rewriteClaudeTextBlocks strips the markup from every text block and returns
// the recovered calls alongside the rewritten list. A block that held nothing
// but markup is dropped rather than left empty for the client to render.
func rewriteClaudeTextBlocks(blocks []any) ([]any, []MiniMaxParsedToolCall) {
	out := make([]any, 0, len(blocks)+1)
	var calls []MiniMaxParsedToolCall
	for _, blk := range blocks {
		block, ok := blk.(map[string]any)
		if !ok {
			out = append(out, blk)
			continue
		}
		if blockType, _ := block["type"].(string); blockType != "text" {
			out = append(out, block)
			continue
		}
		text, _ := block["text"].(string)
		clean, found := ExtractMiniMaxToolCalls(text)
		calls = append(calls, found...)
		if clean == "" && len(found) > 0 {
			continue
		}
		block["text"] = clean
		out = append(out, block)
	}
	return out, calls
}

// claudeToolUseBlock renders a recovered call in Anthropic's block shape. The
// arguments arrive as a JSON string; a call whose arguments will not parse still
// becomes a block with empty input, because a dispatched call the model can see
// reported is more useful to the caller than markup in the prose.
func claudeToolUseBlock(call MiniMaxParsedToolCall) map[string]any {
	var input any
	if err := json.Unmarshal([]byte(call.Arguments), &input); err != nil {
		input = map[string]any{}
	}
	return map[string]any{
		"type":  "tool_use",
		"id":    call.ID,
		"name":  call.Name,
		"input": input,
	}
}

func patchClaudeMessageStopReason(root map[string]any) {
	if stopReasonIsReplaceable(root["stop_reason"]) {
		root["stop_reason"] = "tool_use"
	}
}
