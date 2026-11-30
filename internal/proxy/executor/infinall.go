package executor

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"axonrouter/proxy/internal/log"
	"axonrouter/proxy/internal/proxy"

	"github.com/google/uuid"
)

const (
	infinallDefaultBaseURL = "https://api.infinall.ai/api/v1"
	infinallDefaultUA      = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36"
	infinallChatTimeout    = 90 * time.Second
	infinallStreamTimeout  = 900 * time.Second
)

var infinallDefaultClient = &http.Client{
	Transport: &http.Transport{
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     90 * time.Second,
	},
}

type infinallCred struct {
	refreshToken   string
	accessToken    string
	tokenExpiresAt int64
	userAgent      string
}

type infinallMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type infinallRequestEnvelope struct {
	Model      string           `json:"model"`
	Messages   []infinallRawMsg `json:"messages"`
	Tools      []deepSeekToolSpec `json:"tools"`
	ToolChoice jsontext.Value   `json:"tool_choice"`
}

type infinallRawMsg struct {
	Role       string         `json:"role"`
	Content    jsontext.Value `json:"content"`
	ToolCalls  jsontext.Value `json:"tool_calls"`
	ToolCallID string         `json:"tool_call_id"`
	Name       string         `json:"name"`
}

// InfinallRefreshTokenFromPaste extracts a refresh_token from a bare token,
// a Cookie header / refresh_token=... pair, or a credential.json payload
// (including {"cookies":{"refresh_token":"..."}}).
func InfinallRefreshTokenFromPaste(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "{") {
		var obj map[string]any
		if err := json.Unmarshal([]byte(trimmed), &obj); err == nil {
			if cookies, ok := obj["cookies"].(map[string]any); ok {
				if v, _ := cookies["refresh_token"].(string); strings.TrimSpace(v) != "" {
					return strings.TrimSpace(v)
				}
			}
			if arr, ok := obj["cookies"].([]any); ok {
				for _, item := range arr {
					if m, ok := item.(map[string]any); ok && m["name"] == "refresh_token" {
						if v, _ := m["value"].(string); strings.TrimSpace(v) != "" {
							return strings.TrimSpace(v)
						}
					}
				}
			}
			for _, key := range []string{"refreshToken", "refresh_token"} {
				if v, _ := obj[key].(string); strings.TrimSpace(v) != "" {
					return strings.TrimSpace(v)
				}
			}
		}
	}
	for _, part := range strings.Split(trimmed, ";") {
		part = strings.TrimSpace(part)
		for _, name := range []string{"refresh_token=", "refreshToken="} {
			if value, ok := strings.CutPrefix(part, name); ok {
				return strings.TrimSpace(value)
			}
		}
	}
	if !strings.Contains(trimmed, "=") && !strings.Contains(trimmed, ";") {
		return trimmed
	}
	return ""
}

func infinallResolveCred(req *Request) (infinallCred, error) {
	cred := infinallCred{userAgent: infinallDefaultUA}
	if v, _ := req.ConnData["userAgent"].(string); strings.TrimSpace(v) != "" {
		cred.userAgent = strings.TrimSpace(v)
	}
	if v, _ := req.ConnData["accessToken"].(string); strings.TrimSpace(v) != "" {
		cred.accessToken = strings.TrimSpace(v)
	}
	switch exp := req.ConnData["tokenExpiresAt"].(type) {
	case float64:
		cred.tokenExpiresAt = int64(exp)
	case int64:
		cred.tokenExpiresAt = exp
	}

	cred.refreshToken = InfinallRefreshTokenFromPaste(req.APIKey)
	if cred.refreshToken == "" {
		if v, _ := req.ConnData["refreshToken"].(string); strings.TrimSpace(v) != "" {
			cred.refreshToken = strings.TrimSpace(v)
		}
	}
	if cred.refreshToken == "" {
		return cred, proxy.UpstreamFailure(http.StatusBadRequest,
			"infinall needs a refresh_token — paste the refresh_token cookie from app.infinall.ai or credential.json")
	}
	return cred, nil
}

