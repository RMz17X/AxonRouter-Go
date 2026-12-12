package lebrel

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"strings"
)

// SystemPrefix marks a folded system message.
//
// The upstream answers 400 on a `system` role, so the system instruction is
// folded into the user turn that follows it. The marker says so in the
// text: the instruction reaches the model as the user's own words, and
// without a marker the model would treat it as the user's request.
const SystemPrefix = "System instructions:\n"

// NormalizeMessages maps an OpenAI message list onto what the upstream
// accepts.
//
// The rules, transcribed from the bridge:
//
//   - a `system` message is folded into the following user turn, prefixed
//     with the marker; several system messages join into one block;
//   - an `assistant` message becomes a `user` message — the upstream's free
//     endpoint has no assistant role to replay into;
//   - a role the upstream does not know becomes `user`;
//   - multi-part content is flattened to its text parts;
//   - a trailing system message with no user turn after it is kept as a
//     user turn, so the instruction is not silently dropped.
//
// The order is preserved: system first, then the user turn it belongs to.
func NormalizeMessages(messages []Message) []Message {
	out := make([]Message, 0, len(messages))
	var pendingSystem []string
	for _, message := range messages {
		role := strings.ToLower(strings.TrimSpace(message.Role))
		content := message.Content
		if role == "system" {
			if content != "" {
				pendingSystem = append(pendingSystem, content)
			}
			continue
		}
		if role != "user" && role != "assistant" {
			role = "user"
		}
		if role == "assistant" {
			role = "user"
		}
		if len(pendingSystem) > 0 {
			content = SystemPrefix + strings.Join(pendingSystem, "\n\n") + "\n\n" + content
			pendingSystem = nil
		}
		out = append(out, Message{Role: role, Content: content})
	}
	if len(pendingSystem) > 0 {
		out = append(out, Message{Role: "user", Content: SystemPrefix + strings.Join(pendingSystem, "\n\n")})
	}
	return out
}

// NormalizeOpenAIMessages maps the raw OpenAI message array onto the
// upstream's messages.
//
// The content of a message may be a string or an array of content parts;
// the array's text parts are joined with newlines. Anything that is neither
// is read as an empty string.
//
// The roles are folded by NormalizeMessages afterwards, because the upstream
// answers 400 on a `system` role and has no assistant role to replay into.
// Folding here rather than at the caller is what keeps the rule on the path
// that actually runs: a helper that no request reaches is not a rule.
func NormalizeOpenAIMessages(raw []jsontext.Value) []Message {
	out := make([]Message, 0, len(raw))
	for _, item := range raw {
		var msg struct {
			Role    string         `json:"role"`
			Content jsontext.Value `json:"content"`
		}
		if err := json.Unmarshal(item, &msg); err != nil {
			continue
		}
		out = append(out, Message{Role: msg.Role, Content: flattenContent(msg.Content)})
	}
	return NormalizeMessages(out)
}

// flattenContent renders a message's content as text.
//
// A string is itself; an array of parts contributes the text of its text
// parts, joined with newlines; anything else is empty.
func flattenContent(value jsontext.Value) string {
	if len(value) == 0 {
		return ""
	}
	var asString string
	if err := json.Unmarshal(value, &asString); err == nil {
		return asString
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(value, &parts); err != nil {
		return ""
	}
	lines := make([]string, 0, len(parts))
	for _, part := range parts {
		switch part.Type {
		case "", "text", "input_text":
			if part.Text != "" {
				lines = append(lines, part.Text)
			}
		}
	}
	return strings.Join(lines, "\n")
}

// MaxTokensFromBody reads the output budget out of a chat request body.
//
// The upstream's ceiling is 4096 tokens, and the default is 256 — the
// bridge's default, which keeps a turn's cost bounded on a free allowance.
func MaxTokensFromBody(body []byte) int {
	var payload struct {
		MaxTokens           *int `json:"max_tokens"`
		MaxCompletionTokens *int `json:"max_completion_tokens"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return DefaultMaxTokens
	}
	value := 0
	if payload.MaxTokens != nil {
		value = *payload.MaxTokens
	}
	if value <= 0 && payload.MaxCompletionTokens != nil {
		value = *payload.MaxCompletionTokens
	}
	if value <= 0 {
		return DefaultMaxTokens
	}
	if value > MaxTokensLimit {
		return MaxTokensLimit
	}
	return value
}

// ModelFromBody reads the model out of a chat request body, and normalizes
// it onto the upstream's own id.
//
// The upstream serves the free models under their full `lebrel/…` id, so a
// bare model name is prefixed and a prefixed one is left alone.
func ModelFromBody(body []byte) (string, error) {
	var payload struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", fmt.Errorf("lebrel: decode the chat request: %w", err)
	}
	model := strings.TrimSpace(payload.Model)
	if model == "" {
		return "", fmt.Errorf("lebrel: the chat request carries no model")
	}
	return NormalizeModel(model), nil
}

// NormalizeModel puts a model id into the upstream's own form.
//
// The upstream serves the free models under their full `lebrel/…` id, so a
// bare model name is prefixed and a prefixed one is left alone. A legacy id
// that arrived already doubled (lebrel/lebrel/…) is collapsed to one prefix:
// the second level was a composition bug on our side, not an upstream id.
func NormalizeModel(model string) string {
	trimmed := strings.TrimSpace(model)
	if trimmed == "" {
		return ""
	}
	for {
		rest, ok := strings.CutPrefix(trimmed, ModelPrefix)
		if !ok || rest == "" {
			break
		}
		trimmed = rest
	}
	return ModelPrefix + trimmed
}
