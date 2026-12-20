package handlers

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	json "encoding/json/v2"

	"axonrouter/proxy/internal/db"
	"axonrouter/proxy/internal/db/dbtest"
)

// The Usage page compares the selected period against the period immediately
// before it, so a leaked key or a runaway account shows up as a delta rather
// than as a number nobody reads twice.
//
// The suite runs against a real PostgreSQL schema (internal/db/dbtest), not a
// mock: the comparison reads the ledger through the production queries, and a
// mock would prove nothing about the bounds that actually run.

// setupCompareEnv provisions a throwaway PostgreSQL schema with the real core
// schema and returns a repo over it.
func setupCompareEnv(t *testing.T) *db.Repo {
	t.Helper()
	// Both window caches are process-global, so a window folded by one test
	// is still served to the next one. A cold cache per test is what the
	// handler would see on a fresh process.
	resetUsageWindowCache()
	resetComparisonWindowCache()
	t.Cleanup(resetUsageWindowCache)
	t.Cleanup(resetComparisonWindowCache)
	conn, _, cleanup, err := dbtest.NewSchemaHandle("compare")
	if err != nil {
		if errors.Is(err, dbtest.ErrNoDatabase) {
			t.Skipf("skipping database-backed test: %v", err)
		}
		t.Fatalf("provision test database: %v", err)
	}
	t.Cleanup(cleanup)
	if err := db.EnsureCoreSchema(conn); err != nil {
		t.Fatalf("ensure core schema: %v", err)
	}
	return db.NewRepo(conn)
}

// seedRowAt writes one usageHistory row at a given instant.
func seedRowAt(t *testing.T, repo *db.Repo, at time.Time, model string, prompt, completion int) {
	t.Helper()
	rec := db.UsageHistoryRecord{
		Timestamp:        at.UTC().Format(time.RFC3339),
		Provider:         "openai",
		Model:            model,
		ConnectionID:     "conn-1",
		APIKey:           "sk-upstream-aaaaaaaaaaaa-bbbb",
		ClientKey:        "sk-8b71f86e0a1f2fb5-nhz496-cfa1c800",
		Endpoint:         "/v1/chat/completions",
		PromptTokens:     prompt,
		CompletionTokens: completion,
		Cost:             0.5,
		Status:           "success",
		Tokens:           "{}",
		Meta:             "{}",
	}
	if err := repo.InsertUsageHistoryBatch([]db.UsageHistoryRecord{rec}); err != nil {
		t.Fatalf("insert usage history at %s: %v", at, err)
	}
}

// statsWithCompare reads the stats response for a period and returns it.
func statsWithCompare(t *testing.T, repo *db.Repo, query string) UsageStatsResponse {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/usage/stats?"+query, nil)
	HandleUsageStats(repo)(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
	}
	var resp UsageStatsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return resp
}

// statsBody returns the raw response body, for the assertions about the wire
// shape rather than about the decoded struct.
func statsBody(t *testing.T, repo *db.Repo, query string) string {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/usage/stats?"+query, nil)
	HandleUsageStats(repo)(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
	}
	return rec.Body.String()
}

// The comparison is absent unless the caller asks for it: an existing client
// must keep getting exactly the response it always got.
func TestUsageStats_CompareAbsentWithoutParam(t *testing.T) {
	repo := setupCompareEnv(t)
	seedRowAt(t, repo, time.Now().Add(-2*time.Hour), "gpt-5.5", 100, 50)

	body := statsBody(t, repo, "period=24h&views=provider")
	if strings.Contains(body, "previous") {
		t.Fatalf("response carries a previous field: %s", body)
	}
	resp := statsWithCompare(t, repo, "period=24h&views=provider")
	if resp.Previous != nil {
		t.Fatalf("previous = %+v, want nil when compare is not requested", resp.Previous)
	}
}

// The `all` period has no predecessor, so it never carries a comparison — not
// even when the caller asks for one.
func TestUsageStats_AllOmitsPrevious(t *testing.T) {
	repo := setupCompareEnv(t)
	seedRowAt(t, repo, time.Now().Add(-2*time.Hour), "gpt-5.5", 100, 50)

	body := statsBody(t, repo, "period=all&compare=previous&views=provider")
	if strings.Contains(body, "previous") {
		t.Fatalf("response carries a previous field for the unbounded period: %s", body)
	}
	resp := statsWithCompare(t, repo, "period=all&compare=previous&views=provider")
	if resp.Previous != nil {
		t.Fatalf("previous = %+v, want nil for the unbounded period", resp.Previous)
	}
}

