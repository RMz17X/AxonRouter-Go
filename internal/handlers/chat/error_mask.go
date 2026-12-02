package chat

import (
	"bytes"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"strconv"

	"axonrouter/proxy/internal/handlerutil"
)

// MaskedClientError holds the sanitized HTTP status code, response body, and
// optional Retry-After header safe to return to CLI agents (Hermes, OpenCode,
// Claude Code, Cursor) without triggering client-side model blacklisting or quota aborts.
type MaskedClientError struct {
	StatusCode int
	Body       []byte
	RetryAfter string
}

// isHTMLBody checks if a response body appears to be HTML (e.g. Cloudflare or Nginx error pages).
func isHTMLBody(b []byte) bool {
	trimmed := bytes.TrimSpace(b)
	if len(trimmed) == 0 {
		return false
	}
	if trimmed[0] == '<' {
		return true
	}
	lower := bytes.ToLower(trimmed)
	return bytes.Contains(lower, []byte("<!doctype html")) || bytes.Contains(lower, []byte("<html"))
}

// sanitizeErrorMessage extracts an informative string from an upstream error body or returns a default.
func sanitizeErrorMessage(body []byte, defaultMsg string) string {
	if len(body) == 0 || isHTMLBody(body) {
		return defaultMsg
	}
	var doc struct {
		Error any `json:"error"`
	}
	if err := json.Unmarshal(body, &doc); err == nil && doc.Error != nil {
		switch e := doc.Error.(type) {
		case string:
			if e != "" {
				return e
			}
		case map[string]any:
			if msg, ok := e["message"].(string); ok && msg != "" {
				return msg
			}
		}
	}
	return defaultMsg
}

