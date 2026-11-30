package dashboard

import (
	"encoding/json/v2"
	"net/http"
	"strings"
	"time"

	"axonrouter/proxy/internal/handlerutil"
	"axonrouter/proxy/internal/models"
	"axonrouter/proxy/internal/providers"
)

// HandleFreePiDiagnose serves GET /api/providers/free-pi/diagnose — the endpoint
// that answers "which layer refused me?" with evidence instead of a guess.
//
// free-pi can answer 429 from three different places and the dashboard used to
// show the same "rate limited" sentence for all of them:
//
//  1. the sign-in endpoints, limited by the gateway's IP;
//  2. the chat lane, also per IP (hourly_ceiling, daily_cap, rolling_cap);
//  3. the gateway's own fallback, when every free-pi connection is already
//     parked ("all connections for this provider are rate-limited").
//
// This probe separates them: it reports the connection state the gateway holds,
// then calls GET /me and one one-token completion against a free seat, returning
// the upstream status and the refusal `code` verbatim.
func (h *DashboardHandler) HandleFreePiDiagnose(w http.ResponseWriter, r *http.Request) {
	if h.Repo == nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "database unavailable")
		return
	}
	conns, err := h.Repo.GetProviderConnections("free-pi", false)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if len(conns) == 0 {
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"provider":    "free-pi",
			"connections": []any{},
			"verdict":     "no connection is configured for free-pi",
		})
		return
	}

	wanted := strings.TrimSpace(r.URL.Query().Get("connectionId"))
	target := conns[0]
	for _, c := range conns {
		if wanted != "" && c.ID == wanted {
			target = c
			break
		}
	}

	out := map[string]any{
		"provider":    "free-pi",
		"connections": freePiConnectionState(conns),
		"probed":      target.ID,
	}
	token := freePiConnectionToken(target)
	if token == "" {
		out["verdict"] = "the connection carries no session token"
		handlerutil.WriteJSON(w, http.StatusOK, out)
		return
	}

	out["me"] = freePiDiagnoseMe(r, token)
	out["chat"] = freePiDiagnoseChat(r, token)
	out["verdict"] = freePiDiagnoseVerdict(out)
	handlerutil.WriteJSON(w, http.StatusOK, out)
}

// freePiConnectionState reports what the gateway itself believes about each
// connection: whether it is parked, and which seats carry a model lock.
func freePiConnectionState(conns []*models.ProviderConnection) []map[string]any {
	out := make([]map[string]any, 0, len(conns))
	for _, c := range conns {
		state := map[string]any{"id": c.ID}
		if c.Name != nil {
			state["name"] = *c.Name
		}
		state["active"] = c.IsActive != 0
		if c.Data != "" {
			var data map[string]any
			if json.Unmarshal([]byte(c.Data), &data) == nil {
				if until, ok := data["rateLimitedUntil"].(string); ok && until != "" {
					state["rateLimitedUntil"] = until
				}
				locks := make([]string, 0, 4)
				for k := range data {
					if strings.HasPrefix(k, "modelLock_") {
						locks = append(locks, strings.TrimPrefix(k, "modelLock_"))
					}
				}
				if len(locks) > 0 {
					state["modelLocks"] = locks
				}
			}
		}
		out = append(out, state)
	}
	return out
}

