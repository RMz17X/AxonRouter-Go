package translator

import (
	"bytes"
	json "encoding/json/v2"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
)

// MiniMax M2.x/M3.x models sometimes leak their raw chat-template tool-call
// markup into assistant text when an OpenAI-compatible upstream fails to parse
// it into structured `tool_calls`:
//
//	]<]minimax[>[<tool_call>]<]minimax[>[<invoke name="read">]<]minimax[>[<file_path>/a/b.py</file_path>]<]minimax[>[</invoke>]<]minimax[>[</tool_call>
//
// Variants without the `]<]minimax[>[` special-token delimiter also appear:
//
//	<minimax:tool_call><invoke name="read"><parameter name="path">/a/b.py</parameter></invoke></minimax:tool_call>
//	<tool_call><invoke name="read"><file_path>/a/b.py</file_path></invoke></tool_call>
//
// MiniMaxToolStreamFilter buffers only when one of these markers (or a
// trailing prefix of one) appears in `delta.content`, extracts the `<invoke>`
// calls into OpenAI `delta.tool_calls`, and rewrites `finish_reason` from
// `"stop"` to `"tool_calls"`.

const miniMaxDelimiter = "]<]minimax[>["

var (
	miniMaxInvokeOpenRE = regexp.MustCompile(`<invoke\s+name="([^"]+)"\s*>`)
	miniMaxParamTagRE   = regexp.MustCompile(`(?s)<parameter\s+name="([^"]+)"\s*>(.*?)</parameter>`)
	miniMaxOpenTagRE    = regexp.MustCompile(`<([a-zA-Z_][a-zA-Z0-9_-]*)>`)

	miniMaxCallSeq atomic.Uint64

	// Longest-first trailing prefixes that could begin a MiniMax tool-call block
	// across chunk boundaries.
	miniMaxPartialPrefixes = []string{
		"]<]minimax[>[",
		"]<]minimax[>",
		"]<]minimax[",
		"]<]minimax",
		"]<]minima",
		"]<]minim",
		"]<]mini",
		"]<]min",
		"]<]mi",
		"]<]m",
		"]<]",
		"]<",
		"]",
		"<minimax:tool_call",
		"<minimax:tool_cal",
		"<minimax:tool_ca",
		"<minimax:tool_c",
		"<minimax:tool_",
		"<minimax:tool",
		"<minimax:too",
		"<minimax:to",
		"<minimax:t",
		"<minimax:",
		"<minimax",
		"<minima",
		"<minim",
		"<mini",
		"<min",
		"<mi",
		"<m",
		"<tool_call",
		"<tool_cal",
		"<tool_ca",
		"<tool_c",
		"<tool_",
		"<tool",
		"<too",
		"<to",
		"<t",
		"<",
	}
)

// MiniMaxParsedToolCall is one tool invocation recovered from MiniMax markup.
type MiniMaxParsedToolCall struct {
	ID        string
	Name      string
	Arguments string
}

// MiniMaxToolStreamFilter maintains per-stream state to intercept MiniMax
// tool-call markup split across OpenAI SSE chunks and emit structured
// `delta.tool_calls` instead of leaking raw tags.
type MiniMaxToolStreamFilter struct {
	inBlock       bool
	closeTag      string
	blockBuf      strings.Builder
	prefixBuf     string
	emittedCalls  bool
	nextCallIndex int
}

// NewMiniMaxToolStreamFilter initializes a new streaming MiniMax tool-call filter.
func NewMiniMaxToolStreamFilter() *MiniMaxToolStreamFilter {
	return &MiniMaxToolStreamFilter{}
}

// HasMiniMaxToolMarkup reports whether text contains a MiniMax tool-call marker.
func HasMiniMaxToolMarkup(text string) bool {
	if strings.Contains(text, miniMaxDelimiter) || strings.Contains(text, "<minimax:tool_call>") {
		return true
	}
	return strings.Contains(text, "<tool_call>") && strings.Contains(text, "<invoke ")
}

