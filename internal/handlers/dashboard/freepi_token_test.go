package dashboard

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestHandleFreePiTokenConnectionRejects covers the three refusals this endpoint
// owes a caller before it ever writes a row: no token, a truncated token, and a
// token free-pi itself rejects. The /me probe is pointed at a local server, so
// the test makes no upstream call.
func TestHandleFreePiTokenConnectionRejects(t *testing.T) {
	me := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/me") {
			if r.Header.Get("Authorization") == "Bearer "+strings.Repeat("a", 40) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"handle":"someone","tier":"free"}`))
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":"unauthorized","message":"invalid token"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer me.Close()

	previous := freePiMeURL
	freePiMeURL = me.URL + "/me"
	t.Cleanup(func() { freePiMeURL = previous })

	h := &DashboardHandler{}
	tests := []struct {
		name     string
		body     string
		wantCode int
		wantText string
	}{
		{name: "empty body", body: `{}`, wantCode: http.StatusBadRequest, wantText: "missing token"},
		{name: "truncated token", body: `{"token":"abc"}`, wantCode: http.StatusBadRequest, wantText: "long JWT"},
		{
			name:     "token rejected by free-pi",
			body:     `{"token":"` + strings.Repeat("b", 40) + `"}`,
			wantCode: http.StatusBadRequest,
			wantText: "Invalid or expired",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/providers/free-pi/token", strings.NewReader(tt.body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			h.HandleFreePiTokenConnection(rec, req)
			if rec.Code != tt.wantCode {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, tt.wantCode, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), tt.wantText) {
				t.Fatalf("body = %s, want it to contain %q", rec.Body.String(), tt.wantText)
			}
		})
	}
}
