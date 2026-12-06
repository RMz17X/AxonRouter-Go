package executor

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	json "encoding/json/v2"

	"axonrouter/proxy/internal/proxy"
)

// TestNormalizeQuotaResponse is the status/body matrix the account loop turns
// on. A credits refusal has to become the 429 that moves combo fallback to the
// next account; a real auth refusal has to keep its own status so the on-401
// refresh path still sees it.
func TestNormalizeQuotaResponse(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		body       string
		wantStatus int
		// wantKept reports that the upstream body must survive verbatim: a
		// refusal that is not about the balance is the client's answer, not a
		// rate limit the router invented.
		wantKept bool
	}{
		{
			name:       "402 naming the balance becomes 429",
			status:     http.StatusPaymentRequired,
			body:       `{"error":{"message":"积分不足，请充值或签到"}}`,
			wantStatus: http.StatusTooManyRequests,
		},
		{
			name:       "403 naming the balance becomes 429",
			status:     http.StatusForbidden,
			body:       `{"message":"insufficient balance"}`,
			wantStatus: http.StatusTooManyRequests,
		},
		{
			name:       "raw Chinese body is matched",
			status:     http.StatusPaymentRequired,
			body:       `额度已用完`,
			wantStatus: http.StatusTooManyRequests,
		},
		{
			name:       "base_resp envelope is unwrapped",
			status:     http.StatusForbidden,
			body:       `{"base_resp":{"status_msg":"credit exhausted"}}`,
			wantStatus: http.StatusTooManyRequests,
		},
		{
			name:       "400 not enough credits becomes 429",
			status:     http.StatusBadRequest,
			body:       `{"error":"not enough credits","errorCode":50110}`,
			wantStatus: http.StatusTooManyRequests,
		},
		{
			name:       "400 generic bad request keeps status",
			status:     http.StatusBadRequest,
			body:       `{"error":{"message":"invalid model name"}}`,
			wantStatus: http.StatusBadRequest,
			wantKept:   true,
		},
		{
			name:       "429 is already the right signal",
			status:     http.StatusTooManyRequests,
			body:       `{"error":{"message":"slow down"}}`,
			wantStatus: http.StatusTooManyRequests,
			wantKept:   true,
		},
		{
			name:       "403 auth refusal keeps its status",
			status:     http.StatusForbidden,
			body:       `{"error":{"message":"invalid token"}}`,
			wantStatus: http.StatusForbidden,
			wantKept:   true,
		},
		{
			name:       "402 with no balance wording keeps its status",
			status:     http.StatusPaymentRequired,
			body:       `{"error":{"message":"model not found"}}`,
			wantStatus: http.StatusPaymentRequired,
			wantKept:   true,
		},
		{
			name:       "status outside the refusal set is untouched",
			status:     http.StatusInternalServerError,
			body:       `{"error":{"message":"insufficient balance"}}`,
			wantStatus: http.StatusInternalServerError,
			wantKept:   true,
		},
		{
			name:       "a success is never rewritten",
			status:     http.StatusOK,
			body:       `{"content":[{"type":"text","text":"your balance looks fine"}]}`,
			wantStatus: http.StatusOK,
			wantKept:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotStatus, gotBody := NormalizeQuotaResponse(tt.status, []byte(tt.body))
			if gotStatus != tt.wantStatus {
				t.Fatalf("status = %d, want %d (body %s)", gotStatus, tt.wantStatus, gotBody)
			}
			if tt.wantKept {
				if string(gotBody) != tt.body {
					t.Errorf("body = %s, want the upstream body unchanged", gotBody)
				}
				return
			}
			assertRateLimitEnvelope(t, gotBody, tt.body)
		})
	}
}

// assertRateLimitEnvelope checks the normalized body is the rate_limit_error
// shape the account loop and the client both read, with the upstream message
// still inside it.
func assertRateLimitEnvelope(t *testing.T, body []byte, upstream string) {
	t.Helper()
	var env struct {
		Type  string `json:"type"`
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("normalized body is not JSON: %v (%s)", err, body)
	}
	if env.Error.Type != "rate_limit_error" {
		t.Errorf("error.type = %q, want rate_limit_error", env.Error.Type)
	}
	if !strings.Contains(env.Error.Message, "usage limit reached") {
		t.Errorf("error.message = %q, want the usage-limit prefix", env.Error.Message)
	}
	// The upstream message has to survive: it is the only thing telling the
	// operator the account is out of credits rather than merely throttled.
	if msg := quotaMessage([]byte(upstream)); msg != "" && !strings.Contains(env.Error.Message, msg) {
		t.Errorf("error.message = %q, want it to carry %q", env.Error.Message, msg)
	}
}