// ExtractMiniMaxToolCalls parses MiniMax tool-call blocks out of text,
// returning the clean prose (with delimiters and tool blocks removed) and the
// recovered tool calls.
func ExtractMiniMaxToolCalls(text string) (cleanText string, calls []MiniMaxParsedToolCall) {
	if !HasMiniMaxToolMarkup(text) {
		return text, nil
	}

	var prose strings.Builder
	rest := text
	for rest != "" {
		start, closeTag := findMiniMaxBlockStart(rest)
		if start == -1 {
			prose.WriteString(stripMiniMaxDelimiters(rest))
			break
		}
		prose.WriteString(stripMiniMaxDelimiters(rest[:start]))
		afterStart := rest[start:]

		end := findMiniMaxBlockEnd(afterStart, closeTag)
		if end == -1 {
			// Unclosed block (e.g. truncated stream): parse any complete <invoke>
			// inside it and drop the raw markup so it never leaks as prose.
			calls = append(calls, parseMiniMaxInvokes(afterStart)...)
			break
		}
		block := afterStart[:end]
		calls = append(calls, parseMiniMaxInvokes(block)...)
		rest = afterStart[end:]
	}

	return strings.TrimSpace(prose.String()), calls
}

func findMiniMaxBlockStart(s string) (idx int, closeTag string) {
	type candidate struct {
		idx      int
		closeTag string
	}
	var best *candidate

	check := func(marker, closer string) {
		i := strings.Index(s, marker)
		if i == -1 {
			return
		}
		if best == nil || i < best.idx {
			best = &candidate{idx: i, closeTag: closer}
		}
	}

	check("<minimax:tool_call>", "</minimax:tool_call>")
	check("<tool_call>", "</tool_call>")

	// If `]<]minimax[>[` precedes `<tool_call>` or `<invoke`, start at the
	// delimiter so it is consumed along with the block.
	if delimIdx := strings.Index(s, miniMaxDelimiter); delimIdx != -1 {
		if best == nil || delimIdx < best.idx {
			closer := "</tool_call>"
			if !strings.Contains(s[delimIdx:], "<tool_call>") && strings.Contains(s[delimIdx:], "<invoke ") {
				closer = "</invoke>"
			}
			best = &candidate{idx: delimIdx, closeTag: closer}
		}
	}

	if best == nil {
		return -1, ""
	}
	return best.idx, best.closeTag
}

func findMiniMaxBlockEnd(s, closeTag string) int {
	if idx := strings.Index(s, closeTag); idx != -1 {
		end := idx + len(closeTag)
		// Consume a trailing delimiter if immediately attached.
		if strings.HasPrefix(s[end:], miniMaxDelimiter) {
			end += len(miniMaxDelimiter)
		}
		return end
	}
	return -1
}

func stripMiniMaxDelimiters(s string) string {
	return strings.ReplaceAll(s, miniMaxDelimiter, "")
}

func parseMiniMaxInvokes(block string) []MiniMaxParsedToolCall {
	cleaned := stripMiniMaxDelimiters(block)
	var calls []MiniMaxParsedToolCall
	rest := cleaned

	for {
		loc := miniMaxInvokeOpenRE.FindStringSubmatchIndex(rest)
		if loc == nil {
			break
		}
		name := strings.TrimSpace(rest[loc[2]:loc[3]])
		bodyStart := loc[1]
		afterOpen := rest[bodyStart:]
		closeIdx := strings.Index(afterOpen, "</invoke>")
		var invokeBody string
		if closeIdx == -1 {
			invokeBody = afterOpen
			rest = ""
		} else {
			invokeBody = afterOpen[:closeIdx]
			rest = afterOpen[closeIdx+len("</invoke>"):]
		}
		if name == "" {
			continue
		}
		argsJSON := parseMiniMaxInvokeArgs(invokeBody)
		seq := miniMaxCallSeq.Add(1)
		calls = append(calls, MiniMaxParsedToolCall{
			ID:        fmt.Sprintf("call_mm_%d", seq),
			Name:      name,
			Arguments: argsJSON,
		})
	}
	return calls
}

