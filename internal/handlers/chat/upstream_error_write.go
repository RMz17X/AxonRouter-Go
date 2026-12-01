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

	masked := MaskClientFacingError(ue.StatusCode, ue.Body, rawRetryAfter, isCombo)
	if masked.RetryAfter != "" {
		w.Header().Set("Retry-After", masked.RetryAfter)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(masked.StatusCode)
	_, _ = w.Write(masked.Body)
}
