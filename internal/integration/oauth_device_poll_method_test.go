//go:build integration

package integration

import (
	"net/http"
	"strings"
	"testing"
)

// TestDevicePollMethodGate pins the routing of the device poll endpoint
// through the real router: POST /api/oauth/device/poll still reaches the
// static device handler, and a GET on the same path — what a POST becomes
// when a client follows a redirect — answers 405 naming the POST route
// instead of the misleading 400 "Unknown action" from the generic
// dispatcher.
func TestDevicePollMethodGate(t *testing.T) {
	env := newEnv(t)

	t.Run("POST reaches the static device handler", func(t *testing.T) {
		res := env.PostOp(t, "/api/oauth/device/poll", map[string]any{
			"provider": "free-pi",
		})
		if res.Status != http.StatusBadRequest {
			t.Fatalf("POST /api/oauth/device/poll = %d, want 400 (body: %s)", res.Status, truncate(res.Body))
		}
		if !strings.Contains(string(res.Body), "missing device_code") {
			t.Fatalf("POST /api/oauth/device/poll body = %s, want it to report missing device_code", truncate(res.Body))
		}
		if strings.Contains(string(res.Body), "Unknown action") {
			t.Fatalf("POST /api/oauth/device/poll body = %s, must not be the generic dispatcher's Unknown action", truncate(res.Body))
		}
	})

	t.Run("GET answers 405, not 400 Unknown action", func(t *testing.T) {
		res := env.GetOp(t, "/api/oauth/device/poll")
		if res.Status != http.StatusMethodNotAllowed {
			t.Fatalf("GET /api/oauth/device/poll = %d, want 405 (body: %s)", res.Status, truncate(res.Body))
		}
		if !strings.Contains(string(res.Body), "POST /api/oauth/device/poll") {
			t.Fatalf("GET /api/oauth/device/poll body = %s, want it to name the POST route", truncate(res.Body))
		}
		if strings.Contains(string(res.Body), "Unknown action") {
			t.Fatalf("GET /api/oauth/device/poll body = %s, must not answer Unknown action", truncate(res.Body))
		}
	})
}
