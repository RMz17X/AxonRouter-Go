package dashboard

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"axonrouter/proxy/internal/db"
	"axonrouter/proxy/internal/fetchgate"
	"axonrouter/proxy/internal/handlerutil"
	"axonrouter/proxy/internal/models"
)

var (
	miniMaxClaimMu      sync.Mutex
	miniMaxClaimRunning bool
)

// ErrMiniMaxClaimRunning reports that a claim sweep is already in flight.
// Returned rather than a bare errors.New so callers can test it with
// errors.Is instead of matching the message text.
var ErrMiniMaxClaimRunning = errors.New("claim process is already running")

// miniMaxClaimGate paces the sweep's upstream work: one slot per account,
// whatever that account needs — the credit read for one already claimed today,
// or the sign-in read plus the claim call for one that is due.
//
// A gate rather than a fixed sleep, and acquired before an account's work
// rather than after it: the previous shape paused only on the claim path, so
// on every sweep after the first (when every account is already claimed) the
// balance read fired back to back with no spacing at all — exactly the burst
// the pause existed to prevent. The first account of an idle sweep still pays
// nothing, because an idle gate opens immediately. The jitter keeps the pace
// from looking machine-exact; same shape as quotaFetchGate in usage.go.
var miniMaxClaimGate = fetchgate.New(350*time.Millisecond, 120*time.Millisecond)

// MiniMaxClaimResult holds the outcome of a claim attempt for one account.
type MiniMaxClaimResult struct {
	ConnectionID string `json:"connectionId"`
	Name         string `json:"name"`
	Provider     string `json:"provider"`
	Status       string `json:"status"` // "success", "already_claimed", "error", "skipped"
	Claimed      bool   `json:"claimed"`
	Points       int    `json:"points"`
	StreakDay    int    `json:"streakDay"`
	Message      string `json:"message"`
	Error        string `json:"error,omitempty"`
}

// MiniMaxClaimSummary aggregates batch claim results.
type MiniMaxClaimSummary struct {
	Total          int `json:"total"`
	Claimed        int `json:"claimed"`
	AlreadyClaimed int `json:"alreadyClaimed"`
	Errors         int `json:"errors"`
	Skipped        int `json:"skipped"`
	TotalPoints    int `json:"totalPoints"`
}

// MiniMaxClaimAllResponse represents the JSON response for bulk claim operations.
type MiniMaxClaimAllResponse struct {
	Success bool                 `json:"success"`
	Summary MiniMaxClaimSummary  `json:"summary"`
	Results []MiniMaxClaimResult `json:"results"`
}

// MiniMaxSignInStatus represents current check-in streak and today's status.
type MiniMaxSignInStatus struct {
	ConnectionID string `json:"connectionId"`
	TodayStatus  int    `json:"todayStatus"` // 2 = ready to claim, 3 = already claimed today, 1 = upcoming
	DayNo        int    `json:"dayNo"`
	Points       int    `json:"points"`
	IsClaimed    bool   `json:"isClaimed"`
	Days         []any  `json:"days,omitempty"`
}

// isMiniMaxTruthy parses boolean-like values from MiniMax API JSON.
func isMiniMaxTruthy(v any) bool {
	switch val := v.(type) {
	case bool:
		return val
	case int:
		return val != 0
	case int64:
		return val != 0
	case float64:
		return val != 0
	case string:
		s := strings.ToLower(strings.TrimSpace(val))
		return s == "true" || s == "1" || s == "yes"
	default:
		return false
	}
}

// CheckMiniMaxSignInStatus queries the check-in status for an account.
func CheckMiniMaxSignInStatus(ctx context.Context, site miniMaxCodeSite, access, userID string) (int, int, int, []any, error) {
	env, err := miniMaxCodeAccountCall(ctx, site, "/minimax-cloud/api/v1/signin/status", access, userID, nil, "minimax signin status")
	if err != nil {
		return 0, 0, 0, nil, err
	}
	data := nestedMap(env, "data")
	if data == nil {
		return 0, 0, 0, nil, errors.New("no data in signin status reply")
	}
	days, _ := data["days"].([]any)
	for _, raw := range days {
		day, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if isMiniMaxTruthy(day["is_today"]) {
			status := int(usageNum(day["status"], 0))
			dNo := int(usageNum(day["day_no"], 0))
			pts := int(usageNum(day["points"], 0))
			return status, dNo, pts, days, nil
		}
	}
	return 0, 0, 0, days, errors.New("today status not found in signin days")
}

