package executor

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	json "encoding/json/v2"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"axonrouter/proxy/internal/providers"
	"axonrouter/proxy/internal/proxy"
	"axonrouter/proxy/internal/translator"
)

// MiniMax Code (mcode) — the credits lane. Anthropic Messages on MiniMax's
// mavis gateway, reached with the OAuth bearer plus the per-request session
// headers the gateway expects. Port of upstream open-sse/executors/minimax-code.js
// (decolua/9router 85bc33ce).

// quotaWordRE matches a body that says the account ran out of credits rather
// than that its credential is bad.
//
// The word list is magpie's minimax plugin answer(); the CJK terms matter as
// much as the English ones, because MiniMax Code answers in the account's own
// language. A 402/403/400 that does NOT name the balance passes through untouched:
// that one is a real auth refusal and the on-401 refresh path should see it.
var quotaWordRE = regexp.MustCompile(`(?i)insufficient|balance|credit|quota|exhaust|limit|50110|余额|积分|额度|不足|用完|上限`)

// NormalizeQuotaResponse rewrites a credits refusal into the 429 the account
// loop understands.
//
// MiniMax Code reports credit exhaustion as 402/403/400 (e.g. {"error":"not enough credits","errorCode":50110})
// with a body that names the balance. The account loop treats 401/403 as refresh-and-retry and 429 as
// switch-to-the-next-account, so a credits refusal left at 400/402/403 would keep
// retrying a spent account instead of failing over — or, on 403, spend a
// single-use refresh token per request before finally failing.
//
// A 429 is already the right signal and passes through unchanged.
func NormalizeQuotaResponse(status int, body []byte) (int, []byte) {
	if status != http.StatusPaymentRequired && status != http.StatusForbidden && status != http.StatusBadRequest {
		return status, body
	}
	if !quotaRefusalBody(body) || !quotaWordRE.Match(body) {
		return status, body
	}
	return http.StatusTooManyRequests, quotaRateLimitBody(body)
}

// quotaRefusalBody reports whether body can be the account's own refusal wording.
//
// The word list is matched against raw text as well as JSON, because MiniMax
// answers in the account's own language and a CJK message may arrive bare. An
// error *page* is the one shape that must not be read this way: a WAF or gateway
// block page carries prose the word list matches by accident ("rate limit
// exceeded"), and treating it as a credits refusal locks a healthy account for
// the whole quota cooldown.
func quotaRefusalBody(body []byte) bool {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return false
	}
	return trimmed[0] != '<'
}

// quotaRateLimitBody renders the normalized 429 body: the upstream message
// preserved inside the rate_limit_error envelope the account loop reads.
func quotaRateLimitBody(body []byte) []byte {
	msg := boundQuotaMessage(strings.TrimSpace(string(body)))
	if parsed := quotaMessage(body); parsed != "" {
		msg = boundQuotaMessage(parsed)
	}
	out, err := json.Marshal(map[string]any{
		"type":  "error",
		"error": map[string]any{"type": "rate_limit_error", "message": "usage limit reached: " + msg},
	})
	if err != nil {
		return []byte(`{"type":"error","error":{"type":"rate_limit_error","message":"usage limit reached"}}`)
	}
	return out
}

// maxQuotaRefusalMessageRunes bounds the provider wording carried into a
// classified refusal. The message is written to the client and to the fallback
// log line, and a refusal that arrives with a body attached to it must not turn
// into a response nobody can read. A rune cut is safe for the CJK wording this
// lane actually receives; json.Marshal would replace a split rune rather than
// emit invalid JSON, but a truncated word reads better than a replacement mark.
const maxQuotaRefusalMessageRunes = 300

// boundQuotaMessage truncates the provider's own wording to the bounded window,
// marking the cut so a reader knows the sentence was longer.
func boundQuotaMessage(msg string) string {
	runes := []rune(msg)
	if len(runes) <= maxQuotaRefusalMessageRunes {
		return msg
	}
	return strings.TrimSpace(string(runes[:maxQuotaRefusalMessageRunes])) + "…"
}

