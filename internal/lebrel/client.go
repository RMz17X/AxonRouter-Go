package lebrel

import (
	"context"
	"encoding/base64"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Client speaks to lebrel.ai over one session account.
//
// A Client is bound to a session cookie: it fetches the encryption metadata,
// derives the EHPB context, seals the request and opens the response. It is
// safe for concurrent use — every call derives its own context.
type Client struct {
	// httpClient is the transport. It is never nil: a missing one falls
	// back to the shared default.
	httpClient *http.Client
	// baseURL is the upstream origin. It is a field so the tests can point
	// the client at a fake server.
	baseURL string
}

// ClientOption customises a Client.
type ClientOption func(*Client)

// WithHTTPClient sets the transport the client dials through.
func WithHTTPClient(c *http.Client) ClientOption {
	return func(cl *Client) {
		if c != nil {
			cl.httpClient = c
		}
	}
}

// WithBaseURL points the client at another origin. The tests use it to
// point at a fake server.
func WithBaseURL(u string) ClientOption {
	return func(cl *Client) {
		if trimmed := strings.TrimRight(strings.TrimSpace(u), "/"); trimmed != "" {
			cl.baseURL = trimmed
		}
	}
}

// NewClient builds a client for the upstream.
func NewClient(opts ...ClientOption) *Client {
	cl := &Client{httpClient: &http.Client{Timeout: 120 * time.Second}, baseURL: BaseURL}
	for _, opt := range opts {
		opt(cl)
	}
	return cl
}

// Message is one chat turn.
type Message struct {
	// Role is "user" or "assistant". The upstream has no system role.
	Role string `json:"role"`
	// Content is the turn's text.
	Content string `json:"content"`
}

// chatRequest is the encrypted payload the upstream expects.
type chatRequest struct {
	Route     string    `json:"_lebrel_route"`
	RequestID string    `json:"requestId"`
	Model     string    `json:"model"`
	Messages  []Message `json:"messages"`
	MaxTokens int       `json:"maxTokens"`
	Reasoning string    `json:"reasoning"`
	TimeZone  string    `json:"timeZone"`
}

// encryptionMeta is the upstream's encryption metadata.
type encryptionMeta struct {
	// KeyID names the key the request is sealed under.
	KeyID string `json:"keyId"`
	// ModelID is the model the metadata was minted for.
	ModelID string `json:"modelId"`
	// HPKEConfig is the base64 blob holding the server's public key.
	HPKEConfig string `json:"hpkeConfig"`
}

// encryptionEnvelope is the outer shape the metadata arrives in.
type encryptionEnvelope struct {
	Version int    `json:"version"`
	Payload string `json:"payload"`
}

// peerKey extracts the server's X25519 public key from the metadata.
//
// The hpkeConfig blob is a 3-byte prefix, the 32-byte public key, then the
// cipher suites.
func (m *encryptionMeta) peerKey() ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(m.HPKEConfig)
	if err != nil {
		return nil, fmt.Errorf("lebrel: decode the hpke config: %w", err)
	}
	if len(raw) < 35 {
		return nil, fmt.Errorf("lebrel: hpke config is too short (%d bytes)", len(raw))
	}
	return raw[3:35], nil
}

// applyHeaders sets the browser identity and the session cookie.
//
// lebrel.ai is a web app behind a bot-check layer, and its own client sends
// the origin it came from. A request that arrives without one is the shape
// a scraper sends, so the headers are not decoration: every other web lane
// in this repository carries the same identity for the same reason.
func (c *Client) applyHeaders(req *http.Request, cookies map[string]string) {
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Origin", c.baseURL)
	req.Header.Set("Referer", c.baseURL+"/hub")
	if cookie := sessionCookieHeader(cookies); cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
}

// fetchEncryptionMeta reads the upstream's encryption metadata.
func (c *Client) fetchEncryptionMeta(ctx context.Context, cookies map[string]string) (*encryptionMeta, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+EncryptionPath, nil)
	if err != nil {
		return nil, fmt.Errorf("lebrel: build the encryption request: %w", err)
	}
	c.applyHeaders(req, cookies)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("lebrel: fetch the encryption metadata: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("lebrel: read the encryption metadata: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		code, message := extractError(body)
		return nil, &UpstreamError{StatusCode: resp.StatusCode, Code: code, Message: message, Body: body}
	}
	var envelope encryptionEnvelope
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, fmt.Errorf("lebrel: decode the encryption metadata: %w", err)
	}
	raw, err := base64.StdEncoding.DecodeString(envelope.Payload)
	if err != nil {
		return nil, fmt.Errorf("lebrel: decode the encryption payload: %w", err)
	}
	var meta encryptionMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return nil, fmt.Errorf("lebrel: decode the encryption payload: %w", err)
	}
	return &meta, nil
}

// extractError pulls the upstream's error code and message out of a
// response body.
func extractError(body []byte) (code, message string) {
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", strings.TrimSpace(string(body))
	}
	errVal, _ := payload["error"].(map[string]any)
	if errVal != nil {
		if c, ok := errVal["code"].(string); ok {
			code = c
		}
		if m, ok := errVal["message"].(string); ok {
			message = m
		}
	}
	if code == "" {
		if c, ok := payload["code"].(string); ok {
			code = c
		}
	}
	if message == "" {
		if m, ok := payload["message"].(string); ok {
			message = m
		}
	}
	if message == "" {
		message = strings.TrimSpace(string(body))
	}
	return code, message
}
