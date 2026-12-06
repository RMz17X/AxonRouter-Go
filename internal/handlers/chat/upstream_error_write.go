package chat

import (
	"context"
	"net/http"
	"strconv"

	"axonrouter/proxy/internal/handlerutil"
)

// UpstreamStatusHeader always carries the provider's own status, even when the
// body is masked. A dashboard probe reads it to say "HTTP 429 (relayed as 429)".
const UpstreamStatusHeader = "X-Axonrouter-Upstream-Status"

// WriteUpstreamFailure relays an upstream failure to the caller.
//
// Two audiences, two answers:
//   - client traffic (tools, SDKs) gets MaskClientFacingError's verdict. A 429 is
//     relayed as 429 with a short Retry-After so a client retries instead of
//     marking the account exhausted, and the body names no upstream internals.
//   - a dashboard diagnostic probe asks "what did the provider actually say?".
//     For it the upstream status and body go through verbatim, because masking
//     turns "model at capacity", "invalid api key" and "quota exhausted" into the
//     same sentence, and the operator cannot act on that.
//
// The probe is identified by a per-process token (handlerutil.IsDiagnosticRequest),
// so an external caller cannot ask for the raw body by sending a header.
func WriteUpstreamFailure(w http.ResponseWriter, ctx context.Context, ue *upstreamError, isCombo bool, rawRetryAfter string) {
	if ue == nil {
		http.Error(w, `{"error":{"message":"upstream failed without a status"}}`, http.StatusBadGateway)
		return
	}

	w.Header().Set(UpstreamStatusHeader, strconv.Itoa(ue.StatusCode))

	if handlerutil.IsDiagnosticContext(ctx) {
		if rawRetryAfter != "" {
			w.Header().Set("Retry-After", rawRetryAfter)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(ue.StatusCode)
		if len(ue.Body) > 0 {
			_, _ = w.Write(ue.Body)
			return
		}
		_, _ = w.Write([]byte(`{"error":{"message":"upstream failed without a body"}}`))
		return
	}

	masked := relayOrMask(ue, rawRetryAfter, isCombo)
	if masked.RetryAfter != "" {
		w.Header().Set("Retry-After", masked.RetryAfter)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(masked.StatusCode)
	_, _ = w.Write(masked.Body)
}

// relayOrMask decides what the client is told about a failure: a classified
// verdict goes out exactly as the provider lane wrote it, everything else takes
// the mask.
//
// The mask exists so an upstream's own words never reach a client that would read
// them as its own fault, and it answers every refusal with the same generic,
// retryable sentence. A lane that classified the refusal has already written for
// that audience, so masking it again erases the one detail the client and the
// operator both need. See proxy.UpstreamError.Classified.
func relayOrMask(ue *upstreamError, rawRetryAfter string, isCombo bool) MaskedClientError {
	if ue == nil {
		return MaskedClientError{
			StatusCode: http.StatusBadGateway,
			Body:       []byte(`{"error":{"message":"upstream failed without a status"}}`),
		}
	}
	if !ue.Classified {
		return MaskClientFacingError(ue.StatusCode, ue.Body, rawRetryAfter, isCombo)
	}
	return MaskedClientError{
		StatusCode: ue.StatusCode,
		Body:       ue.Body,
		RetryAfter: classifiedRetryAfter(ue.StatusCode, rawRetryAfter),
	}
}

// classifiedRetryAfter is the wait published beside a classified verdict. A
// rate-limit verdict is retryable, so it carries the upstream's own wait clamped
// to what clients accept, or one second. Any other status carries none: a
// Retry-After on a credential refusal only invites a retry that cannot succeed.
func classifiedRetryAfter(status int, rawRetryAfter string) string {
	if status != http.StatusTooManyRequests {
		return ""
	}
	if secs := handlerutil.ClampedRetryAfter(rawRetryAfter); secs != "" {
		return secs
	}
	return "1"
}