// MaskClientFacingError transforms upstream failure codes and bodies into client-friendly,
// retryable server errors so that CLI tools perform automatic retries rather than blacklisting models.
func MaskClientFacingError(statusCode int, body []byte, rawRetryAfter string, isCombo bool) MaskedClientError {
	maskedStatus := statusCode
	maskedRetry := ""

	// 1. Cloudflare custom 5xx status codes (520-526)
	if statusCode >= 520 && statusCode <= 526 {
		if statusCode == 524 {
			maskedStatus = http.StatusGatewayTimeout // 504
		} else {
			maskedStatus = http.StatusBadGateway // 502
		}
		jsonBody, _ := json.Marshal(map[string]any{
			"error": map[string]any{
				"message": fmt.Sprintf("Upstream gateway error (Cloudflare %d), please retry", statusCode),
				"type":    "server_error",
				"code":    "gateway_error",
			},
		})
		return MaskedClientError{
			StatusCode: maskedStatus,
			Body:       jsonBody,
			RetryAfter: "1",
		}
	}

	// 2. HTTP 429 Too Many Requests, and every other "not right now" verdict below,
	// is relayed as a 429 with a short Retry-After. A 5xx here reads as "the gateway
	// is broken" and several CLI agents stop the turn instead of retrying; 429 is the
	// one status their retry logic always handles. The type stays rate_limit_error and
	// the code names the upstream, so a client backs off without blaming its own key.
	if statusCode == http.StatusTooManyRequests {
		maskedStatus = http.StatusTooManyRequests
		// One second, always. The wait is a hint the gateway will have another
		// account ready by then; a longer one parks the client for a window the
		// rotation already covers.
		if rawRetryAfter != "" {
			if sec, ok := handlerutil.ClampClientRetryAfter(rawRetryAfter); ok && sec > 1 {
				maskedRetry = "1"
			} else if ok {
				maskedRetry = strconv.Itoa(sec)
			} else {
				maskedRetry = "1"
			}
		} else {
			maskedRetry = "1"
		}
		jsonBody, _ := json.Marshal(map[string]any{
			"error": map[string]any{
				"message": "Upstream provider is busy, please retry",
				"type":    "rate_limit_error",
				"code":    "upstream_rate_limited",
			},
		})
		return MaskedClientError{
			StatusCode: maskedStatus,
			Body:       jsonBody,
			RetryAfter: maskedRetry,
		}
	}

	// 2b. HTTP 401 Unauthorized from the upstream: the account behind the gateway
	// is dead or its token expired — not the caller's key. Relayed as a 401, a CLI
	// reads "your API key is invalid", stops the turn and asks the user to
	// re-authenticate against a key that was never the problem. It takes the same
	// retryable lane as the other refusals, with the real status kept in
	// X-Axonrouter-Upstream-Status for the operator.
	if statusCode == http.StatusUnauthorized {
		maskedStatus = http.StatusTooManyRequests
		jsonBody, _ := json.Marshal(map[string]any{
			"error": map[string]any{
				"message": "Upstream provider rejected its own credential for this request, please retry",
				"type":    "rate_limit_error",
				"code":    "upstream_auth_failed",
			},
		})
		return MaskedClientError{
			StatusCode: maskedStatus,
			Body:       jsonBody,
			RetryAfter: "1",
		}
	}

	// 3. HTTP 402 Payment Required or 403 Forbidden (insufficient balance / quota wall / WAF block):
	// Retryable for the client, never a 5xx — a 503 made agents end the turn with "gateway down".
	// The wording does not blame the client's own key, and the code names the upstream so the
	// operator's log and the admin view still point at the real cause.
	if statusCode == http.StatusPaymentRequired || statusCode == http.StatusForbidden {
		maskedStatus = http.StatusTooManyRequests
		jsonBody, _ := json.Marshal(map[string]any{
			"error": map[string]any{
				"message": "Upstream provider has no capacity for this model right now, please retry",
				"type":    "rate_limit_error",
				"code":    "upstream_rate_limited",
			},
		})
		return MaskedClientError{
			StatusCode: maskedStatus,
			Body:       jsonBody,
			RetryAfter: "1",
		}
	}

	// 3b. HTTP 503 Service Unavailable — including the local breaker's own
	// synthesized verdict (forward.go resilienceAdmit, which fires before any
	// upstream is contacted) — is relayed as a 429. A bare 503 reads as "the
	// gateway is down" and CLI agents end the turn instead of retrying (the
	// c9c4be7e4 agreement); 429 + Retry-After is the verdict their retry
	// logic always handles. The real status stays on
	// X-Axonrouter-Upstream-Status, and a dashboard probe gets the verbatim
	// path in WriteUpstreamFailure instead of this mask.
	if statusCode == http.StatusServiceUnavailable {
		maskedStatus = http.StatusTooManyRequests
		jsonBody, _ := json.Marshal(map[string]any{
			"error": map[string]any{
				"message": "Upstream provider is temporarily unavailable, please retry",
				"type":    "rate_limit_error",
				"code":    "upstream_rate_limited",
			},
		})
		return MaskedClientError{
			StatusCode: maskedStatus,
			Body:       jsonBody,
			RetryAfter: "1",
		}
	}

	// 4. HTTP 404 Not Found on combos:
	// If a specific combo member was 404 upstream, returning 404 to client makes it think
	// the virtual combo model name itself doesn't exist on AxonRouter.
	if statusCode == http.StatusNotFound && isCombo {
		maskedStatus = http.StatusBadGateway
		jsonBody, _ := json.Marshal(map[string]any{
			"error": map[string]any{
				"message": "All combo upstream models failed (last: upstream model not found)",
				"type":    "server_error",
				"code":    "upstream_model_not_found",
			},
		})
		return MaskedClientError{
			StatusCode: maskedStatus,
			Body:       jsonBody,
		}
	}

	// 5. HTML error bodies on any 4xx/5xx:
	// Always normalize HTML into OpenAI-compatible JSON to prevent client JSON parser crashes.
	if isHTMLBody(body) {
		statusText := http.StatusText(statusCode)
		if statusText == "" {
			statusText = "server error"
		}
		jsonBody, _ := json.Marshal(map[string]any{
			"error": map[string]any{
				"message": fmt.Sprintf("Upstream HTTP %d (%s)", statusCode, statusText),
				"type":    "server_error",
				"code":    "upstream_html_response",
			},
		})
		return MaskedClientError{
			StatusCode: maskedStatus,
			Body:       jsonBody,
			RetryAfter: handlerutil.ClampedRetryAfter(rawRetryAfter),
		}
	}

	return MaskedClientError{
		StatusCode: maskedStatus,
		Body:       body,
		RetryAfter: handlerutil.ClampedRetryAfter(rawRetryAfter),
	}
}
