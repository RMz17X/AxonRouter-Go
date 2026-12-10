package dashboard

import (
	json "encoding/json/v2"
	"errors"
	"net/http"

	"axonrouter/proxy/internal/handlerutil"
)

// The HTTP surface of the MiniMax Code daily-reward claim lane. The sweep
// itself lives in claim_minimax_code.go; the credential renewal both share
// lives in claim_minimax_code_refresh.go.

// HandleClaimMiniMaxReward handles POST /api/usage/{connectionId}/minimax-claim.
func (h *DashboardHandler) HandleClaimMiniMaxReward(w http.ResponseWriter, r *http.Request) {
	connID := getURLParam(r, "connectionId")
	if connID == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing connectionId")
		return
	}

	conn, err := h.Repo.GetProviderConnectionByID(connID)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if conn == nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "connection not found")
		return
	}

	res := ClaimMiniMaxForConnection(r.Context(), h.Repo, conn)
	if res.Claimed || res.Status == "already_claimed" {
		invalidateClaimStatus(connID)
	}
	handlerutil.WriteJSON(w, http.StatusOK, res)
}

// HandleGetMiniMaxClaimStatus handles GET /api/usage/{connectionId}/minimax-claim.
func (h *DashboardHandler) HandleGetMiniMaxClaimStatus(w http.ResponseWriter, r *http.Request) {
	connID := getURLParam(r, "connectionId")
	if connID == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing connectionId")
		return
	}

	isForced := r.URL.Query().Get("force") == "1"
	if isForced {
		invalidateClaimStatus(connID)
	} else if cached, ok := cachedClaimStatus(connID); ok {
		handlerutil.WriteJSON(w, http.StatusOK, cached)
		return
	}

	// Fast path: if the ledger shows this connection already claimed today,
	// return claimed status immediately without an upstream HTTP round trip.
	// When force=1 is explicitly requested by operator, skip fast path to read upstream.
	if !isForced && h.Repo != nil {
		if claimed, dayNo, pts := h.Repo.MinimaxClaimedTodayWithPoints(connID); claimed {
			resp := MiniMaxSignInStatus{
				ConnectionID: connID,
				TodayStatus:  3,
				DayNo:        dayNo,
				Points:       pts,
				IsClaimed:    true,
			}
			storeClaimStatus(connID, resp)
			handlerutil.WriteJSON(w, http.StatusOK, resp)
			return
		}
	}

	conn, err := h.Repo.GetProviderConnectionByID(connID)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if conn == nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "connection not found")
		return
	}

	site, ok := resolveMiniMaxSite(conn.Provider)
	if !ok {
		writePlainError(w, http.StatusBadRequest, "Provider is not MiniMax")
		return
	}

	var data map[string]any
	if conn.Data != "" {
		_ = json.Unmarshal([]byte(conn.Data), &data)
	}
	_, _, psd := usageCreds(data)
	realUserID := firstNonEmptyStr(usageStr(psd["realUserID"]), usageStr(psd["real_user_id"]))

	// The status read renews a refused sign-in and retries once, so the
	// tracker stops reporting a claimable day the claim path cannot reach.
	auth := newMiniMaxClaimAuth(h.Repo, conn)
	if auth.accessToken() == "" {
		writePlainError(w, http.StatusBadRequest, "No access token found")
		return
	}
	auth.prepare(r.Context())

	status, err := miniMaxClaimCall(r.Context(), auth, func(access string) (miniMaxClaimStatus, error) {
		todayStatus, dayNo, pts, days, err := CheckMiniMaxSignInStatus(r.Context(), site, access, realUserID)
		if err != nil {
			return miniMaxClaimStatus{}, err
		}
		return miniMaxClaimStatus{todayStatus: todayStatus, dayNo: dayNo, points: pts, days: days}, nil
	})
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadGateway, err.Error())
		return
	}

	resp := MiniMaxSignInStatus{
		ConnectionID: connID,
		TodayStatus:  status.todayStatus,
		DayNo:        status.dayNo,
		Points:       status.points,
		IsClaimed:    status.todayStatus == 3,
		Days:         status.days,
	}
	if status.todayStatus == 3 && h.Repo != nil {
		_ = h.Repo.RecordMiniMaxClaimed(connID, status.dayNo, status.points)
	}
	storeClaimStatus(connID, resp)

	handlerutil.WriteJSON(w, http.StatusOK, resp)
}

// HandleClaimAllMiniMaxRewards handles POST /api/providers/minimax/claim-all.
func (h *DashboardHandler) HandleClaimAllMiniMaxRewards(w http.ResponseWriter, r *http.Request) {
	summary, results, err := ClaimAllMiniMaxConnections(r.Context(), h.Repo)
	if err != nil {
		if errors.Is(err, ErrMiniMaxClaimRunning) {
			handlerutil.WriteJSONError(w, http.StatusConflict, err.Error())
			return
		}
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	invalidateClaimStatus("")

	handlerutil.WriteJSON(w, http.StatusOK, MiniMaxClaimAllResponse{
		Success: true,
		Summary: summary,
		Results: results,
	})
}
