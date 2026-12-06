package translator

import (
	"bytes"
	"encoding/json"
)

// MiniMaxClaudeFrame is one SSE event in the Claude Messages wire shape: an
// event name plus its JSON payload.
type MiniMaxClaudeFrame struct {
	Event string
	Data  []byte
}

// MiniMaxClaudeStreamFilter rewrites a Claude Messages SSE stream so raw MiniMax
// tool-call markup never reaches a /v1/messages client, and the call it encodes
// arrives as a real `tool_use` content block.
//
// The OpenAI lane reads that markup out of `choices[].delta.content` with
// MiniMaxToolStreamFilter. A Claude-native client on the same MiniMax upstream
// receives it in `content_block_delta.text` instead, where the OpenAI filter
// cannot see it, so this is the adapter for that envelope. The markup parser is
// shared rather than duplicated: FeedText/FlushText run the same state machine.
//
// Recovered calls are queued, not injected in place. The surrounding text block
// is already open and its deltas have been forwarded by the time the closing tag
// arrives, so a `tool_use` block cannot be spliced between them. The queue is
// drained immediately before `message_delta`, which is where the leaked markup
// sat in every capture: it is the model's closing act, not an interruption
// mid-sentence. That position is also the only legal one — a well-formed Claude
// stream closes every block it opened with `content_block_stop` before
// `message_delta`, so the block emitted here never opens while another is open.
type MiniMaxClaudeStreamFilter struct {
	core      MiniMaxToolStreamFilter
	pending   []MiniMaxParsedToolCall
	emitted   bool
	nextIndex int
}

// NewMiniMaxClaudeStreamFilter returns a filter for one Claude Messages stream.
func NewMiniMaxClaudeStreamFilter() *MiniMaxClaudeStreamFilter {
	return &MiniMaxClaudeStreamFilter{}
}

// Process rewrites one upstream Claude SSE event into the frames to forward. An
// empty result drops the event. An event with no MiniMax relevance is returned
// with its original bytes, so the common path adds no re-encoding.
func (f *MiniMaxClaudeStreamFilter) Process(eventType string, payload []byte) []MiniMaxClaudeFrame {
	trimmed := bytes.TrimSpace(payload)
	// Cheap gate: only the block and terminal events can carry markup, so a
	// message_start or ping is forwarded without being parsed.
	if len(trimmed) == 0 ||
		(!bytes.Contains(trimmed, []byte("content_block")) &&
			!bytes.Contains(trimmed, []byte("message_delta")) &&
			!bytes.Contains(trimmed, []byte("message_stop"))) {
		return claudeFrames(eventType, payload)
	}

	var raw map[string]any
	if err := json.Unmarshal(trimmed, &raw); err != nil {
		return claudeFrames(eventType, payload)
	}
	f.noteIndex(raw)

	switch eventTypeOf(raw, eventType) {
	case "content_block_delta":
		return f.processDelta(eventType, raw, payload)
	case "message_delta":
		return f.processMessageDelta(eventType, raw, payload)
	case "message_stop":
		return f.processMessageStop(eventType, payload)
	}
	return claudeFrames(eventType, payload)
}

// noteIndex keeps the next free content-block index above everything the
// upstream has used, so a synthesized `tool_use` block cannot collide with a
// block the model emitted itself.
func (f *MiniMaxClaudeStreamFilter) noteIndex(raw map[string]any) {
	idx, ok := raw["index"].(float64)
	if !ok {
		return
	}
	if int(idx) >= f.nextIndex {
		f.nextIndex = int(idx) + 1
	}
}

func (f *MiniMaxClaudeStreamFilter) processDelta(eventType string, raw map[string]any, payload []byte) []MiniMaxClaudeFrame {
	delta, _ := raw["delta"].(map[string]any)
	if delta == nil {
		return claudeFrames(eventType, payload)
	}
	if deltaType, _ := delta["type"].(string); deltaType != "text_delta" {
		return claudeFrames(eventType, payload)
	}
	text, _ := delta["text"].(string)
	if text == "" {
		return claudeFrames(eventType, payload)
	}

	clean, calls := f.core.FeedText(text)
	f.pending = append(f.pending, calls...)
	if clean == text {
		return claudeFrames(eventType, payload)
	}
	if clean == "" {
		// The whole delta was markup: forward nothing rather than an empty
		// text delta the client has to render.
		return nil
	}
	delta["text"] = clean
	rewritten, err := json.Marshal(raw)
	if err != nil {
		return claudeFrames(eventType, payload)
	}
	return claudeFrames(eventType, rewritten)
}