// The normalized refusal must leave as a typed upstream error carrying the 429,
// or the fallback loop would report a served turn and stop failing over.
func TestNormalizeQuotaResponse_ProducesFallbackError(t *testing.T) {
	status, normalized := NormalizeQuotaResponse(http.StatusForbidden, []byte(`{"error":{"message":"积分不足"}}`))
	if status != http.StatusTooManyRequests {
		t.Fatalf("normalized status = %d, want 429", status)
	}
	err := &proxy.UpstreamError{StatusCode: status, Body: normalized}
	var ue *proxy.UpstreamError
	if !errors.As(error(err), &ue) {
		t.Fatalf("error is not a *proxy.UpstreamError: %v", err)
	}
	if ue.StatusCode != http.StatusTooManyRequests {
		t.Errorf("StatusCode = %d, want 429", ue.StatusCode)
	}
}

func TestEnsureMinimaxCodeStreamFlag(t *testing.T) {
	in := []byte(`{"model":"MiniMax-M3","max_tokens":100,"messages":[{"role":"user","content":"hi"}]}`)
	out := ensureMinimaxCodeStreamFlag(in)

	var parsed map[string]any
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if parsed["stream"] != true {
		t.Errorf("expected stream: true, got %v", parsed["stream"])
	}
}

// A refusal this lane rewrote is a verdict, not a wire body: it has to reach the
// client with the status and body the lane chose, because the generic mask would
// answer both a spent account and a rejected credential with the same sentence
// (see proxy.UpstreamError.Classified). A 403 that only the provider's own
// wording can classify is where the two differ.
func TestNormalizedQuotaError_ClassifiesWhatTheMaskCannot(t *testing.T) {
	tests := []struct {
		name           string
		status         int
		body           string
		wantStatus     int
		wantClassified bool
		wantBody       string
	}{
		{
			name:           "402 naming the balance is a classified 429",
			status:         http.StatusPaymentRequired,
			body:           `{"base_resp":{"status_code":1004,"status_msg":"积分不足，请充值"}}`,
			wantStatus:     http.StatusTooManyRequests,
			wantClassified: true,
			wantBody:       "usage limit reached",
		},
		{
			name:           "403 naming the balance is a classified 429",
			status:         http.StatusForbidden,
			body:           `{"error":{"message":"insufficient balance"}}`,
			wantStatus:     http.StatusTooManyRequests,
			wantClassified: true,
			wantBody:       "usage limit reached",
		},
		{
			name:           "403 naming no balance keeps its own status",
			status:         http.StatusForbidden,
			body:           `{"error":{"message":"invalid token"}}`,
			wantStatus:     http.StatusForbidden,
			wantClassified: true,
			wantBody:       "authentication_error",
		},
		{
			name:           "401 is left to the mask's own verdict",
			status:         http.StatusUnauthorized,
			body:           `{"error":{"message":"token expired"}}`,
			wantStatus:     http.StatusUnauthorized,
			wantClassified: false,
		},
		{
			name:           "a WAF page is not the account running out",
			status:         http.StatusForbidden,
			body:           `<html><body>You have exceeded the rate limit</body></html>`,
			wantStatus:     http.StatusForbidden,
			wantClassified: false,
		},
		{
			name:           "a 5xx is nobody's verdict",
			status:         http.StatusBadGateway,
			body:           `{"error":{"message":"insufficient balance"}}`,
			wantStatus:     http.StatusBadGateway,
			wantClassified: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := normalizedQuotaError(&proxy.UpstreamError{StatusCode: tt.status, Body: []byte(tt.body)})

			var ue *proxy.UpstreamError
			if !errors.As(err, &ue) {
				t.Fatalf("error is not a *proxy.UpstreamError: %v", err)
			}
			if ue.StatusCode != tt.wantStatus {
				t.Errorf("StatusCode = %d, want %d", ue.StatusCode, tt.wantStatus)
			}
			if ue.Classified != tt.wantClassified {
				t.Errorf("Classified = %v, want %v", ue.Classified, tt.wantClassified)
			}
			if tt.wantBody == "" {
				return
			}
			if !strings.Contains(string(ue.Body), tt.wantBody) {
				t.Errorf("body = %s, want it to carry %q", ue.Body, tt.wantBody)
			}
		})
	}
}

