package proxy

import (
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSSECopy_PreservesFreePiInbandEnvelope(t *testing.T) {
	payload := `{"error":{"code":"model_at_capacity","message":"busy right now","type":"free_pi_error"},"retry_after_seconds":90}`
	t.Run("error event followed by DONE", func(t *testing.T) {
		stream := "data: " + payload + "\n\ndata: [DONE]\n\n"
		rec := httptest.NewRecorder()
		err := SSECopy(rec, strings.NewReader(stream), nil, nil)
		var ue *UpstreamError
		if !errors.As(err, &ue) {
			t.Fatalf("expected *UpstreamError, got %T: %v", err, err)
		}
		if string(ue.Body) != payload {
			t.Fatalf("UpstreamError.Body = %s, want raw payload %s", ue.Body, payload)
		}
	})

	t.Run("error event followed by EOF", func(t *testing.T) {
		stream := "data: " + payload + "\n\n"
		rec := httptest.NewRecorder()
		err := SSECopy(rec, strings.NewReader(stream), nil, nil)
		var ue *UpstreamError
		if !errors.As(err, &ue) {
			t.Fatalf("expected *UpstreamError, got %T: %v", err, err)
		}
		if string(ue.Body) != payload {
			t.Fatalf("UpstreamError.Body = %s, want raw payload %s", ue.Body, payload)
		}
	})
}