func (f *MiniMaxClaudeStreamFilter) processMessageDelta(eventType string, raw map[string]any, payload []byte) []MiniMaxClaudeFrame {
	f.drainCore()

	frames := f.drainPending()
	// Only a turn that produced a call has its stop reason rewritten, and only
	// then is the event re-encoded.
	if !f.emitted {
		return append(frames, MiniMaxClaudeFrame{Event: eventType, Data: payload})
	}
	patchClaudeDeltaStopReason(raw)
	rewritten, err := json.Marshal(raw)
	if err != nil {
		return append(frames, MiniMaxClaudeFrame{Event: eventType, Data: payload})
	}
	return append(frames, MiniMaxClaudeFrame{Event: eventType, Data: rewritten})
}

// processMessageStop covers a stream that ends without a message_delta, so a
// recovered call is still emitted instead of being lost with the stream.
func (f *MiniMaxClaudeStreamFilter) processMessageStop(eventType string, payload []byte) []MiniMaxClaudeFrame {
	f.drainCore()
	frames := f.drainPending()
	return append(frames, MiniMaxClaudeFrame{Event: eventType, Data: payload})
}

// drainCore moves whatever the parser still holds into the queue.
//
// A held-back partial marker is released as a call, never as text: the text
// block it interrupted has already been closed by the upstream's own deltas, so
// a late text delta would be an out-of-order frame. A partial marker that
// decoded to no call is dropped instead of being leaked, which is the whole
// point of the filter.
func (f *MiniMaxClaudeStreamFilter) drainCore() {
	_, calls := f.core.FlushText()
	f.pending = append(f.pending, calls...)
}

// drainPending emits one `tool_use` block per queued call, in the standard
// three-frame Anthropic shape: start, one input_json_delta carrying the
// arguments, stop.
func (f *MiniMaxClaudeStreamFilter) drainPending() []MiniMaxClaudeFrame {
	calls := f.pending
	if len(calls) == 0 {
		return nil
	}
	f.pending = nil

	frames := make([]MiniMaxClaudeFrame, 0, len(calls)*3)
	for _, call := range calls {
		index := f.nextIndex
		f.nextIndex++
		frames = append(frames,
			claudeFrame("content_block_start", map[string]any{
				"type":  "content_block_start",
				"index": index,
				"content_block": map[string]any{
					"type":  "tool_use",
					"id":    call.ID,
					"name":  call.Name,
					"input": map[string]any{},
				},
			}),
			claudeFrame("content_block_delta", map[string]any{
				"type":  "content_block_delta",
				"index": index,
				"delta": map[string]any{
					"type":         "input_json_delta",
					"partial_json": call.Arguments,
				},
			}),
			claudeFrame("content_block_stop", map[string]any{
				"type":  "content_block_stop",
				"index": index,
			}),
		)
	}
	f.emitted = true
	return frames
}

// patchClaudeDeltaStopReason retargets the terminal stop reason of a streamed
// turn. `max_tokens` and `refusal` are left alone: the model was cut off or
// blocked, so claiming a dispatched call would misreport the turn.
func patchClaudeDeltaStopReason(raw map[string]any) {
	delta, ok := raw["delta"].(map[string]any)
	if !ok {
		return
	}
	if stopReasonIsReplaceable(delta["stop_reason"]) {
		delta["stop_reason"] = "tool_use"
	}
}

func stopReasonIsReplaceable(value any) bool {
	switch reason, _ := value.(string); reason {
	case "", "end_turn", "stop_sequence":
		return true
	}
	return false
}

func claudeFrame(event string, body map[string]any) MiniMaxClaudeFrame {
	data, err := json.Marshal(body)
	if err != nil {
		// The caller drops an empty payload, so an unencodable synthesized
		// frame disappears rather than reaching the client malformed.
		return MiniMaxClaudeFrame{Event: event}
	}
	return MiniMaxClaudeFrame{Event: event, Data: data}
}

func claudeFrames(event string, data []byte) []MiniMaxClaudeFrame {
	return []MiniMaxClaudeFrame{{Event: event, Data: data}}
}

func eventTypeOf(raw map[string]any, fallback string) string {
	if eventType, _ := raw["type"].(string); eventType != "" {
		return eventType
	}
	return fallback
}