func parseMiniMaxInvokeArgs(body string) string {
	args := make(map[string]any)

	// Style 1: <parameter name="key">value</parameter>
	for _, m := range miniMaxParamTagRE.FindAllStringSubmatch(body, -1) {
		key := strings.TrimSpace(m[1])
		if key != "" {
			args[key] = coerceMiniMaxArgValue(strings.TrimSpace(m[2]))
		}
	}

	// Style 2: <key>value</key>
	if len(args) == 0 {
		rest := body
		for {
			loc := miniMaxOpenTagRE.FindStringSubmatchIndex(rest)
			if loc == nil {
				break
			}
			tagName := rest[loc[2]:loc[3]]
			valStart := loc[1]
			closeTag := "</" + tagName + ">"
			closeIdx := strings.Index(rest[valStart:], closeTag)
			if closeIdx == -1 {
				break
			}
			rawVal := strings.TrimSpace(rest[valStart : valStart+closeIdx])
			args[tagName] = coerceMiniMaxArgValue(rawVal)
			rest = rest[valStart+closeIdx+len(closeTag):]
		}
	}

	b, err := json.Marshal(args)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func coerceMiniMaxArgValue(raw string) any {
	if raw == "" {
		return ""
	}
	if raw == "true" {
		return true
	}
	if raw == "false" {
		return false
	}
	if i, err := strconv.ParseInt(raw, 10, 64); err == nil {
		return i
	}
	if f, err := strconv.ParseFloat(raw, 64); err == nil && !strings.ContainsAny(raw, " \t\n") {
		return f
	}
	if (strings.HasPrefix(raw, "{") && strings.HasSuffix(raw, "}")) ||
		(strings.HasPrefix(raw, "[") && strings.HasSuffix(raw, "]")) {
		var v any
		if err := json.Unmarshal([]byte(raw), &v); err == nil {
			return v
		}
	}
	return raw
}

// FilterSSEPayload inspects one OpenAI SSE `data:` JSON payload, stripping any
// MiniMax tool-call markup from `delta.content`, buffering across chunks when a
// block is open, and emitting structured `delta.tool_calls` once the closing
// tag arrives.
func (f *MiniMaxToolStreamFilter) FilterSSEPayload(payload []byte) ([]byte, bool) {
	if !bytes.Contains(payload, []byte(`"choices"`)) {
		return payload, false
	}
	// Zero-alloc fast path when idle and payload has no trigger characters.
	if !f.inBlock && f.prefixBuf == "" && !f.emittedCalls &&
		!bytes.Contains(payload, []byte("]")) && !bytes.Contains(payload, []byte("<")) {
		return payload, false
	}

	var chunk map[string]any
	if err := json.Unmarshal(payload, &chunk); err != nil {
		return payload, false
	}
	choices, ok := chunk["choices"].([]any)
	if !ok || len(choices) == 0 {
		return payload, false
	}

	changed := false
	for _, c := range choices {
		choice, ok := c.(map[string]any)
		if !ok {
			continue
		}
		if delta, ok := choice["delta"].(map[string]any); ok {
			content, _ := delta["content"].(string)
			if content != "" || f.prefixBuf != "" || f.inBlock {
				cleanOut, calls := f.feed(content)
				if cleanOut != content || len(calls) > 0 {
					changed = true
					if cleanOut == "" {
						delete(delta, "content")
					} else {
						delta["content"] = cleanOut
					}
					if len(calls) > 0 {
						delta["tool_calls"] = f.toOpenAIDeltaToolCalls(calls)
						f.emittedCalls = true
					}
				}
			}
		}

		if fr, ok := choice["finish_reason"].(string); ok && fr != "" {
			if tail, tailCalls := f.flush(); tail != "" || len(tailCalls) > 0 {
				changed = true
				delta, _ := choice["delta"].(map[string]any)
				if delta == nil {
					delta = map[string]any{}
					choice["delta"] = delta
				}
				if tail != "" {
					prev, _ := delta["content"].(string)
					delta["content"] = prev + tail
				}
				if len(tailCalls) > 0 {
					delta["tool_calls"] = f.toOpenAIDeltaToolCalls(tailCalls)
					f.emittedCalls = true
				}
			}
			if f.emittedCalls && fr == "stop" {
				choice["finish_reason"] = "tool_calls"
				changed = true
			}
		}
	}

	if !changed {
		return payload, false
	}
	out, err := json.Marshal(chunk)
	if err != nil {
		return payload, false
	}
	return out, true
}

func (f *MiniMaxToolStreamFilter) feed(chunk string) (string, []MiniMaxParsedToolCall) {
	text := f.prefixBuf + chunk
	f.prefixBuf = ""

	var out strings.Builder
	var calls []MiniMaxParsedToolCall

	for text != "" {
		if !f.inBlock {
			start, closeTag := findMiniMaxBlockStart(text)
			if start == -1 {
				// Hold back any trailing prefix that could start a MiniMax block.
				for _, p := range miniMaxPartialPrefixes {
					if strings.HasSuffix(text, p) {
						f.prefixBuf = p
						text = text[:len(text)-len(p)]
						break
					}
				}
				out.WriteString(stripMiniMaxDelimiters(text))
				break
			}
			out.WriteString(stripMiniMaxDelimiters(text[:start]))
			f.inBlock = true
			f.closeTag = closeTag
			f.blockBuf.Reset()
			text = text[start:]
		} else {
			f.blockBuf.WriteString(text)
			text = ""
			bufStr := f.blockBuf.String()
			end := findMiniMaxBlockEnd(bufStr, f.closeTag)
			if end == -1 {
				break
			}
			block := bufStr[:end]
			remainder := bufStr[end:]
			calls = append(calls, parseMiniMaxInvokes(block)...)
			f.inBlock = false
			f.closeTag = ""
			f.blockBuf.Reset()
			text = remainder
		}
	}

	return out.String(), calls
}

func (f *MiniMaxToolStreamFilter) flush() (string, []MiniMaxParsedToolCall) {
	var tail string
	if f.prefixBuf != "" {
		tail = stripMiniMaxDelimiters(f.prefixBuf)
		f.prefixBuf = ""
	}
	var calls []MiniMaxParsedToolCall
	if f.inBlock {
		calls = parseMiniMaxInvokes(f.blockBuf.String())
		f.blockBuf.Reset()
		f.inBlock = false
		f.closeTag = ""
	}
	return tail, calls
}

// FeedText runs one assistant-text fragment through the filter, returning the
// clean text to forward and any tool calls recovered from it.
//
// It is the text-level entry point for a caller that already holds the assistant
// text in its own protocol: a Claude Messages stream carries it in
// `content_block_delta.text` rather than in an OpenAI `delta.content`, so
// FilterSSEPayload's envelope does not fit. The parser state is shared, so a
// caller picks one of the two entry points for a whole turn and never mixes
// them.
func (f *MiniMaxToolStreamFilter) FeedText(chunk string) (string, []MiniMaxParsedToolCall) {
	return f.feed(chunk)
}

// FlushText releases whatever FeedText is still holding at the end of a turn: a
// held-back partial marker, or an unclosed tool block whose closing tag never
// arrived.
func (f *MiniMaxToolStreamFilter) FlushText() (string, []MiniMaxParsedToolCall) {
	return f.flush()
}

func (f *MiniMaxToolStreamFilter) toOpenAIDeltaToolCalls(calls []MiniMaxParsedToolCall) []map[string]any {
	out := make([]map[string]any, 0, len(calls))
	for _, call := range calls {
		idx := f.nextCallIndex
		f.nextCallIndex++
		out = append(out, map[string]any{
			"index": idx,
			"id":    call.ID,
			"type":  "function",
			"function": map[string]any{
				"name":      call.Name,
				"arguments": call.Arguments,
			},
		})
	}
	return out
}

// FilterMiniMaxOpenAIJSON rewrites a non-streaming OpenAI chat.completion JSON
// response if `choices[].message.content` contains MiniMax tool-call markup.
func FilterMiniMaxOpenAIJSON(body []byte) ([]byte, bool) {
	if !bytes.Contains(body, []byte("minimax")) && !bytes.Contains(body, []byte("<tool_call>")) {
		return body, false
	}
	var resp map[string]any
	if err := json.Unmarshal(body, &resp); err != nil {
		return body, false
	}
	choices, ok := resp["choices"].([]any)
	if !ok || len(choices) == 0 {
		return body, false
	}

	changed := false
	for _, c := range choices {
		choice, ok := c.(map[string]any)
		if !ok {
			continue
		}
		msg, ok := choice["message"].(map[string]any)
		if !ok {
			continue
		}
		content, _ := msg["content"].(string)
		if !HasMiniMaxToolMarkup(content) {
			continue
		}
		cleanText, calls := ExtractMiniMaxToolCalls(content)
		if len(calls) == 0 {
			continue
		}
		changed = true
		if cleanText == "" {
			msg["content"] = nil
		} else {
			msg["content"] = cleanText
		}
		tcList := make([]map[string]any, 0, len(calls))
		for _, call := range calls {
			tcList = append(tcList, map[string]any{
				"id":   call.ID,
				"type": "function",
				"function": map[string]any{
					"name":      call.Name,
					"arguments": call.Arguments,
				},
			})
		}
		msg["tool_calls"] = tcList
		if fr, _ := choice["finish_reason"].(string); fr == "" || fr == "stop" {
			choice["finish_reason"] = "tool_calls"
		}
	}

	if !changed {
		return body, false
	}
	out, err := json.Marshal(resp)
	if err != nil {
		return body, false
	}
	return out, true
}