// The two windows of a sliding comparison must not share an instant: the
// current window owns [now-24h, now) and the comparison owns
// [now-48h, now-24h), so a row that lands exactly on the seam belongs to
// the current period and to the comparison never. A row counted in both
// would make the delta meaningless.
func TestUsageStats_CompareWindowsDoNotOverlap(t *testing.T) {
	repo := setupCompareEnv(t)
	now := time.Now()

	// A row exactly on the seam: 24 hours ago. The current window owns it
	// (its start is inclusive), so the comparison must not.
	seedRowAt(t, repo, now.Add(-24*time.Hour), "gpt-5.5", 1000, 1000)
	// A row just inside the comparison: 25 hours ago.
	seedRowAt(t, repo, now.Add(-25*time.Hour), "gpt-5.5", 10, 5)

	resp := statsWithCompare(t, repo, "period=24h&compare=previous&views=provider")
	if resp.Previous == nil {
		t.Fatal("previous = nil, want the aggregate of the 24h before")
	}
	if resp.TotalRequests != 1 {
		t.Fatalf("totalRequests = %d, want 1 (the seam row is the current window's)", resp.TotalRequests)
	}
	if resp.Previous.TotalRequests != 1 {
		t.Fatalf("previous.totalRequests = %d, want 1 (the seam row must not be in both)", resp.Previous.TotalRequests)
	}
	if resp.Previous.TotalPromptTokens != 10 {
		t.Fatalf("previous.totalPromptTokens = %d, want 10 (the seam row is not the previous window's)", resp.Previous.TotalPromptTokens)
	}
}

// A sliding window compares against the same-length window immediately
// before it: the rows in the last 24 hours are the current period, the rows
// in the 24 hours before those are the comparison.
func TestUsageStats_Compare24hWindow(t *testing.T) {
	repo := setupCompareEnv(t)
	now := time.Now()

	// Current window: two rows, 3 hours and 2 hours ago.
	seedRowAt(t, repo, now.Add(-3*time.Hour), "gpt-5.5", 100, 50)
	seedRowAt(t, repo, now.Add(-2*time.Hour), "gpt-5.5", 100, 50)
	// Previous window: two rows, 26 and 25 hours ago.
	seedRowAt(t, repo, now.Add(-26*time.Hour), "gpt-5.5", 10, 5)
	seedRowAt(t, repo, now.Add(-25*time.Hour), "gpt-5.5", 10, 5)
	// Outside both windows: 50 hours ago.
	seedRowAt(t, repo, now.Add(-50*time.Hour), "gpt-5.5", 1000, 1000)

	resp := statsWithCompare(t, repo, "period=24h&compare=previous&views=provider")
	if resp.Previous == nil {
		t.Fatal("previous = nil, want the aggregate of the 24h before")
	}
	if resp.TotalRequests != 2 {
		t.Fatalf("totalRequests = %d, want 2 (the current window)", resp.TotalRequests)
	}
	if resp.Previous.TotalRequests != 2 {
		t.Fatalf("previous.totalRequests = %d, want 2 (the window before)", resp.Previous.TotalRequests)
	}
	if resp.Previous.TotalPromptTokens != 20 {
		t.Fatalf("previous.totalPromptTokens = %d, want 20", resp.Previous.TotalPromptTokens)
	}
	if resp.Previous.TotalCompletionTokens != 10 {
		t.Fatalf("previous.totalCompletionTokens = %d, want 10", resp.Previous.TotalCompletionTokens)
	}
	if len(resp.Previous.ByProvider) != 1 {
		t.Fatalf("previous.byProvider = %+v, want one provider", resp.Previous.ByProvider)
	}
}