func infinallExtractText(raw jsontext.Value) string {
	if len(raw) == 0 {
		return ""
	}
	var asString string
	if err := json.Unmarshal(raw, &asString); err == nil {
		return asString
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err == nil {
		var b strings.Builder
		for _, p := range parts {
			if (p.Type == "text" || p.Type == "input_text") && p.Text != "" {
				if b.Len() > 0 {
					b.WriteByte('\n')
				}
				b.WriteString(p.Text)
			}
		}
		return b.String()
	}
	var strParts []string
	if err := json.Unmarshal(raw, &strParts); err == nil {
		return strings.Join(strParts, "\n")
	}
	return ""
}

func infinallSplitMessages(rawMessages []infinallRawMsg, toolPrompt string) (message string, history []infinallMessage, userSeq int, title string, ok bool) {
	var systemParts []string
	if toolPrompt != "" {
		systemParts = append(systemParts, toolPrompt)
	}
	toolNames := make(map[string]string)
	convo := make([]infinallMessage, 0, len(rawMessages))

	for _, m := range rawMessages {
		text := infinallExtractText(m.Content)
		switch m.Role {
		case "system", "developer":
			if strings.TrimSpace(text) != "" {
				systemParts = append(systemParts, text)
			}
		case "assistant":
			if len(m.ToolCalls) > 0 {
				deepSeekCollectToolNames(m.ToolCalls, toolNames)
				rendered := deepSeekRenderToolCalls(m.ToolCalls)
				if rendered != "" {
					if strings.TrimSpace(text) != "" {
						text = text + "\n" + rendered
					} else {
						text = rendered
					}
				}
			}
			convo = append(convo, infinallMessage{Role: "assistant", Content: text})
		case "user":
			convo = append(convo, infinallMessage{Role: "user", Content: text})
		case "tool":
			if strings.TrimSpace(text) == "" {
				continue
			}
			label := m.Name
			if label == "" && m.ToolCallID != "" {
				label = toolNames[m.ToolCallID]
			}
			if label != "" {
				text = fmt.Sprintf("[Tool result for %s]:\n%s", label, text)
			} else {
				text = "[Tool result]:\n" + text
			}
			convo = append(convo, infinallMessage{Role: "user", Content: text})
		}
	}

	lastUser := -1
	for i, m := range convo {
		if m.Role == "user" {
			lastUser = i
		}
	}
	if lastUser < 0 {
		return "", nil, 0, "", false
	}

	message = convo[lastUser].Content
	history = make([]infinallMessage, 0, len(convo)-1)
	history = append(history, convo[:lastUser]...)
	history = append(history, convo[lastUser+1:]...)

	if len(systemParts) > 0 {
		preamble := strings.Join(systemParts, "\n\n")
		folded := false
		for i := range history {
			if history[i].Role == "user" {
				history[i].Content = preamble + "\n\n" + history[i].Content
				folded = true
				break
			}
		}
		if !folded {
			message = preamble + "\n\n" + message
		}
	}

	titleSrc := message
	for _, m := range convo {
		if m.Role == "user" {
			titleSrc = m.Content
			break
		}
	}
	for _, m := range history {
		if m.Role == "user" {
			userSeq++
		}
	}
	title = infinallTruncateRunes(titleSrc, 60)
	return message, history, userSeq, title, true
}

func infinallTruncateRunes(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	n := 0
	for i := range s {
		if n == maxRunes {
			return s[:i]
		}
		n++
	}
	return s
}

func infinallBaseURL(req *Request) string {
	if req.Config != nil && strings.TrimSpace(req.Config.BaseURL) != "" {
		return strings.TrimRight(strings.TrimSpace(req.Config.BaseURL), "/")
	}
	return infinallDefaultBaseURL
}

func infinallHTTPClient(req *Request) *http.Client {
	if req.Client != nil {
		return req.Client
	}
	return infinallDefaultClient
}

// ForwardInfinall executes a chat completion against Infinall Chat (app.infinall.ai).
func ForwardInfinall(w http.ResponseWriter, req *Request) error {
	cred, err := infinallResolveCred(req)
	if err != nil {
		return err
	}

	var env infinallRequestEnvelope
	if err := json.Unmarshal(req.Body, &env); err != nil {
		return proxy.UpstreamFailure(http.StatusBadRequest, "infinall: request body is not a JSON object")
	}
	if len(env.Messages) == 0 {
		return proxy.UpstreamFailure(http.StatusBadRequest, "infinall: missing or empty messages array")
	}

	var activeTools []deepSeekToolSpec
	toolPrompt := ""
	if len(env.Tools) > 0 && geminiWebToolChoice(env.ToolChoice) != geminiWebToolChoiceNone {
		activeTools = env.Tools
		toolPrompt = geminiWebRenderTools(activeTools, env.ToolChoice)
	}

	message, history, userSeq, title, ok := infinallSplitMessages(env.Messages, toolPrompt)
	if !ok {
		return proxy.UpstreamFailure(http.StatusBadRequest, "infinall: no user message")
	}

	model := req.ModelName
	if model == "" {
		model = env.Model
	}
	if model == "" {
		model = "claude-opus-5-5"
	}

	baseURL := infinallBaseURL(req)
	client := infinallHTTPClient(req)

	log.Info("infinall", "query", "model", model, "stream", req.IsStream, "history_len", len(history), "tools", len(activeTools))

	streamCtx, cancel := context.WithTimeout(req.Ctx, infinallStreamTimeout)
	defer cancel()

	evResp, err := infinallDoChat(streamCtx, client, baseURL, req, cred, model, message, history, userSeq, title)
	if err != nil {
		return err
	}
	defer func() { _ = evResp.Body.Close() }()

	responseID := "chatcmpl-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:24]
	if len(activeTools) > 0 {
		return infinallToolTurnToClient(w, req, evResp.Body, model, responseID, activeTools)
	}
	if req.IsStream {
		return infinallStreamToClient(w, req, evResp.Body, model, responseID)
	}
	return infinallCollectToClient(w, req, evResp.Body, model, responseID)
}
