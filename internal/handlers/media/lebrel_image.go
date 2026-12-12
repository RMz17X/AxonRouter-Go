package media

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	json "encoding/json/v2"

	"axonrouter/proxy/internal/handlers/chat"
	"axonrouter/proxy/internal/handlerutil"
	"axonrouter/proxy/internal/models"
	"axonrouter/proxy/internal/providers"
	"axonrouter/proxy/internal/proxy"
	"axonrouter/proxy/internal/proxy/executor"
)

// The native Lebrel picture lane.
//
// lebrel.ai serves a free picture endpoint next to its encrypted chat one, and
// the gateway's native connection owns the session accounts that spend the
// allowance. The media handler resolves the connection, hands the turn to the
// executor's picture rotation, and answers in the OpenAI images shape every
// other image lane uses.
//
// Only a NATIVE connection is served here. A bridge connection is unchanged:
// handleLebrelImage reports that it did not handle the request and the generic
// OpenAI-compatible forward dials the bridge, exactly as it did before this
// lane existed.

// isImageEndpoint reports whether an endpoint is one of the OpenAI images
// routes.
func isImageEndpoint(endpoint string) bool {
	return endpoint == "/v1/images/generations" || endpoint == "/images/generations" ||
		endpoint == "/v1/images/edits" || endpoint == "/images/edits"
}

// handleLebrelImage serves /v1/images/generations for a native lebrel
// connection.
//
// It reports whether it handled the request. `false` means the request belongs
// to the bridge path and the caller must fall through to the generic forward.
//
// The ROTATION mirrors the antigravity image lane: the accounts are rows now,
// and one row is one session account, so a request that the account cannot
// answer must roll to the next account instead of failing. The loop excludes
// the row it just tried, so a broken account is visited once per request and
// the next account serves.
func (h *MediaHandler) handleLebrelImage(w http.ResponseWriter, r *http.Request, body []byte, modelInfo *chat.ModelInfo, endpoint string) (bool, error) {
	if modelInfo == nil {
		return false, nil
	}
	provider := providers.ResolveAlias(modelInfo.Provider)
	if provider != providers.LebrelID {
		return false, nil
	}
	// The upstream's free picture endpoint generates from a prompt only; it
	// has no image input. Refusing here is honest, and it keeps the request
	// from being served as a generation the caller did not ask for.
	if endpoint == "/v1/images/edits" || endpoint == "/images/edits" {
		return true, &proxy.UpstreamError{
			StatusCode: http.StatusBadRequest,
			Body:       []byte(`{"error":{"code":"image_edits_unsupported","message":"lebrel's free picture endpoint generates from a prompt; it cannot edit an input image"}}`),
		}
	}

	var req struct {
		Prompt string `json:"prompt"`
		Model  string `json:"model"`
		N      int    `json:"n"`
		Size   string `json:"size"`
		Seed   int    `json:"seed"`
	}
	_ = json.Unmarshal(body, &req)
	if req.Prompt == "" {
		return true, fmt.Errorf("missing required field: prompt")
	}
	n := req.N
	if n < 1 {
		n = 1
	}
	if n > 4 {
		n = 4
	}

	// The pinned account travels through modelInfo; the direct path reads it
	// from the request header, exactly like the antigravity lane.
	pinned := modelInfo.ConnectionID
	if pinned == "" {
		pinned = lebrelImagePinnedConnectionID(r)
	}
	usePinned := pinned != ""

	var excludeIDs []string
	var lastErr error
	for {
		conn, connData, err := h.ChatH.GetBestConnectionWithContext(r.Context(), provider, pinned, excludeIDs, modelInfo.Model)
		if err != nil || conn == nil || connData == nil {
			if lastErr != nil {
				return true, lastErr
			}
			// No connection at all: leave the diagnosis to the generic
			// path, which reports the missing connection the way it always
			// has.
			return false, nil
		}
		if !executor.NativeLebrelEnabled(connData.ProviderSpecificData) {
			// A bridge connection: the generic forward serves it untouched.
			return false, nil
		}
		attemptErr := h.tryLebrelImageConn(w, r, conn, connData, req.Prompt, req.Size, req.Seed, n)
		if attemptErr == nil {
			return true, nil
		}
		lastErr = attemptErr
		if usePinned {
			// A pinned account is pinned: the caller asked for that
			// account, so the request fails rather than being served by
			// another one.
			return true, lastErr
		}
		excludeIDs = append(excludeIDs, conn.ID)
	}
}

// lebrelImagePinnedConnectionID reads the pinned account from the request
// headers.
func lebrelImagePinnedConnectionID(r *http.Request) string {
	if id := r.Header.Get("x-connection-id"); id != "" {
		return id
	}
	return r.Header.Get("x-provider-connection-id")
}

// tryLebrelImageConn generates the pictures on one account and writes the
// answer.
//
// The account's picture allowance is separate from its chat allowance: an
// account with no pictures left can still serve its full 20 chat turns. So
// the rotation that failed on a chat turn does not apply here — the
// executor's own picture rotation picks the account that still has pictures
// left.
func (h *MediaHandler) tryLebrelImageConn(w http.ResponseWriter, r *http.Request,
	conn *models.ProviderConnection, connData *chat.ConnectionData,
	prompt, size string, seed, n int) error {
	client, err := h.ChatH.GetClientForConnection(connData)
	if err != nil {
		return err
	}
	execReq := &executor.Request{
		Ctx:          r.Context(),
		Client:       client,
		Provider:     providers.LebrelID,
		ConnectionID: conn.ID,
		ConnData:     connData.ProviderSpecificData,
	}
	if h.Repo != nil {
		execReq.ConnUpdater = h.Repo
	}

	data := make([]map[string]any, 0, n)
	for i := 0; i < n; i++ {
		result, err := executor.GenerateLebrelImage(execReq, prompt, size, seed)
		if err != nil {
			return executor.LebrelImageUpstreamError(err)
		}
		entry := map[string]any{"b64_json": result.B64}
		if result.Mime != "" {
			entry["mime_type"] = result.Mime
		}
		if result.Width > 0 && result.Height > 0 {
			entry["width"] = result.Width
			entry["height"] = result.Height
		}
		if result.Seed > 0 {
			entry["seed"] = result.Seed
		}
		data = append(data, entry)
	}

	if h.Repo != nil {
		_ = h.Repo.UpdateConnectionLastUsed(conn.ID)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	out, err := json.Marshal(map[string]any{"created": time.Now().Unix(), "data": data})
	if err != nil {
		return err
	}
	_, _ = w.Write(out)
	return nil
}

// writeLebrelImageError answers a picture-lane failure with the status and
// body the executor chose.
func writeLebrelImageError(w http.ResponseWriter, err error) {
	var upstreamErr *proxy.UpstreamError
	if errors.As(err, &upstreamErr) {
		status := upstreamErr.StatusCode
		if status == 0 {
			status = http.StatusBadGateway
		}
		body := upstreamErr.Body
		if len(body) == 0 {
			body = []byte(fmt.Sprintf(`{"error":{"code":"lebrel_image_error","message":%q}}`, err.Error()))
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(body)
		return
	}
	handlerutil.WriteJSONError(w, http.StatusBadGateway, err.Error())
}
