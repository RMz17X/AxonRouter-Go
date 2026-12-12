package lebrel

import (
	"bytes"
	"context"
	"encoding/hex"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// ChatResult is what one encrypted chat turn produced.
type ChatResult struct {
	// Text is the assistant's reply.
	Text string
	// FreeTurnsLeft is the upstream's remaining-allowance hint, when it
	// sent one.
	FreeTurnsLeft string
	// OutputLimit is the upstream's output-token ceiling, when it sent
	// one.
	OutputLimit string
}

// Chat runs one chat turn on one account through the encrypted web endpoint.
//
// This is the only path that spends the free daily allowance: the API key
// path on api.lebrel.ai requires prepaid credit.
//
// The messages are folded here, not by the caller: the upstream answers 400
// on a `system` role, so a turn that carried one would be refused. Folding
// at the edge of the wire is the only place the rule cannot be bypassed by
// a caller that forgets it.
func (c *Client) Chat(ctx context.Context, cookies map[string]string, messages []Message, model string, maxTokens int) (*ChatResult, error) {
	messages = NormalizeMessages(messages)
	if len(messages) == 0 {
		return nil, fmt.Errorf("lebrel: a chat turn needs at least one message")
	}
	if maxTokens <= 0 {
		maxTokens = DefaultMaxTokens
	}
	if maxTokens > MaxTokensLimit {
		maxTokens = MaxTokensLimit
	}

	meta, err := c.fetchEncryptionMeta(ctx, cookies)
	if err != nil {
		return nil, err
	}
	peerKey, err := meta.peerKey()
	if err != nil {
		return nil, err
	}
	session, err := NewContext(peerKey)
	if err != nil {
		return nil, err
	}
	requestID := "t" + randomHex(16)
	payload := chatRequest{
		Route:     "chat.agent.v1",
		RequestID: requestID,
		Model:     model,
		Messages:  messages,
		MaxTokens: maxTokens,
		Reasoning: "off",
		TimeZone:  "Asia/Jakarta",
	}
	plaintext, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("lebrel: encode the chat request: %w", err)
	}
	wire, err := session.Seal(plaintext)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+ChatEncryptedPath, bytes.NewReader(wire))
	if err != nil {
		return nil, fmt.Errorf("lebrel: build the chat request: %w", err)
	}
	c.applyHeaders(req, cookies)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set(EncHeader, hex.EncodeToString(session.Enc()))
	req.Header.Set("X-Lebrel-Request-Id", requestID)
	req.Header.Set("X-Lebrel-Encryption-Key-Id", meta.KeyID)
	req.Header.Set("X-Lebrel-Chat-Output", fmt.Sprintf("%d", maxTokens))
	req.Header.Set("X-Lebrel-Chat-Node", "2")
	req.Header.Set("X-Lebrel-Hub", "1")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("lebrel: send the chat request: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, fmt.Errorf("lebrel: read the chat response: %w", err)
	}
	result := &ChatResult{
		FreeTurnsLeft: resp.Header.Get("X-Lebrel-Free-Turns-Left"),
		OutputLimit:   resp.Header.Get("X-Lebrel-Chat-Output-Limit"),
	}
	if resp.StatusCode != http.StatusOK {
		// The upstream seals its ERROR body too, not just its answer: a
		// refusal arrives as an encrypted chunk stream with the response
		// nonce in the header, exactly like a successful turn.
		//
		// This matters because the refusals are what the router reads to
		// decide whose fault a failure is. The upstream answers
		// `model_not_allowed` with HTTP 400 for a model the free endpoint
		// does not carry — and that text is the only thing that says the
		// MODEL is at fault, so every account in the pool must not be
		// parked for it. Read as ciphertext the text is invisible: the
		// refusal is seen as an ordinary 400, the rotation moves on to the
		// next account, and the whole pool is burned before the first-byte
		// deadline (90 s) turns the turn into a 504.
		//
		// So the error body is opened here, while the session is still in
		// hand, and the plaintext is what the error carries.
		code, message, body := lebrelOpenErrorBody(session, resp, raw)
		return nil, &UpstreamError{StatusCode: resp.StatusCode, Code: code, Message: message, Body: body}
	}
	nonceHex := resp.Header.Get(NonceHeader)
	if nonceHex == "" || len(raw) == 0 {
		return nil, fmt.Errorf("lebrel: the upstream did not return an encrypted response")
	}
	plain, err := session.Open(raw, nonceHex)
	if err != nil {
		return nil, err
	}
	result.Text = extractText(plain)
	return result, nil
}

// lebrelOpenErrorBody opens a sealed error body and reads the upstream's
// error code and message out of it.
//
// The upstream seals its refusals with the same transport it seals its
// answers with, so an error body is a chunked encrypted stream and the
// response nonce travels in the same header. When the body cannot be
// opened — the upstream answered in plain text, or the nonce is missing —
// the raw body is read instead: an unopenable body is still worth parsing,
// and the plaintext path is what a non-encrypted upstream produces.
//
// The returned body is the PLAINTEXT when the body was sealed, so every
// consumer that looks for the refusal's markers (the model-refusal check,
// the error classifier) sees the upstream's own words.
func lebrelOpenErrorBody(session *Context, resp *http.Response, raw []byte) (code, message string, body []byte) {
	nonceHex := strings.TrimSpace(resp.Header.Get(NonceHeader))
	if nonceHex != "" && len(raw) > 0 {
		if plain, err := session.Open(raw, nonceHex); err == nil {
			code, message = extractError(plain)
			return code, message, plain
		}
	}
	code, message = extractError(raw)
	return code, message, raw
}
