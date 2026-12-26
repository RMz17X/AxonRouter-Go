package providers

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"
)

// free-pi refusals are one JSON envelope on any status (free-pi-cli
// src/error-notice.ts parseErrorEnvelope reads exactly these fields):
//
//	{code, message, limit?, retry_after_seconds?, clears_at?,
//	 remaining_credits_today?, allowance_credits?, lane?, hourly_ceiling?,
//	 error:{code, message, type:"free_pi_error"}}
//
// The code — not the HTTP status — is the verdict, and it says whose problem it
// is: `model_at_capacity` is about one seat, `daily_cap` is about the day's
// allowance, `context_too_long` is about this request. The gateway must keep
// that distinction: a free-tier refusal never disables the connection and never
// writes an account-wide cooldown, because the account still serves every other
// seat. Everything here classifies as ModelScoped for that reason — the per-model
// lock (`modelLock_<model>`) is the only state written.
type FreePiRefusal struct {
	Code              string   `json:"code"`
	Message           string   `json:"message"`
	Limit             string   `json:"limit"`
	RetryAfterSeconds *float64 `json:"retry_after_seconds"`
	ClearsAt          string   `json:"clears_at"`
	Lane              string   `json:"lane"`
	HourlyCeiling     *float64 `json:"hourly_ceiling"`
	Error             *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error"`
}

// ErrorCode resolves the verdict from either envelope shape (the service has
// answered both `{code}` and `{error:{code}}` live).
func (r FreePiRefusal) ErrorCode() string {
	if c := strings.TrimSpace(r.Code); c != "" {
		return c
	}
	if r.Error != nil {
		return strings.TrimSpace(r.Error.Code)
	}
	return ""
}

// MessageText resolves the human sentence from either envelope shape.
func (r FreePiRefusal) MessageText() string {
	if m := strings.TrimSpace(r.Message); m != "" {
		return m
	}
	if r.Error != nil {
		return strings.TrimSpace(r.Error.Message)
	}
	return ""
}

// ParseFreePiRefusal decodes the envelope out of an upstream body. The body may
// be wrapped by an error-text extractor, so anything before the first '{' is
// skipped rather than failing the parse.
func ParseFreePiRefusal(body []byte) (FreePiRefusal, bool) {
	var out FreePiRefusal
	start := bytes.IndexByte(body, '{')
	if start < 0 {
		return out, false
	}
	if err := json.Unmarshal(body[start:], &out); err != nil {
		return out, false
	}
	if out.ErrorCode() == "" {
		return out, false
	}
	return out, true
}

// freePiDefaultCooldowns is the per-code fallback when the envelope carries no
// retry_after_seconds / clears_at. Values follow the CLI's own wording: capacity
// and concurrency are "try again in a few minutes", an allowance is a day-scale
// wait unless the server says otherwise.
var freePiDefaultCooldowns = map[string]int{
	"model_at_capacity":             120,
	"model_requires_credits":        1800,
	"credits_required":              1800,
	"premium_only":                  1800,
	"premium_required":              1800,
	"premium_allowance":             1800,
	"insufficient_premium_credits":  1800,
	"reward_required":               3600,
	"upstream_error":                60,
	"upstream_rate_limited":         60,
	"rate_limited":                  60,
	"concurrent":                    10,
	"concurrent_session":            15,
	"queue_wait":                    60,
	"rolling_cap":                   300,
	"hourly_ceiling":                600,
	"daily_cap":                     3600,
	"cap_hit":                       600,
	"global_cap":                    600,
	"guest_allowance":               86400,
	"guest_login_required":          3600,
	"guest_unavailable":             3600,
	"site_suspended":                3600,
	"insufficient_credits":          1800,
	"unauthorized":                  3600,
	"expired_token":                 3600,
	"denied":                        3600,
	"expired":                       3600,
	"account_ceiling":               3600,
	"account_review":                3600,
	"region_unavailable":            86400,
	"consent_required":              3600,
	"upgrade_required":              86400,
	"ads_required":                  3600,
	"ip_blocked":                    3600,
	"install_in_use":                60,
	"misconfigured":                 3600,
	"not_found":                     3600,
	"already_used":                  60,
	"attribution_unavailable":       60,
	"request_aborted":               5,
	"video_unavailable_for_account": 3600,
	"budget_exceeded":               600,
	"model_unavailable_for_account": 3600,
	"subagents_unavailable":         600,
	"first_prompt_too_long":         0,
	"context_too_long":              0,
	"context_too_long_for_fallback": 0,
	"context_ceiling":               0,
	"context_length_exceeded":       0,
}

