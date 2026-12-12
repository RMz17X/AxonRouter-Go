package lebrel

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"strings"

	"axonrouter/proxy/internal/toolconv"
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
//
// A message whose content is EMPTY is dropped. The upstream refuses the whole
// request with HTTP 400 `agent_request_failed` when one message carries no
// text — measured live against lebrel.ai on 2026-12-13, an empty user turn
// fails the request whatever else it carries, and a whitespace-only turn
// fails it too. So an empty turn is a turn that cannot be sent, and a
// conversation that carries one is better off without it than refused whole.
//
// This is not a rare shape: an assistant turn whose content is null and whose
// tool call was folded elsewhere is exactly an empty turn, and a client that
// replays such a turn without the call would lose the whole conversation to
// a refusal the client cannot see the cause of.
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
		if strings.TrimSpace(content) == "" {
			continue
		}
		out = append(out, Message{Role: role, Content: content})
	}
	if len(pendingSystem) > 0 {
		out = append(out, Message{Role: "user", Content: SystemPrefix + strings.Join(pendingSystem, "\n\n")})
	}
	return out
}

// NormalizeOpenAIHistory maps an OpenAI request body onto the upstream's
// messages.
//
// The body is read in whichever dialect the client spoke: `messages` for a
// Chat Completions client, `input` for a Responses client. The gateway's own
// /v1/responses entry converts a Responses request into the Chat shape
// before it reaches this lane, so a Responses client is normally served —
// but the lane does not lean on that. A body that carries `input` and
// reaches this lane unconverted reads as an empty conversation, and the
// client is told the request carries no message.
//
// The dialect is chosen by what the body carries, not guessed.
func NormalizeOpenAIHistory(body []byte) []Message {
	return NormalizeOpenAIMessages(historyItems(body))
}

