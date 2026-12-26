package executor

import (
	"bytes"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"net/http"
)

// ForwardFreePi shapes outgoing requests for free-pi's OpenAI-completions lane:
// free-pi-cli sets compat.supportsDeveloperRole = false, so any message with
// role "developer" is rewritten to "system" before forwarding via ForwardOpenAI.
// Keeping this in a dedicated executor keeps provider-specific quirks strictly
// out of the generic OpenAI forwarder.
func ForwardFreePi(w http.ResponseWriter, req *Request) error {
	if req != nil && len(req.Body) > 0 {
		rewritten := rewriteDeveloperRoleToSystem(req.Body)
		if len(rewritten) != len(req.Body) || !bytes.Equal(rewritten, req.Body) {
			clone := *req
			clone.Body = rewritten
			req = &clone
		}
	}
	return ForwardOpenAI(w, req)
}

// rewriteDeveloperRoleToSystem rewrites messages[].role == "developer" to
// "system" using jsontext.Value so untouched fields stay verbatim. Fast-paths
// when `"developer"` bytes are absent so ordinary requests avoid JSON decoding.
func rewriteDeveloperRoleToSystem(body []byte) []byte {
	if !bytes.Contains(body, []byte(`"developer"`)) {
		return body
	}
	var root map[string]jsontext.Value
	if err := json.Unmarshal(body, &root); err != nil {
		return body
	}
	rawMsgs, ok := root["messages"]
	if !ok || len(rawMsgs) == 0 {
		return body
	}
	var msgs []map[string]jsontext.Value
	if err := json.Unmarshal(rawMsgs, &msgs); err != nil || len(msgs) == 0 {
		return body
	}
	changed := false
	for _, msg := range msgs {
		rawRole, ok := msg["role"]
		if !ok {
			continue
		}
		var role string
		if err := json.Unmarshal(rawRole, &role); err != nil || role != "developer" {
			continue
		}
		msg["role"] = jsontext.Value(`"system"`)
		changed = true
	}
	if !changed {
		return body
	}
	encodedMsgs, err := json.Marshal(msgs)
	if err != nil {
		return body
	}
	root["messages"] = encodedMsgs
	out, err := json.Marshal(root)
	if err != nil {
		return body
	}
	return out
}