// freePiRequestScopedCodes are verdicts about this request, not about the model
// or the account: the same seat serves the next (smaller) prompt immediately, so
// nothing is locked and the caller gets the upstream sentence.
var freePiRequestScopedCodes = map[string]bool{
	"context_too_long":              true,
	"context_too_long_for_fallback": true,
	"context_ceiling":               true,
	"context_length_exceeded":       true,
	"first_prompt_too_long":         true,
	"bad_request":                   true,
	"payload_too_large":             true,
	"content_rejected":              true,
	"image_input_disabled":          true,
	"image_input_not_allowed":       true,
	"image_screen_unavailable":      true,
	"invalid_format":                true,
	"invalid_key":                   true,
	"invalid_request":               true,
	"invalid_type":                  true,
	"invalid_value":                 true,
}

// freePiCooldownSeconds resolves how long one seat stays parked: the server's
// own retry_after_seconds first, then the clears_at instant, then the per-code
// default. Bounded to a day so a malformed instant cannot park a seat forever.
func freePiCooldownSeconds(r FreePiRefusal, code string, now time.Time) int {
	secs := 0
	if r.RetryAfterSeconds != nil && *r.RetryAfterSeconds > 0 {
		secs = int(*r.RetryAfterSeconds) + 1
	} else if r.ClearsAt != "" {
		if t, err := time.Parse(time.RFC3339, r.ClearsAt); err == nil {
			if d := t.Sub(now); d > 0 {
				secs = int(d.Seconds()) + 1
			}
		}
	}
	if secs <= 0 {
		secs = freePiDefaultCooldowns[code]
	}
	if secs <= 0 {
		secs = 60
	}
	if secs > 86400 {
		secs = 86400
	}
	return secs
}

// classifyFreePi is the provider-scoped verdict for free-pi. It returns ok=false
// when the body carries no recognisable free-pi code, so the generic rules keep
// handling statuses the service answers without an envelope.
//
// Two invariants hold for every code:
//   - DeactivateKey is never set. A free-tier refusal says nothing about the
//     credential, and a premium seat that needs credits must not kill the
//     account that still serves the free seats.
//   - ModelScoped is always set, so the chat layer writes the per-model lock and
//     skips the account-wide rate-limit lock. That is the whole point: one busy
//     or credit-gated seat parks itself, the rest of the catalogue keeps working.
func classifyFreePi(statusCode int, errorText string, backoffLevel int) (ErrorClassification, bool) {
	refusal, ok := ParseFreePiRefusal([]byte(errorText))
	if !ok {
		return ErrorClassification{}, false
	}
	code := refusal.ErrorCode()

	if freePiRequestScopedCodes[code] {
		return ErrorClassification{
			ShouldFallback:  false,
			CooldownMs:      0,
			NewBackoffLevel: backoffLevel,
		}, true
	}

	cooldownSec := freePiCooldownSeconds(refusal, code, time.Now())
	if _, known := freePiDefaultCooldowns[code]; !known && statusCode < 400 {
		// An unknown code on a successful status is not a refusal; leave it to
		// the generic rules instead of inventing a lock.
		return ErrorClassification{}, false
	}
	return ErrorClassification{
		ShouldFallback:  true,
		ModelScoped:     true,
		CooldownMs:      cooldownSec * 1000,
		NewBackoffLevel: backoffLevel,
	}, true
}

// FreePiRefusalMessage returns the sentence to show a client for a free-pi body,
// preferring the service's own wording (it is written for the person reading it:
// "this model is busy right now — try again in a few minutes, or switch models").
func FreePiRefusalMessage(body []byte) string {
	if refusal, ok := ParseFreePiRefusal(body); ok {
		return refusal.MessageText()
	}
	return ""
}
