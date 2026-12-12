package executor

import (
	"encoding/json/jsontext"
	"strings"
	"testing"

	json "encoding/json/v2"

	"axonrouter/proxy/internal/lebrel"
)

// The two lanes that carry tool calls as prompt text must speak the SAME
// spelling.
//
// A model that learned one reading cannot read the other, and the two lanes
// are independent: a drift between them would be invisible, because each
// lane's own tests would still pass and only a model reading the other
// lane's transcript would notice.
//
// This test sits in the executor package because it is the only place both
// lanes are visible: the lebrel package cannot import the executor, and the
// executor imports the lebrel one.
func TestTheToolResultLanesSpeakTheSameSpelling(t *testing.T) {
	// The conversation an agent client sends after it ran the tool.
	body := `[
		{"role":"user","content":"read it"},
		{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function",
		  "function":{"name":"read","arguments":"{\"path\":\"a\"}"}}]},
		{"role":"tool","tool_call_id":"call_1","name":"read","content":"32C"}
	]`

	// The lebrel lane's rendering.
	var raw []jsontext.Value
	if err := json.Unmarshal([]byte(body), &raw); err != nil {
		t.Fatalf("decode the messages: %v", err)
	}
	lebrelMessages := lebrel.NormalizeOpenAIMessages(raw)

	// The deepseek-web lane's rendering.
	var envelope deepSeekRequestEnvelope
	if err := json.Unmarshal([]byte(`{"messages":`+body+`}`), &envelope); err != nil {
		t.Fatalf("decode the envelope: %v", err)
	}
	webPrompt := deepSeekMessagesToPrompt(envelope.Messages, 0, false)

	// The call line is the same on both lanes.
	call := `[called read with {"path":"a"}]`
	if !strings.Contains(webPrompt, call) {
		t.Errorf("the deepseek-web lane does not render the call line:\n%s", webPrompt)
	}
	lebrelPrompt := lebrelPromptText(lebrelMessages)
	if !strings.Contains(lebrelPrompt, call) {
		t.Errorf("the lebrel lane does not render the call line:\n%s", lebrelPrompt)
	}

	// The result line is the same on both lanes.
	result := "Tool result (read) 32C"
	if !strings.Contains(webPrompt, result) {
		t.Errorf("the deepseek-web lane does not render the result line:\n%s", webPrompt)
	}
	if !strings.Contains(lebrelPrompt, result) {
		t.Errorf("the lebrel lane does not render the result line:\n%s", lebrelPrompt)
	}
}

// The tool prompt the lanes teach with names the two lines they render.
//
// A model is told what the transcript looks like and then reads it back, so
// the instruction and the rendering have to be the same convention.
func TestTheToolPromptNamesTheLinesTheLanesRender(t *testing.T) {
	prompt := deepSeekRenderTools([]deepSeekToolSpec{func() deepSeekToolSpec {
		var spec deepSeekToolSpec
		spec.Function.Name = "read"
		return spec
	}()})

	for _, want := range []string{`"[called <name> with <arguments>]"`, `"Tool result"`} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the tool prompt does not name %s:\n%s", want, prompt)
		}
	}
}

// lebrelPromptText renders the lebrel lane's messages as the text the
// upstream receives.
func lebrelPromptText(messages []lebrel.Message) string {
	parts := make([]string, 0, len(messages))
	for _, message := range messages {
		parts = append(parts, message.Content)
	}
	return strings.Join(parts, "\n\n")
}