// quotaMessage digs the human-readable message out of the envelope shapes
// MiniMax uses, falling back to "" so the caller keeps the raw body.
func quotaMessage(body []byte) string {
	var env struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
		Message  string `json:"message"`
		Msg      string `json:"msg"`
		BaseResp struct {
			StatusMsg string `json:"status_msg"`
		} `json:"base_resp"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return ""
	}
	for _, candidate := range []string{env.Error.Message, env.Message, env.Msg, env.BaseResp.StatusMsg} {
		if strings.TrimSpace(candidate) != "" {
			return strings.TrimSpace(candidate)
		}
	}
	return ""
}

// ForwardMinimaxCode serves a request on the mavis Messages endpoint.
//
// The endpoint speaks Claude Messages natively, so a /v1/messages client is
// forwarded in its own wire format and a Chat Completions caller is converted
// the same way every other Claude upstream is.
func ForwardMinimaxCode(w http.ResponseWriter, req *Request) error {
	body := req.Body
	provider := req.Provider
	if provider == "" {
		provider = "minimax-code"
	}
	if req.ClaudeClient {
		body = translator.SanitizeClaudePassthrough(body, translator.ClaudeIntentionalPrefill(req.Body))
	} else {
		body = EnsureClaudeMessagesFor(body, provider, req.ModelName)
	}

	if req.IsStream {
		body = ensureMinimaxCodeStreamFlag(body)
	}

	resp, err := proxy.DoRequest(reqCtx(req), req.Client, http.MethodPost,
		minimaxCodeMessagesURL(req.Config), minimaxCodeHeaders(req), body)
	if err != nil {
		// DoRequest turns any non-200 into a typed error, so the credits
		// refusal arrives here rather than as a response to inspect.
		return normalizedQuotaError(err)
	}
	defer resp.Body.Close()

	// Forward the upstream's retry and rate-limit headers before any branch
	// below writes a status, exactly like every other executor.
	forwardUpstreamResponseHeaders(w, resp.Header)

	// The upstream answers in Claude Messages on every lane, so the reply
	// always flows through handleClaudeMessages*: a /v1/messages client
	// gets the frames passed through (with tool decloaking), an OpenAI
	// /v1/chat/completions client gets each event rewritten into
	// chat.completion chunks or OpenAI completion JSON.
	//
	// The helpers read TranslateResp in THEIR convention (true = the
	// client speaks Claude). The chat layer's flag has the opposite
	// polarity on the /v1/messages lane: it arrives false for
	// Claude-native providers precisely because no translation was
	// expected there, so obeying it verbatim translated a Claude reply
	// into OpenAI shape for a Claude client. req.ClaudeClient is derived
	// from the endpoint itself and is unambiguous, so the helpers are
	// handed the flag in their own convention.
	req.TranslateResp = req.ClaudeClient
	if req.IsStream {
		return handleClaudeMessagesStream(w, req, resp.Body)
	}
	return handleClaudeMessagesNonStream(w, req, resp.Body)
}

// normalizedQuotaError rewrites a credits refusal carried by an upstream
// error into the 429 the account loop understands, and keeps the provider's own
// status on a 403 that is not one. Any other failure — a 5xx, a 401 — is passed
// through with its own status, so the on-401 refresh path still sees what
// actually happened.
func normalizedQuotaError(err error) error {
	var ue *proxy.UpstreamError
	if !errors.As(err, &ue) {
		return err
	}
	status, body := NormalizeQuotaResponse(ue.StatusCode, ue.Body)
	if status != ue.StatusCode {
		// A credits refusal must leave as an error, not as a body: writing it to
		// the client would report a served turn and end combo fallback.
		return &proxy.UpstreamError{StatusCode: status, Body: body, Header: ue.Header, Classified: true}
	}
	return classifiedAuthRefusal(ue)
}

// classifiedAuthRefusal hands the client a 403 auth refusal as a 403.
//
// The generic mask turns every 402/403 into a retryable 429, which is right for a
// body that names the balance: that refusal is a spent account, and a retry on
// the next one can succeed. A 403 naming no balance is the credential itself
// being refused, and reporting it as a rate limit hides the one fact the
// operator needs while telling the caller to retry a request that cannot succeed
// until the account is refreshed. This lane is the only layer that can tell the
// two apart — it holds the provider's own wording (quotaWordRE) — so it hands
// the mask a verdict instead of a wire body. See proxy.UpstreamError.Classified.
//
// A 401 keeps the mask's own verdict, which exists so a CLI does not read "your
// API key is invalid" and ask its user to re-authenticate against a key that was
// never the problem.
func classifiedAuthRefusal(ue *proxy.UpstreamError) error {
	if ue.StatusCode != http.StatusForbidden || !quotaRefusalBody(ue.Body) {
		return ue
	}
	return &proxy.UpstreamError{
		StatusCode: http.StatusForbidden,
		Body:       authRefusalBody(),
		Header:     ue.Header,
		ReadErr:    ue.ReadErr,
		Classified: true,
	}
}

// authRefusalBody names the situation without blaming the caller's own key, and
// without repeating the provider's wording: a credential that MiniMax rejected
// is the account's problem, not the caller's.
func authRefusalBody() []byte {
	return []byte(`{"type":"error","error":{"type":"authentication_error","message":"upstream provider rejected its account credential, please retry"}}`)
}

// minimaxCodeMessagesURL resolves the endpoint from the provider config.
//
// A relayed connection needs no branch: the relay travels with the client and
// forwards to this URL, so the endpoint is the registry's own.
func minimaxCodeMessagesURL(cfg *providers.ProviderConfig) string {
	if cfg == nil {
		return ""
	}
	return cfg.BaseURL
}

// minimaxCodeHeaders builds the outbound header set: the registry's static
// teammates (User-Agent, X-Mavis-Agent-Id, anthropic-version), the OAuth
// bearer, the placeholder x-api-key that rides every mavis request beside it,
// and the per-request session/timezone headers the gateway expects.
func minimaxCodeHeaders(req *Request) map[string]string {
	_, offsetSeconds := time.Now().Zone()
	headers := map[string]string{
		"Content-Type": "application/json",
		// The placeholder the gateway requires beside the real bearer.
		"x-api-key":               "sk-xxx",
		"X-Mavis-Timezone-Offset": strconv.Itoa(-offsetSeconds),
		"X-Mavis-Session-Id":      miniMaxCodeSessionID(req),
	}
	if req.IsStream {
		headers["Accept"] = "text/event-stream"
	}
	for k, v := range req.Config.StaticHeaders {
		if v == "" {
			continue
		}
		headers[k] = v
	}
	headers["Authorization"] = "Bearer " + req.APIKey
	return headers
}

// miniMaxCodeSessionID keeps one conversation id per client session, so a
// multi-turn chat stays a single session upstream instead of being reshaped
// into a fresh one on every request.
func miniMaxCodeSessionID(req *Request) string {
	if sid := strings.TrimSpace(req.SessionID); sid != "" {
		return sid
	}
	return randomSessionID()
}

// randomSessionID is the identity for a request that arrived without a client
// session. The value carries no credential — the gateway only checks its shape
// — so the entropy-source fallback below is not a leak.
func randomSessionID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "axonrouter-go-session"
	}
	return hex.EncodeToString(b[:])
}

// ensureMinimaxCodeStreamFlag guarantees that the outbound Anthropic Messages
// payload contains "stream": true. MiniMax mavis gateway strictly keys its SSE
// streaming on the JSON payload field; without it, the upstream returns a single
// non-streaming application/json response even when Accept: text/event-stream is sent.
func ensureMinimaxCodeStreamFlag(body []byte) []byte {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return body
	}
	m["stream"] = true
	out, err := json.Marshal(m, json.Deterministic(true))
	if err != nil {
		return body
	}
	return out
}
