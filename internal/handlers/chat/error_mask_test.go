package chat

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestMaskClientFacingError_429(t *testing.T) {
	rawBody := []byte(`{"error":{"message":"Rate limit exceeded","code":"rate_limit_exceeded"}}`)
	masked := MaskClientFacingError(http.StatusTooManyRequests, rawBody, "60", false)

	if masked.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %d", masked.StatusCode)
	}
	if masked.RetryAfter != "1" {
		t.Errorf("expected Retry-After 1, got %s", masked.RetryAfter)
	}
	if !strings.Contains(string(masked.Body), "upstream_rate_limited") {
		t.Errorf("expected upstream_rate_limited code in body, got %s", string(masked.Body))
	}
}

func TestMaskClientFacingError_402_403(t *testing.T) {
	raw402 := []byte(`{"error":{"message":"insufficient quota"}}`)
	masked402 := MaskClientFacingError(http.StatusPaymentRequired, raw402, "", false)
	if masked402.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 for 402, got %d", masked402.StatusCode)
	}
	if masked402.RetryAfter == "" {
		t.Error("a 402 must carry a Retry-After so the client backs off instead of stopping")
	}

	raw403 := []byte(`{"error":{"message":"quota exceeded"}}`)
	masked403 := MaskClientFacingError(http.StatusForbidden, raw403, "", false)
	if masked403.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 for 403, got %d", masked403.StatusCode)
	}
}

func TestMaskClientFacingError_Cloudflare524(t *testing.T) {
	htmlBody := []byte(`<!DOCTYPE html><html><head><title>524 A timeout occurred</title></head><body><h1>Error</h1></body></html>`)
	masked := MaskClientFacingError(524, htmlBody, "", false)

	if masked.StatusCode != http.StatusGatewayTimeout {
		t.Fatalf("expected 504 for Cloudflare 524, got %d", masked.StatusCode)
	}
	if !strings.Contains(string(masked.Body), "gateway_error") {
		t.Errorf("expected gateway_error in body, got %s", string(masked.Body))
	}
}

func TestMaskClientFacingError_HTMLBody(t *testing.T) {
	htmlBody := []byte(`<html><body>Bad Gateway</body></html>`)
	masked := MaskClientFacingError(http.StatusBadGateway, htmlBody, "", false)

	if masked.StatusCode != http.StatusBadGateway {
		t.Fatalf("expected 502, got %d", masked.StatusCode)
	}
	if !strings.Contains(string(masked.Body), "upstream_html_response") {
		t.Errorf("expected JSON response for HTML body, got %s", string(masked.Body))
	}
}

func TestMaskClientFacingError_Combo404(t *testing.T) {
	rawBody := []byte(`{"error":{"message":"model not found"}}`)
	maskedCombo := MaskClientFacingError(http.StatusNotFound, rawBody, "", true)
	if maskedCombo.StatusCode != http.StatusBadGateway {
		t.Fatalf("expected 502 for combo 404, got %d", maskedCombo.StatusCode)
	}

	maskedDirect := MaskClientFacingError(http.StatusNotFound, rawBody, "", false)
	if maskedDirect.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 preserved for direct model 404, got %d", maskedDirect.StatusCode)
	}
}

// A 503 — including the local breaker's synthesized verdict — must never
// reach a client as a bare 503: CLI agents read it as "gateway down" and end
// the turn (the c9c4be7e4 agreement). It relays as a retryable 429; the real
// status stays on X-Axonrouter-Upstream-Status.
func TestMaskClientFacingError503BecomesRetryable429(t *testing.T) {
	body := []byte(`{"error":{"message":"provider temporarily unavailable","type":"server_error"}}`)
	masked := MaskClientFacingError(http.StatusServiceUnavailable, body, "", false)
	if masked.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("masked status = %d, want 429", masked.StatusCode)
	}
	if masked.RetryAfter != "1" {
		t.Errorf("retry-after = %q, want \"1\"", masked.RetryAfter)
	}
	var parsed struct {
		Error struct {
			Code string `json:"code"`
			Type string `json:"type"`
		} `json:"error"`
	}
	if err := json.Unmarshal(masked.Body, &parsed); err != nil {
		t.Fatalf("masked body is not JSON: %v", err)
	}
	if parsed.Error.Code != "upstream_rate_limited" || parsed.Error.Type != "rate_limit_error" {
		t.Errorf("masked error = code %q type %q, want upstream_rate_limited / rate_limit_error", parsed.Error.Code, parsed.Error.Type)
	}
}

// TestMaskClientFacingError_401 pins that an upstream 401 never reaches the
// client as a 401: that status means "your key is invalid" to a CLI, and the key
// it names is not the one that failed. The retryable lane keeps the client
// moving; the operator still sees the real status on the response header.
func TestMaskClientFacingError_401(t *testing.T) {
	raw := []byte(`{"error":"unauthorized","message":"Invalid API key"}`)
	masked := MaskClientFacingError(http.StatusUnauthorized, raw, "", false)

	if masked.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", masked.StatusCode)
	}
	if masked.RetryAfter != "1" {
		t.Errorf("Retry-After = %q, want 1", masked.RetryAfter)
	}
	if strings.Contains(string(masked.Body), "Invalid API key") {
		t.Errorf("the upstream sentence leaked to the client: %s", string(masked.Body))
	}
	if !strings.Contains(string(masked.Body), "upstream_auth_failed") {
		t.Errorf("expected upstream_auth_failed code, got %s", string(masked.Body))
	}
}
