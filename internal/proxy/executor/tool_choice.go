package executor

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"strings"
)

// The client's tool_choice, read off a chat request body.
//
// The native Lebrel lane has no tools parameter of its own: the tools travel
// as a prompt convention (lebrelInjectTools). So the lane has to answer one
// question the protocol used to answer for it — did the client want a tool
// call AT ALL? A client that declared tools with tool_choice "none" wanted
// the declarations ignored and no call made.
//
// The other lanes already draw that line. The gemini-web lane drops the
// declarations and recovers no call when the choice is "none"
// (geminiWebToolChoice), because a call the client refused is worse than no
// call: the client runs it anyway.
//
// The lebrel lane needs the same line for the RETRY. A retry pushes the
// model towards a call, so a lane that reprompts a "none" request spends a
// second turn of the account's twenty daily turns and then hands the client
// a call it explicitly did not ask for.
//
// Three spellings exist for the choice, and all of them are read:
//
//   - the plain string: "none", "auto", "required";
//   - the OpenAI object: {"type":"function","function":{"name":"x"}};
//   - the Responses spelling: {"type":"function","name":"x"}.
//
// Anything else is "auto". An unknown choice is not a reason to refuse the
// request, and it is not a reason to withhold a retry either.

// toolChoiceAllowsCall reports whether the client's tool_choice permits a
// tool call.
//
// Only "none" forbids one. "auto" lets the model decide, and "required" (or
// a named function) demands one — neither is a case where an unusable answer
// should be left alone.
func toolChoiceAllowsCall(body []byte) bool {
	var payload struct {
		ToolChoice jsontext.Value `json:"tool_choice"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		// A body the gateway cannot read is not a body that forbids a
		// call. The retry decides on the ANSWER, not on this.
		return true
	}
	return toolChoiceValueAllowsCall(payload.ToolChoice)
}

// toolChoiceValueAllowsCall reports whether a tool_choice VALUE permits a
// tool call.
func toolChoiceValueAllowsCall(choice jsontext.Value) bool {
	if len(choice) == 0 {
		return true
	}
	var asString string
	if err := json.Unmarshal(choice, &asString); err == nil {
		return !strings.EqualFold(strings.TrimSpace(asString), "none")
	}
	var asObject struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(choice, &asObject); err != nil {
		return true
	}
	return !strings.EqualFold(strings.TrimSpace(asObject.Type), "none")
}
