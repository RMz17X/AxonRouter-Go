package handlerutil

import (
	"net/http/httptest"
	"testing"
)

func TestIsDiagnosticRequest(t *testing.T) {
	tests := []struct {
		name   string
		header string
		want   bool
	}{
		{name: "no header", header: "", want: false},
		{name: "wrong token", header: "not-the-token", want: false},
		{name: "truncated token", header: DiagnosticToken()[:8], want: false},
		{name: "the process token", header: DiagnosticToken(), want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
			if tt.header != "" {
				r.Header.Set(DiagnosticRequestHeader, tt.header)
			}
			if got := IsDiagnosticRequest(r); got != tt.want {
				t.Fatalf("IsDiagnosticRequest() = %v, want %v", got, tt.want)
			}
		})
	}

	if IsDiagnosticRequest(nil) {
		t.Fatal("nil request must not be diagnostic")
	}
}
