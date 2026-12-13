package executor

import (
	json "encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"time"

	"axonrouter/proxy/internal/proxy"

	"axonrouter/proxy/internal/lebrel"
)

// ForwardLebrel serves the lebrel provider.
//
// The provider has two shapes and the connection decides which one runs:
//
//   - NATIVE: the connection holds session accounts, and the gateway speaks
//     lebrel.ai's encrypted web protocol itself. This is the lane the
//     bridge used to serve.
//   - BRIDGE: the connection holds a bridge URL, and the plain OpenAI
//     forwarder serves it — exactly as before this lane existed.
//
// The native lane answers in the OpenAI chat-completions shape, because
// that is the contract the provider already had: the bridge spoke
// OpenAI-compatible HTTP, so a client of the native lane sees the same
// answer it saw from the bridge.
func ForwardLebrel(w http.ResponseWriter, req *Request) error {
	if req == nil {
		return fmt.Errorf("lebrel: no request")
	}
	if !NativeLebrelEnabled(req.ConnData) {
		// The bridge lane: the plain OpenAI forwarder, unchanged.
		return ForwardOpenAI(w, req)
	}
	return forwardLebrelNative(w, req)
}

// forwardLebrelNative runs one turn against lebrel.ai and writes the
// OpenAI-shaped answer.
func forwardLebrelNative(w http.ResponseWriter, req *Request) error {
	accounts, err := LebrelAccountsFromConnData(req.ConnData)
	if err != nil {
		return fmt.Errorf("lebrel: read the connection's account pool: %w", err)
	}
	if len(accounts) == 0 {
		return &proxy.UpstreamError{
			StatusCode: http.StatusServiceUnavailable,
			Body:       []byte(`{"error":{"code":"lebrel_no_accounts","message":"the lebrel connection carries no session account"}}`),
		}
	}
	model, err := lebrel.ModelFromBody(req.Body)
	if err != nil {
		return &proxy.UpstreamError{
			StatusCode: http.StatusBadRequest,
			Body:       []byte(`{"error":{"code":"missing_model","message":"the chat request carries no model"}}`),
		}
	}
	// The history is folded here, at the edge of the wire, because the
	// folding is a rule about what the UPSTREAM accepts: it has no field for
	// a tool call or a tool result, and it refuses an empty turn outright.
	// A caller that forgot the rule would send a request the upstream
	// answers with `agent_request_failed`.
	//
	// The body is read in whichever dialect the client spoke, so a
	// Responses body that reaches this lane unconverted is still read.
	messages := lebrel.NormalizeOpenAIHistory(req.Body)
	if len(messages) == 0 {
		return &proxy.UpstreamError{
			StatusCode: http.StatusBadRequest,
			Body:       []byte(`{"error":{"code":"missing_messages","message":"the chat request carries no message"}}`),
		}
	}
	maxTokens := lebrel.MaxTokensFromBody(req.Body)
	tools := lebrelToolsFromBody(req.Body)
	messages = lebrelInjectTools(messages, tools)

	pool := lebrelPoolFor(req.ConnectionID, accounts)
	chat, err := lebrelRunWithRepromptAllowed(req.Ctx, func(turnMessages []lebrel.Message) (*lebrelNativeChat, error) {
		return lebrelNativeRun(req.Ctx, req.Client, req, pool, accounts, turnMessages, model, maxTokens)
	}, messages, tools, lebrelRepromptConfig{
		allowsCall: toolChoiceAllowsCall(req.Body),
		provider:   req.Provider,
		model:      model,
	})
	if err != nil {
		return lebrelUpstreamError(err)
	}
	if req.ResponseBuf != nil {
		req.ResponseBuf.Write([]byte(chat.text))
	}
	if req.IsStream {
		return writeLebrelStream(w, req, chat, model, tools)
	}
	return writeLebrelJSON(w, req, chat, model, tools)
}

// lebrelUpstreamError maps a native failure onto the status the client
// should see.
//
// The vocabulary is the bridge's, so a client's handling does not change
// when the provider stops using a bridge:
//
//   - a model the upstream does not carry is a 404;
//   - a pool that is out of turns is a 502, because the reset is at 00:00
//     UTC and a minute would be a lie;
//   - a session that expired and could not be renewed is a 401.
func lebrelUpstreamError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, lebrel.ErrModelNotAllowed):
		return &proxy.UpstreamError{
			StatusCode: http.StatusNotFound,
			Body:       []byte(`{"error":{"code":"model_not_allowed","message":"the free endpoint does not serve this model"}}`),
		}
	case errors.Is(err, lebrel.ErrAccountExhausted):
		return &proxy.UpstreamError{
			StatusCode: http.StatusBadGateway,
			Body:       []byte(`{"error":{"code":"all_accounts_exhausted","message":"all lebrel accounts are exhausted; the free allowance resets at 00:00 UTC"}}`),
		}
	case errors.Is(err, lebrel.ErrRequestRejected):
		// The upstream refused the REQUEST — it is not the model, not the
		// account and not the credential, so the answer says so and names
		// the upstream's own code. The bare 400 the upstream answered with
		// carried a code the client could not act on and no explanation.
		return &proxy.UpstreamError{
			StatusCode: http.StatusBadRequest,
			Body:       []byte(`{"error":{"code":"agent_request_failed","message":"the upstream refused the request; the conversation shape is not one it accepts"}}`),
		}
	}
	var upstream *lebrel.UpstreamError
	if errors.As(err, &upstream) {
		// The upstream's own text is bounded: it is upstream-controlled
		// content that ends up in the client's response, and an unbounded
		// string is not something a client should have to parse.
		body := fmt.Sprintf(`{"error":{"code":%q,"message":%q}}`, upstream.Code, lebrelTruncate(upstream.Message, 160))
		return &proxy.UpstreamError{StatusCode: upstream.StatusCode, Body: []byte(body)}
	}
	return &proxy.UpstreamError{
		StatusCode: http.StatusBadGateway,
		Body:       []byte(fmt.Sprintf(`{"error":{"code":"lebrel_upstream_error","message":%q}}`, lebrelTruncate(err.Error(), 160))),
	}
}

// lebrelTruncate bounds a string to the given number of bytes.
func lebrelTruncate(text string, limit int) string {
	if limit <= 0 || len(text) <= limit {
		return text
	}
	return text[:limit]
}

// writeLebrelJSON writes the non-streamed answer.
//
// The shape is the bridge's: a chat.completion with one choice and zeroed
// usage counters, exactly what the bridge published.
func writeLebrelJSON(w http.ResponseWriter, req *Request, chat *lebrelNativeChat, model string, tools []deepSeekToolSpec) error {
	prose, calls := lebrelToolCalls(chat.text, tools)
	finish := "stop"
	if len(calls) > 0 {
		finish = "tool_calls"
	}
	payload := lebrelChatCompletion{
		ID:      "chatcmpl-" + lebrelRandomID(),
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   model,
		Choices: []lebrelChatChoice{{
			Index:        0,
			Message:      lebrelChatMsg{Role: "assistant", Content: prose, ToolCalls: calls},
			FinishReason: finish,
		}},
		Usage: map[string]int{"prompt_tokens": 0, "completion_tokens": 0, "total_tokens": 0},
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("lebrel: encode the answer: %w", err)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(encoded); err != nil {
		return fmt.Errorf("lebrel: write the answer: %w", err)
	}
	return nil
}