// freePiConnectionToken pulls the session JWT out of a stored connection.
func freePiConnectionToken(c *models.ProviderConnection) string {
	if c == nil || c.Data == "" {
		return ""
	}
	var data map[string]any
	if json.Unmarshal([]byte(c.Data), &data) != nil {
		return ""
	}
	for _, key := range []string{"apiKey", "accessToken"} {
		if v, ok := data[key].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// freePiDiagnoseMe probes the account endpoint: this is the call the Check button
// makes, and the one a lapsed token fails.
func freePiDiagnoseMe(r *http.Request, token string) map[string]any {
	status, _, body, err := usageGet(r.Context(), freePiMeURL, map[string]string{
		"Authorization": "Bearer " + token,
		"Accept":        "application/json",
	})
	if err != nil {
		return map[string]any{"status": 0, "error": err.Error()}
	}
	out := map[string]any{"status": status}
	out["body"] = truncateJSONText(body, 400)
	if refusal, ok := providers.ParseFreePiRefusal(body); ok {
		out["code"] = refusal.ErrorCode()
		out["message"] = refusal.MessageText()
	}
	return out
}

// freePiDiagnoseChat spends one token on a free seat. A 200 here proves the
// credential and the lane both work, which is what separates "free-pi throttled
// this IP" from "the gateway thinks every connection is parked".
func freePiDiagnoseChat(r *http.Request, token string) map[string]any {
	payload, _ := json.Marshal(map[string]any{
		"model":      "particle",
		"max_tokens": 1,
		"stream":     false,
		"messages": []map[string]any{
			{"role": "user", "content": "ping"},
		},
	})
	headers := map[string]string{
		"Authorization":    "Bearer " + token,
		"Content-Type":     "application/json",
		"Accept":           "application/json",
		"x-client-version": providers.FreePiClientVersion,
		"x-session-id":     providers.FreePiSessionID(),
		"x-ad-context":     "none",
	}
	started := time.Now()
	status, body, err := validateProbeDo(r.Context(), http.MethodPost, providers.FreePiChatURL, headers, payload)
	out := map[string]any{"model": "particle", "status": status, "ms": time.Since(started).Milliseconds()}
	if err != nil {
		out["error"] = err.Error()
		return out
	}
	out["body"] = truncateJSONText(body, 400)
	if refusal, ok := providers.ParseFreePiRefusal(body); ok {
		out["code"] = refusal.ErrorCode()
		out["message"] = refusal.MessageText()
	}
	return out
}

// freePiDiagnoseVerdict turns the two probes into the sentence an operator needs.
func freePiDiagnoseVerdict(out map[string]any) string {
	me, _ := out["me"].(map[string]any)
	chat, _ := out["chat"].(map[string]any)
	meStatus := intField(me, "status")
	chatStatus := intField(chat, "status")

	switch {
	case meStatus == http.StatusUnauthorized || meStatus == http.StatusForbidden:
		return "free-pi rejected the session token (GET /me). Paste a fresh token or sign in again."
	case meStatus >= 400:
		return "free-pi answered GET /me with an error; the account endpoint is the thing that failed."
	case chatStatus == http.StatusOK:
		return "healthy: the token works and the chat lane answered. If the dashboard still shows 429, it is the gateway's own fallback parking the connection — check the modelLocks and rateLimitedUntil above."
	case chatStatus == http.StatusTooManyRequests:
		code, _ := chat["code"].(string)
		switch code {
		case "hourly_ceiling", "daily_cap", "rolling_cap", "global_cap":
			return "free-pi is throttling the account or this gateway's IP (" + code + "). A different token on the same gateway IP will hit the same limit."
		case "":
			return "free-pi answered 429 without a code — this is the IP-level limiter, not the token, so a fresh token will not help until it clears."
		default:
			return "free-pi refused the seat with code " + code + " — that verdict is per model, the rest of the catalogue still works."
		}
	case chatStatus == 0:
		return "the chat probe could not reach free-pi at all (network or DNS), so the token was never tested."
	default:
		code, _ := chat["code"].(string)
		if code != "" {
			return "free-pi refused the seat with code " + code +
				" — that verdict is per model; the rest of the catalogue still works."
		}
		return "the chat probe failed with an unexplained status."
	}
}

func intField(m map[string]any, key string) int {
	if m == nil {
		return 0
	}
	switch v := m[key].(type) {
	case int:
		return v
	case float64:
		return int(v)
	}
	return 0
}

// truncateJSONText keeps the probe readable in the dashboard and bounded on the
// wire: an upstream body is only needed far enough to show the code and message.
func truncateJSONText(body []byte, limit int) string {
	text := strings.TrimSpace(string(body))
	if len(text) > limit {
		return text[:limit] + "…"
	}
	return text
}