// ClaimMiniMaxReward claims the daily checkin points on MiniMax Cloud.
func ClaimMiniMaxReward(ctx context.Context, site miniMaxCodeSite, access, userID string) (int, int, error) {
	env, err := miniMaxCodeAccountCall(ctx, site, "/minimax-cloud/api/v1/signin/claim", access, userID, map[string]any{}, "minimax signin claim")
	if err != nil {
		return 0, 0, err
	}
	data := nestedMap(env, "data")
	if data == nil {
		return 0, 0, errors.New("no data in signin claim reply")
	}
	points := int(usageNum(data["points"], 0))
	dayNo := int(usageNum(data["day_no"], 0))
	return points, dayNo, nil
}

// resolveMiniMaxSite maps the connection's provider to the corresponding mcode site.
func resolveMiniMaxSite(provider string) (miniMaxCodeSite, bool) {
	if site, ok := miniMaxCodeSites[provider]; ok {
		return site, true
	}
	if provider == "minimax" {
		return miniMaxCodeSites["minimax-code-global"], true
	}
	return miniMaxCodeSite{}, false
}

// ClaimMiniMaxForConnection executes status verification and claiming for a single connection.
func ClaimMiniMaxForConnection(ctx context.Context, repo *db.Repo, conn *models.ProviderConnection) MiniMaxClaimResult {
	connName := conn.ID
	if conn.Name != nil && *conn.Name != "" {
		connName = *conn.Name
	}

	res := MiniMaxClaimResult{
		ConnectionID: conn.ID,
		Name:         connName,
		Provider:     conn.Provider,
		Status:       "error",
	}

	// Fast path: if the ledger shows this connection already claimed today,
	// avoid the upstream call entirely.
	if repo != nil {
		if claimed, dayNo := repo.MinimaxClaimedToday(conn.ID); claimed {
			res.Status = "already_claimed"
			res.Claimed = false
			res.StreakDay = dayNo
			res.Message = fmt.Sprintf("Already claimed for today (Day %d)", dayNo)
			return res
		}
	}

	site, ok := resolveMiniMaxSite(conn.Provider)
	if !ok {
		res.Status = "skipped"
		res.Message = fmt.Sprintf("Provider %s is not a MiniMax Code provider", conn.Provider)
		return res
	}

	var data map[string]any
	if conn.Data != "" {
		_ = json.Unmarshal([]byte(conn.Data), &data)
	}
	accessToken, _, psd := usageCreds(data)
	if accessToken == "" {
		res.Message = "No access token found"
		res.Error = res.Message
		return res
	}

	realUserID := firstNonEmptyStr(usageStr(psd["realUserID"]), usageStr(psd["real_user_id"]))
	if realUserID == "" {
		who, err := miniMaxCodeIdentityOf(ctx, site, accessToken)
		if err == nil && who.realUserID != "" {
			realUserID = who.realUserID
		}
	}

	// 1. Check current check-in status
	todayStatus, dayNo, pts, _, err := CheckMiniMaxSignInStatus(ctx, site, accessToken, realUserID)
	if err != nil {
		res.Message = fmt.Sprintf("Failed to check status: %v", err)
		res.Error = err.Error()
		log.Printf("[minimax-claim] Account %s (%s): %s", connName, conn.ID, res.Message)
		return res
	}

	res.StreakDay = dayNo

	// Status 3 means already checked in today
	if todayStatus == 3 {
		if repo != nil {
			_ = repo.RecordMiniMaxClaimed(conn.ID, dayNo, pts)
		}
		res.Status = "already_claimed"
		res.Claimed = false
		res.Points = pts
		res.Message = fmt.Sprintf("Already claimed for today (Streak Day %d)", dayNo)
		log.Printf("[minimax-claim] Account %s (%s): Already claimed today (Day %d)", connName, conn.ID, dayNo)
		return res
	}

	// 2. Claim points
	claimedPts, claimedDay, claimErr := ClaimMiniMaxReward(ctx, site, accessToken, realUserID)
	if claimErr != nil {
		res.Status = "error"
		res.Message = fmt.Sprintf("Claim failed: %v", claimErr)
		res.Error = claimErr.Error()
		log.Printf("[minimax-claim] Account %s (%s): Claim failed: %v", connName, conn.ID, claimErr)
		return res
	}

	if claimedPts == 0 && pts > 0 {
		claimedPts = pts
	}
	if claimedDay == 0 && dayNo > 0 {
		claimedDay = dayNo
	}

	res.Status = "success"
	res.Claimed = true
	res.Points = claimedPts
	res.StreakDay = claimedDay
	res.Message = fmt.Sprintf("Successfully claimed %d points for Day %d!", claimedPts, claimedDay)

	if repo != nil {
		_ = repo.RecordMiniMaxClaimed(conn.ID, claimedDay, claimedPts)
	}

	// A successful claim just changed the account's balance, so any
	// credit-exhaustion lock written against the OLD balance is stale by
	// definition: without this, the 48h park outlived the very refill that
	// invalidates its premise, and the operator saw an account holding
	// credits sitting in cooldown with the claim button refusing it. Clear
	// the transient locks and the account rate-limit park; the durable
	// modelGone_* verdicts stay — a model the upstream disowned is not
	// resurrected by a top-up.
	if repo != nil {
		if err := repo.ClearConnectionModelLocks(ctx, conn.ID); err != nil {
			log.Printf("[minimax-claim] Account %s (%s): lock release after claim failed: %v", connName, conn.ID, err)
		} else {
			_ = repo.ClearConnectionRateLimit(conn.ID)
			log.Printf("[minimax-claim] Account %s (%s): released credit locks after claim (+%d pts)", connName, conn.ID, claimedPts)
		}
	}

	// Invalidate quota usage cache so the tracker shows fresh points immediately
	InvalidateUsageCache(conn.ID)

	log.Printf("[minimax-claim] Account %s (%s): Claimed %d points (Day %d)", connName, conn.ID, claimedPts, claimedDay)
	return res
}

