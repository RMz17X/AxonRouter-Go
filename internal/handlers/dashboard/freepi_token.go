package dashboard

import (
	"encoding/json/v2"
	"io"
	"net/http"
	"strings"

	"axonrouter/proxy/internal/handlerutil"
	"axonrouter/proxy/internal/providers"
)

// HandleFreePiTokenConnection serves POST /api/providers/free-pi/token — the
// paste-a-token door.
//
// free-pi's own sign-in endpoints rate-limit by IP ("Too many attempts"), and an
// operator whose CLI is already signed in has the session token on disk, so the
// gateway needs a path that stores that token without driving the sign-in flow at
// all. The token is the same credential the flow mints: a freepi.ai session JWT
// sent as a bearer.
//
// The token is probed against GET /me before anything is written, so a stale or
// mistyped JWT comes back as a sentence with no dead row behind it. Storage then
// reuses POST /api/connections, which owns the row shape, the default name
// (free-pi, free-pi 2, …) and the priority slot.
func (h *DashboardHandler) HandleFreePiTokenConnection(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	defer r.Body.Close()

	var req struct {
		Token string `json:"token"`
		Name  string `json:"name"`
	}
	if len(body) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
	}
	token := strings.TrimSpace(req.Token)
	if token == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing token")
		return
	}
	// A freepi.ai session JWT is long; anything shorter is a truncated copy, and
	// probing the service with it only wastes a round trip.
	if len(token) < 32 {
		handlerutil.WriteJSONError(w, http.StatusBadRequest,
			"that does not look like a free-pi session token — it is a long JWT")
		return
	}

	cfg, ok := providers.KnownProviders["free-pi"]
	if !ok {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "free-pi provider is not registered")
		return
	}
	outcome := validateFreePi(r.Context(), cfg, token)
	if !outcome.valid {
		msg := outcome.message
		if msg == "" {
			msg = "free-pi rejected this token"
		}
		handlerutil.WriteJSONError(w, http.StatusBadRequest, msg)
		return
	}

	payload, _ := json.Marshal(map[string]any{
		"provider": "free-pi",
		"authType": "apikey",
		"name":     strings.TrimSpace(req.Name),
		"apiKey":   token,
	})
	cloned := r.WithContext(r.Context())
	cloned.Body = io.NopCloser(strings.NewReader(string(payload)))
	cloned.ContentLength = int64(len(payload))
	h.HandleCreateConnection(w, cloned)
}
