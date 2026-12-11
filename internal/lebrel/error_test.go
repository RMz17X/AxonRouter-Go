package lebrel

import (
	"errors"
	"net/http"
	"testing"
)

// A model the upstream does not carry must be recognized as a MODEL
// failure, whatever status the upstream used to say so.
//
// lebrel.ai answers `model_not_allowed` with HTTP 400. A status gate would
// never match, and the refusal would be treated as an account failure: every
// account in the pool gets locked for a model the free endpoint simply does
// not carry, and the model is never parked, so the router retries it
// forever.
func TestModelRefusalIsRecognizedWhateverTheStatus(t *testing.T) {
	tests := []struct {
		name       string
		statusCode int
		code       string
		message    string
		body       string
		wantModel  bool
	}{
		{
			name:       "the upstream's own 400",
			statusCode: http.StatusBadRequest,
			code:       "model_not_allowed",
			message:    "model_not_allowed",
			wantModel:  true,
		},
		{
			name:       "the 400 carries the marker in the body only",
			statusCode: http.StatusBadRequest,
			body:       `{"error":{"code":"model_not_allowed","message":"not available"}}`,
			wantModel:  true,
		},
		{
			name:       "the upstream says it in words",
			statusCode: http.StatusBadRequest,
			message:    "model not allowed",
			wantModel:  true,
		},
		{
			name:       "a 404 is still a model refusal",
			statusCode: http.StatusNotFound,
			code:       "model_not_allowed",
			wantModel:  true,
		},
		{
			name:       "a session refusal is not a model refusal",
			statusCode: http.StatusUnauthorized,
			message:    "unauthorized",
			wantModel:  false,
		},
		{
			name:       "an ordinary failure is not a model refusal",
			statusCode: http.StatusBadGateway,
			message:    "upstream exploded",
			wantModel:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := &UpstreamError{
				StatusCode: tt.statusCode,
				Code:       tt.code,
				Message:    tt.message,
				Body:       []byte(tt.body),
			}
			if got := errors.Is(err, ErrModelNotAllowed); got != tt.wantModel {
				t.Errorf("errors.Is(ErrModelNotAllowed) = %v, want %v", got, tt.wantModel)
			}
		})
	}
}

// A model refusal and a session refusal are different problems, and the
// upstream's own text decides which one it is.
func TestModelAndSessionRefusalsStayApart(t *testing.T) {
	model := &UpstreamError{StatusCode: http.StatusBadRequest, Code: "model_not_allowed"}
	session := &UpstreamError{StatusCode: http.StatusUnauthorized, Message: "unauthorized"}

	if !errors.Is(model, ErrModelNotAllowed) {
		t.Error("the model refusal was not recognized")
	}
	if errors.Is(model, ErrSessionExpired) {
		t.Error("the model refusal was read as a session refusal")
	}
	if !errors.Is(session, ErrSessionExpired) {
		t.Error("the session refusal was not recognized")
	}
	if errors.Is(session, ErrModelNotAllowed) {
		t.Error("the session refusal was read as a model refusal")
	}
}