// refreshMiniMaxBalance re-reads one connection's credits and stores the
// snapshot the video lane ranks by. Best-effort: a failure leaves the previous
// snapshot in place and never fails the claim sweep.
func refreshMiniMaxBalance(ctx context.Context, repo *db.Repo, conn *models.ProviderConnection) {
	if repo == nil || conn == nil {
		return
	}
	if conn.Provider != "minimax-code" && conn.Provider != "minimax-code-global" {
		return
	}
	var data map[string]any
	if conn.Data != "" {
		_ = json.Unmarshal([]byte(conn.Data), &data)
	}
	accessToken, _, psd := usageCreds(data)
	if accessToken == "" {
		return
	}
	res := fetchMiniMaxCodeUsage(ctx, conn.Provider, accessToken, psdStr(psd, "realUserID"))
	rememberMiniMaxBalance(repo, conn, res)
}

// ClaimAllMiniMaxConnections loops over all active MiniMax connections and claims rewards.
func ClaimAllMiniMaxConnections(ctx context.Context, repo *db.Repo) (MiniMaxClaimSummary, []MiniMaxClaimResult, error) {
	if repo == nil {
		return MiniMaxClaimSummary{}, nil, errors.New("repository not available")
	}

	miniMaxClaimMu.Lock()
	if miniMaxClaimRunning {
		miniMaxClaimMu.Unlock()
		return MiniMaxClaimSummary{}, nil, ErrMiniMaxClaimRunning
	}
	miniMaxClaimRunning = true
	miniMaxClaimMu.Unlock()

	defer func() {
		miniMaxClaimMu.Lock()
		miniMaxClaimRunning = false
		miniMaxClaimMu.Unlock()
	}()

	var allConns []*models.ProviderConnection
	seen := make(map[string]bool)

	for _, prov := range []string{"minimax-code-global", "minimax-code", "minimax"} {
		conns, err := repo.GetProviderConnections(prov, true)
		if err != nil {
			continue
		}
		for _, c := range conns {
			if c != nil && !seen[c.ID] {
				seen[c.ID] = true
				allConns = append(allConns, c)
			}
		}
	}

	summary := MiniMaxClaimSummary{
		Total: len(allConns),
	}
	results := make([]MiniMaxClaimResult, 0, len(allConns))

	// Fast pre-filter: read today's ledger in one batch query to skip
	// already-claimed accounts in memory, so they cost no claim call at all.
	// They still take a pacing slot, because their balance read is upstream
	// work and the burst this guards against spans every account, not only the
	// ones that claim.
	claimedMap := make(map[string]int)
	if repo != nil {
		claimedMap = repo.MinimaxClaimedTodayMap()
	}

	log.Printf("[minimax-claim] Starting check across %d active MiniMax connection(s) (%d already claimed today in ledger)...",
		len(allConns), len(claimedMap))

	for i, conn := range allConns {
		// Pacing slot first, before any upstream work for this account. The
		// gate's context error covers both the cancellation the old select
		// handled and the case where the caller gave up while queued.
		if err := miniMaxClaimGate.Acquire(ctx); err != nil {
			log.Printf("[minimax-claim] Aborted by context after %d accounts", i)
			return summary, results, err
		}

		connName := conn.ID
		if conn.Name != nil && *conn.Name != "" {
			connName = *conn.Name
		}

		// Refresh the credits snapshot for every account, including one that
		// already claimed today: the video lane ranks by this row, and claiming
		// points changes the balance.
		refreshMiniMaxBalance(ctx, repo, conn)

		// Instant fast-path: skip the claim call for accounts already claimed today.
		if dayNo, already := claimedMap[conn.ID]; already {
			summary.AlreadyClaimed++
			results = append(results, MiniMaxClaimResult{
				ConnectionID: conn.ID,
				Name:         connName,
				Provider:     conn.Provider,
				Status:       "already_claimed",
				Claimed:      false,
				StreakDay:    dayNo,
				Message:      fmt.Sprintf("Already claimed for today (Day %d)", dayNo),
			})
			continue
		}

		log.Printf("[minimax-claim] [%d/%d] Processing %s (%s)...", i+1, len(allConns), connName, conn.ID)

		res := ClaimMiniMaxForConnection(ctx, repo, conn)
		results = append(results, res)

		switch res.Status {
		case "success":
			summary.Claimed++
			summary.TotalPoints += res.Points
		case "already_claimed":
			summary.AlreadyClaimed++
		case "skipped":
			summary.Skipped++
		default:
			summary.Errors++
		}
	}

	log.Printf("[minimax-claim] Summary: %d total, %d newly claimed (%d pts), %d already claimed, %d errors",
		summary.Total, summary.Claimed, summary.TotalPoints, summary.AlreadyClaimed, summary.Errors)

	return summary, results, nil
}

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
	accessToken, _, psd := usageCreds(data)
	if accessToken == "" {
		writePlainError(w, http.StatusBadRequest, "No access token found")
		return
	}
	realUserID := firstNonEmptyStr(usageStr(psd["realUserID"]), usageStr(psd["real_user_id"]))

	todayStatus, dayNo, pts, days, err := CheckMiniMaxSignInStatus(r.Context(), site, accessToken, realUserID)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadGateway, err.Error())
		return
	}

	resp := MiniMaxSignInStatus{
		ConnectionID: connID,
		TodayStatus:  todayStatus,
		DayNo:        dayNo,
		Points:       pts,
		IsClaimed:    todayStatus == 3,
		Days:         days,
	}
	if todayStatus == 3 && h.Repo != nil {
		_ = h.Repo.RecordMiniMaxClaimed(connID, dayNo, pts)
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
