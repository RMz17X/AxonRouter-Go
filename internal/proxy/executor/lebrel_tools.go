package executor

import (
	json "encoding/json/v2"
	"strings"

	"axonrouter/proxy/internal/lebrel"
)

// lebrelToolsFromBody reads declared tools from an OpenAI chat request.
func lebrelToolsFromBody(body []byte) []deepSeekToolSpec {
	var payload struct {
		Tools []deepSeekToolSpec `json:"tools"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil
	}
	tools := payload.Tools[:0]
	for _, tool := range payload.Tools {
		if tool.Function.Name != "" {
			tools = append(tools, tool)
		}
	}
	return tools
}

// lebrelInjectTools prepends the tool convention to the conversation.
// Lebrel's web protocol has no tools parameter; without this the model
// answers in its native DSML and the client sees markup, not a call.
func lebrelInjectTools(messages []lebrel.Message, tools []deepSeekToolSpec) []lebrel.Message {
	if len(tools) == 0 {
		return messages
	}
	return append([]lebrel.Message{{Role: "user", Content: deepSeekRenderTools(tools)}}, messages...)
}

// lebrelToolCalls recovers tool calls from the model's answer and returns
// the prose with every DSML block stripped. Raw DSML never reaches clients.
func lebrelToolCalls(text string, tools []deepSeekToolSpec) (string, []map[string]any) {
	if len(tools) == 0 {
		if deepSeekHasDSML(text) {
			return strings.TrimSpace(deepSeekStripDSML(text)), nil
		}
		return text, nil
	}
	// Both dialects: DSML invokes and the JSON-object convention the tool
	// prompt teaches. The live model uses the JSON form.
	calls := deepSeekExtractToolCalls(text, tools)
	prose := text
	if deepSeekHasDSML(prose) {
		prose = deepSeekStripDSML(prose)
	}
	for _, call := range calls {
		if call.Raw != "" {
			prose = strings.Replace(prose, call.Raw, "", 1)
		}
	}
	prose = strings.TrimSpace(prose)
	if len(calls) == 0 {
		return prose, nil
	}
	out := make([]map[string]any, 0, len(calls))
	for i, call := range calls {
		out = append(out, map[string]any{
			"index": i,
			"id":    "call_" + lebrelRandomID(),
			"type":  "function",
			"function": map[string]any{
				"name":      call.Name,
				"arguments": call.Arguments,
			},
		})
	}
	return prose, out
}