// historyItems reads the conversation out of an OpenAI request body.
//
// A Chat Completions body carries `messages`; a Responses body carries
// `input`, which is either an item array or a bare string.
func historyItems(body []byte) []jsontext.Value {
	var payload struct {
		Messages []jsontext.Value `json:"messages"`
		Input    jsontext.Value   `json:"input"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil
	}
	if len(payload.Messages) > 0 {
		return payload.Messages
	}
	if len(payload.Input) == 0 {
		return nil
	}
	var asString string
	if err := json.Unmarshal(payload.Input, &asString); err == nil {
		// A Responses body whose input is a bare string is one user turn.
		item, err := json.Marshal(map[string]any{"role": "user", "content": asString})
		if err != nil {
			return nil
		}
		return []jsontext.Value{item}
	}
	var items []jsontext.Value
	if err := json.Unmarshal(payload.Input, &items); err != nil {
		return nil
	}
	return items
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
//
// The tool history is folded here too, and this is the part that decides
// whether an agent session survives its second turn. The upstream has no
// tools parameter and no tool role: a tool call and its result can only
// travel as PROMPT TEXT. The call is rendered as "[called <name> with
// <arguments>]" and the result as "Tool result (<name>) <text>", the same
// convention the deepseek-web lane teaches — the two lanes share one
// spelling, so one prompt builder renders both (see internal/toolconv).
//
// Without that folding the assistant turn arrives as an EMPTY user message
// (its content is null and the upstream never saw the call), and the upstream
// answers HTTP 400 `agent_request_failed` for an empty message. That refusal
// is the whole of the multi-turn failure: the first turn works, the turn
// that carries the tool result does not, and the client's session ends there.
func NormalizeOpenAIMessages(raw []jsontext.Value) []Message {
	out := make([]Message, 0, len(raw))
	// The names of the tools the model called, keyed by call id, so a
	// result can be labelled with the tool that produced it even when the
	// client sent no `name` on the tool turn.
	callNames := map[string]string{}
	for _, item := range raw {
		var msg struct {
			Role       string         `json:"role"`
			Type       string         `json:"type"`
			Content    jsontext.Value `json:"content"`
			ToolCalls  jsontext.Value `json:"tool_calls"`
			ToolCallID string         `json:"tool_call_id"`
			CallID     string         `json:"call_id"`
			Name       string         `json:"name"`
			Arguments  string         `json:"arguments"`
			Output     jsontext.Value `json:"output"`
		}
		if err := json.Unmarshal(item, &msg); err != nil {
			continue
		}
		// The Responses dialect: a call and a result are ITEMS, not turns
		// with a role. They carry the same meaning as the Chat shape's
		// assistant tool_calls and tool turn, so they are rendered the same
		// way.
		switch msg.Type {
		case "function_call":
			name := strings.TrimPrefix(strings.TrimSpace(msg.Name), "functions.")
			if msg.CallID != "" && name != "" {
				callNames[msg.CallID] = name
			}
			out = append(out, Message{Role: "assistant", Content: toolconv.RenderCall(name, msg.Arguments)})
			continue
		case "function_call_output":
			name := callNames[msg.CallID]
			out = append(out, Message{Role: "tool", Content: toolconv.RenderResult(name, flattenToolOutput(msg.Output))})
			continue
		}
		role := strings.ToLower(strings.TrimSpace(msg.Role))
		switch role {
		case "assistant":
			// The turn that made the call: its call is rendered as text,
			// and the prose the model wrote around it is kept.
			rendered := toolconv.RenderCalls(readToolCalls(msg.ToolCalls, callNames))
			content := flattenContent(msg.Content)
			if rendered == "" {
				out = append(out, Message{Role: msg.Role, Content: content})
				continue
			}
			if content != "" {
				content = content + "\n" + rendered
			} else {
				content = rendered
			}
			out = append(out, Message{Role: msg.Role, Content: content})
		case "tool":
			// The turn that carries the result. The name is the one the
			// model itself chose, so the result is labelled with the tool
			// that produced it.
			name := msg.Name
			if resolved, ok := callNames[msg.ToolCallID]; ok && resolved != "" {
				name = resolved
			}
			out = append(out, Message{Role: msg.Role, Content: toolconv.RenderResult(name, flattenContent(msg.Content))})
		default:
			out = append(out, Message{Role: msg.Role, Content: flattenContent(msg.Content)})
		}
	}
	return NormalizeMessages(out)
}

// readToolCalls reads an assistant turn's tool_calls.
//
// The names are recorded on the way: a tool result refers back to its call
// by id, and the call is the only place the tool's name appears.
func readToolCalls(raw jsontext.Value, names map[string]string) []toolconv.Call {
	if len(raw) == 0 {
		return nil
	}
	var calls []struct {
		ID       string `json:"id"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	}
	if err := json.Unmarshal(raw, &calls); err != nil {
		return nil
	}
	out := make([]toolconv.Call, 0, len(calls))
	for _, call := range calls {
		if call.Function.Name == "" {
			continue
		}
		if call.ID != "" {
			names[call.ID] = call.Function.Name
		}
		out = append(out, toolconv.Call{
			ID:        call.ID,
			Name:      call.Function.Name,
			Arguments: call.Function.Arguments,
		})
	}
	return out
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

// flattenToolOutput renders a tool result's output as text.
//
// A tool's output is not a message: it is whatever the tool wrote, which is
// often a JSON object rather than prose. An object is kept as its JSON text
// rather than dropped — a result the model cannot read is a result the model
// will guess at.
func flattenToolOutput(value jsontext.Value) string {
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
	if err := json.Unmarshal(value, &parts); err == nil {
		lines := make([]string, 0, len(parts))
		for _, part := range parts {
			switch part.Type {
			case "", "text", "input_text":
				if part.Text != "" {
					lines = append(lines, part.Text)
				}
			}
		}
		if len(lines) > 0 {
			return strings.Join(lines, "\n")
		}
	}
	return strings.TrimSpace(string(value))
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
