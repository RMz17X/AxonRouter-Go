package oauth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestHandleOAuthDynamicGetMethodGate pins the GET dispatcher's method
// contract: actions that only exist on the POST side answer 405 naming the
// POST route, instead of the misleading 400 "Unknown action" a client sees
// when its POST was rewritten to a GET by following a redirect.
func TestHandleOAuthDynamicGetMethodGate(t *testing.T) {
	h := NewOAuthHandler(nil)

	tests := []struct {
		name       string
		method     string
		provider   string
		action     string
		body       string
		wantStatus int
		wantBody   string // substring that must appear in the response body
		notBody    string // substring that must NOT appear ("" = skip)
		wantAllow  string // expected Allow header ("" = skip)
	}{
		{
			name:       "GET device poll is 405 naming the static POST route",
			method:     http.MethodGet,
			provider:   "device",
			action:     "poll",
			wantStatus: http.StatusMethodNotAllowed,
			wantBody:   "POST /api/oauth/device/poll",
			notBody:    "Unknown action",
			wantAllow:  "POST",
		},
		{
			name:       "GET free-pi poll is 405 naming the generic POST route",
			method:     http.MethodGet,
			provider:   "free-pi",
			action:     "poll",
			wantStatus: http.StatusMethodNotAllowed,
			wantBody:   "POST /api/oauth/free-pi/poll",
			notBody:    "Unknown action",
			wantAllow:  "POST",
		},
		{
			name:       "GET device exchange is 405",
			method:     http.MethodGet,
			provider:   "device",
			action:     "exchange",
			wantStatus: http.StatusMethodNotAllowed,
			wantBody:   "POST /api/oauth/device/exchange",
			notBody:    "Unknown action",
			wantAllow:  "POST",
		},
		{
			name:       "GET device register-session is 405",
			method:     http.MethodGet,
			provider:   "device",
			action:     "register-session",
			wantStatus: http.StatusMethodNotAllowed,
			wantBody:   "POST /api/oauth/device/register-session",
			notBody:    "Unknown action",
			wantAllow:  "POST",
		},
		{
			name:       "GET device manual-code is 405",
			method:     http.MethodGet,
			provider:   "device",
			action:     "manual-code",
			wantStatus: http.StatusMethodNotAllowed,
			wantBody:   "POST /api/oauth/device/manual-code",
			notBody:    "Unknown action",
			wantAllow:  "POST",
		},
		{
			name:       "GET device bulk-jwt is 405",
			method:     http.MethodGet,
			provider:   "device",
			action:     "bulk-jwt",
			wantStatus: http.StatusMethodNotAllowed,
			wantBody:   "POST /api/oauth/device/bulk-jwt",
			notBody:    "Unknown action",
			wantAllow:  "POST",
		},
		{
			name:       "GET device bogus action stays 400 Unknown action",
			method:     http.MethodGet,
			provider:   "device",
			action:     "bogus-action",
			wantStatus: http.StatusBadRequest,
			wantBody:   "Unknown action",
		},
		{
			name:       "GET qoder authorize is the normal GET path, not an error",
			method:     http.MethodGet,
			provider:   "qoder",
			action:     "authorize",
			wantStatus: http.StatusOK,
			notBody:    "Unknown action",
		},
		{
			name:       "GET free-pi authorize reaches authorize, not the method gate",
			method:     http.MethodGet,
			provider:   "free-pi",
			action:     "authorize",
			wantStatus: http.StatusInternalServerError,
			wantBody:   "Unknown provider",
			notBody:    "Unknown action",
		},
		{
			name:       "POST device poll is untouched by the GET gate",
			method:     http.MethodPost,
			provider:   "device",
			action:     "poll",
			body:       `{}`,
			wantStatus: http.StatusBadRequest,
			wantBody:   "Missing device code",
			notBody:    "Unknown action",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var body *strings.Reader
			if tt.body != "" {
				body = strings.NewReader(tt.body)
			}
			var req *http.Request
			if body == nil {
				req = httptest.NewRequest(tt.method, "/api/oauth/"+tt.provider+"/"+tt.action, nil)
			} else {
				req = httptest.NewRequest(tt.method, "/api/oauth/"+tt.provider+"/"+tt.action, body)
			}
			req.SetPathValue("provider", tt.provider)
			req.SetPathValue("action", tt.action)
			rec := httptest.NewRecorder()
			switch tt.method {
			case http.MethodGet:
				h.HandleOAuthDynamicGet(rec, req)
			case http.MethodPost:
				h.HandleOAuthDynamicPost(rec, req)
			default:
				t.Fatalf("unsupported method %q", tt.method)
			}
			if rec.Code != tt.wantStatus {
				t.Fatalf("%s %s/%s = %d, want %d (body: %s)",
					tt.method, tt.provider, tt.action, rec.Code, tt.wantStatus, rec.Body.String())
			}
			if tt.wantBody != "" && !strings.Contains(rec.Body.String(), tt.wantBody) {
				t.Errorf("%s %s/%s body = %s, want it to contain %q",
					tt.method, tt.provider, tt.action, rec.Body.String(), tt.wantBody)
			}
			if tt.notBody != "" && strings.Contains(rec.Body.String(), tt.notBody) {
				t.Errorf("%s %s/%s body = %s, want it NOT to contain %q",
					tt.method, tt.provider, tt.action, rec.Body.String(), tt.notBody)
			}
			if tt.wantAllow != "" && rec.Header().Get("Allow") != tt.wantAllow {
				t.Errorf("%s %s/%s Allow = %q, want %q",
					tt.method, tt.provider, tt.action, rec.Header().Get("Allow"), tt.wantAllow)
			}
		})
	}
}
