package lebrel

import (
	"bytes"
	"context"
	"encoding/hex"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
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
		code, message := extractError(raw)
		return nil, &UpstreamError{StatusCode: resp.StatusCode, Code: code, Message: message, Body: raw}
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