// The classified auth refusal must not hand the caller its own credential
// problem in the provider's words, and it must not read as a rate limit either.
func TestClassifiedAuthRefusalKeepsStatusWithoutTheUpstreamWording(t *testing.T) {
	err := normalizedQuotaError(&proxy.UpstreamError{
		StatusCode: http.StatusForbidden,
		Body:       []byte(`{"error":{"message":"invalid token sk-live-secret"}}`),
	})

	var ue *proxy.UpstreamError
	if !errors.As(err, &ue) {
		t.Fatalf("error is not a *proxy.UpstreamError: %v", err)
	}
	if ue.StatusCode != http.StatusForbidden {
		t.Errorf("StatusCode = %d, want 403", ue.StatusCode)
	}
	if strings.Contains(string(ue.Body), "sk-live-secret") {
		t.Errorf("the upstream sentence reached the client body: %s", ue.Body)
	}
	assertAuthRefusalEnvelope(t, ue.Body)
}

// assertAuthRefusalEnvelope checks the classified auth verdict keeps the
// envelope shape the lane's other verdicts use, so a client parses it with the
// same reader.
func assertAuthRefusalEnvelope(t *testing.T, body []byte) {
	t.Helper()
	var env struct {
		Type  string `json:"type"`
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("classified body is not JSON: %v (%s)", err, body)
	}
	if env.Error.Type != "authentication_error" {
		t.Errorf("error.type = %q, want authentication_error", env.Error.Type)
	}
	if !strings.Contains(env.Error.Message, "account credential") {
		t.Errorf("error.message = %q, want it to name the account credential", env.Error.Message)
	}
}

// An error page must not be read as a credits refusal: that would lock a healthy
// account for the whole quota cooldown.
func TestNormalizeQuotaResponse_IgnoresErrorPages(t *testing.T) {
	page := []byte(`<!DOCTYPE html><html><title>Attention Required!</title><body>rate limit exceeded</body></html>`)
	status, body := NormalizeQuotaResponse(http.StatusForbidden, page)
	if status != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 (a block page is not a spent account)", status)
	}
	if string(body) != string(page) {
		t.Errorf("body = %s, want the page unchanged", body)
	}
}

// The wording a classified refusal carries is written to the client and to the
// fallback log line, so it is bounded: a provider that answers with a body
// instead of a sentence must not turn a refusal into an unreadable response.
func TestQuotaRateLimitBodyBoundsTheProviderWording(t *testing.T) {
	long := strings.Repeat("积分不足，请充值。", 200)
	body := quotaRateLimitBody([]byte(`{"base_resp":{"status_msg":"` + long + `"}}`))

	var env struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("body is not JSON: %v (%s)", err, body)
	}
	if !strings.HasPrefix(env.Error.Message, "usage limit reached: ") {
		t.Errorf("message = %q, want the racked wording preserved", env.Error.Message)
	}
	if got := len([]rune(env.Error.Message)); got > len("usage limit reached: ")+maxQuotaRefusalMessageRunes+1 {
		t.Errorf("message is %d runes, want it bounded", got)
	}
	if !strings.Contains(env.Error.Message, "…") {
		t.Errorf("message = %q, want the cut marked", env.Error.Message)
	}
}

// A refusal that arrives as bare text still matches, which is the case the JSON
// path cannot cover: MiniMax answers in the account's own language.
func TestQuotaRateLimitBodyKeepsABareMessage(t *testing.T) {
	body := quotaRateLimitBody([]byte("额度已用完"))
	if !strings.Contains(string(body), "额度已用完") {
		t.Errorf("body = %s, want the bare message preserved", body)
	}
}
