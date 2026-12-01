package handlerutil

import (
	"context"
	"crypto/subtle"
	"net/http"

	"github.com/google/uuid"
)

// DiagnosticRequestHeader marks a request as an internal dashboard probe. The
// value is a per-process random token, not a constant: the header decides whether
// an upstream failure is relayed verbatim or masked, so an external caller must
// not be able to set it and read the raw upstream body.
const DiagnosticRequestHeader = "X-Axonrouter-Diagnostic"

var diagnosticToken = uuid.NewString()

// DiagnosticToken is the value an in-process probe sends. Only code running in
// this process can know it.
func DiagnosticToken() string { return diagnosticToken }

// IsDiagnosticRequest reports whether r came from a probe holding this process's
// token. Plain loopback is not enough: behind a tunnel every request arrives from
// the proxy's local address.
func IsDiagnosticRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	got := r.Header.Get(DiagnosticRequestHeader)
	if got == "" || len(got) != len(diagnosticToken) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(diagnosticToken)) == 1
}

// diagnosticContextKey carries the probe marker into layers that no longer hold
// the *http.Request (the chat handlers dispatch with a context, not a request).
type diagnosticContextKey struct{}

// MarkDiagnostic records that this request is a dashboard probe.
func MarkDiagnostic(ctx context.Context) context.Context {
	return context.WithValue(ctx, diagnosticContextKey{}, true)
}

// IsDiagnosticContext reports whether ctx was marked by MarkDiagnostic.
func IsDiagnosticContext(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	marked, _ := ctx.Value(diagnosticContextKey{}).(bool)
	return marked
}