// `today` compares against yesterday's same elapsed span: the rows from
// yesterday's midnight to this time yesterday.
func TestUsageStats_CompareTodayWindow(t *testing.T) {
	repo := setupCompareEnv(t)
	now := time.Now()

	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	yesterday := today.Add(-24 * time.Hour)

	// Current window: 30 minutes ago.
	seedRowAt(t, repo, now.Add(-30*time.Minute), "gpt-5.5", 100, 50)
	// Previous window: 30 minutes before this time yesterday.
	seedRowAt(t, repo, yesterday.Add(now.Sub(today)-30*time.Minute), "gpt-5.5", 40, 20)
	// Outside both windows: two days ago.
	seedRowAt(t, repo, now.Add(-48*time.Hour), "gpt-5.5", 1000, 1000)

	resp := statsWithCompare(t, repo, "period=today&compare=previous&views=provider")
	if resp.Previous == nil {
		t.Fatal("previous = nil, want yesterday's same elapsed span")
	}
	if resp.TotalRequests != 1 {
		t.Fatalf("totalRequests = %d, want 1 (today)", resp.TotalRequests)
	}
	if resp.Previous.TotalRequests != 1 {
		t.Fatalf("previous.totalRequests = %d, want 1 (yesterday's elapsed span)", resp.Previous.TotalRequests)
	}
	if resp.Previous.TotalPromptTokens != 40 {
		t.Fatalf("previous.totalPromptTokens = %d, want 40", resp.Previous.TotalPromptTokens)
	}
}

// A daily window reads the newest N daily rows, so its comparison is the N
// rows before those — the seven days before the seven days on screen.
func TestUsageStats_Compare7dWindow(t *testing.T) {
	repo := setupCompareEnv(t)
	now := time.Now()

	// Fourteen daily rows: the seven newest are the current window, the seven
	// before them are the comparison.
	for day := 0; day < 14; day++ {
		seedDaily(t, repo, now.AddDate(0, 0, -day), (day+1)*10, 0)
	}

	resp := statsWithCompare(t, repo, "period=7d&compare=previous&views=provider")
	if resp.Previous == nil {
		t.Fatal("previous = nil, want the 7 daily rows before")
	}
	// The current window holds the rows of days 0..6: 10+20+...+70.
	if resp.TotalPromptTokens != 280 {
		t.Fatalf("totalPromptTokens = %d, want 280 (the current 7 days)", resp.TotalPromptTokens)
	}
	// The comparison holds the rows of days 7..13: 80+90+...+140.
	if resp.Previous.TotalPromptTokens != 770 {
		t.Fatalf("previous.totalPromptTokens = %d, want 770 (the 7 days before)", resp.Previous.TotalPromptTokens)
	}
	if resp.Previous.TotalRequests != 7 {
		t.Fatalf("previous.totalRequests = %d, want 7", resp.Previous.TotalRequests)
	}
}

// A daily window whose predecessor is shorter than the window itself has no
// equal-length period to compare against. Comparing seven days against the
// three days that happen to be on record would report a +133% spike that
// never happened, so the comparison is left out.
func TestUsageStats_Compare7dOmitsShortPredecessor(t *testing.T) {
	repo := setupCompareEnv(t)
	now := time.Now()

	// Only three daily rows: the current 7-day window is short, and there is
	// no full seven-day predecessor behind it.
	for day := 0; day < 3; day++ {
		seedDaily(t, repo, now.AddDate(0, 0, -day), (day+1)*10, 0)
	}

	resp := statsWithCompare(t, repo, "period=7d&compare=previous&views=provider")
	if resp.Previous != nil {
		t.Fatalf("previous = %+v, want nil when the predecessor is shorter than the window", resp.Previous)
	}
}

// seedDaily writes one usageDaily rollup row for a date.
func seedDaily(t *testing.T, repo *db.Repo, day time.Time, prompt, completion int) {
	t.Helper()
	blob := `{"errors":0,` +
		`"byProvider":{"openai":{"requests":1,"errors":0,"promptTokens":` + strconv.Itoa(prompt) +
		`,"completionTokens":` + strconv.Itoa(completion) + `,"cachedTokens":0,"cost":0.5}}}`
	if err := repo.UpsertUsageDaily(day.Format("2006-01-02"), blob); err != nil {
		t.Fatalf("upsert daily usage %s: %v", day.Format("2006-01-02"), err)
	}
}
