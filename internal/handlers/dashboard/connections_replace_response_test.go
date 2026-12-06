package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A `replace: true` re-auth writes the new credential AND clears the failure
// state that described the old one. The handler used to build its response from
// the duplicate row it matched on, which had been read before the write: the
// caller got HTTP 200 with `isActive: 0`, `status: "disabled"` and the previous
// token's lastError for an account the replace had just made healthy. Anything
// that trusts the response — the Collector's OAuth push, a farm script — then
// treats a refreshed account as still dead.
func TestCreateConnection_ReplaceEchoesPostWriteRow(t *testing.T) {
	repo := pgConnRepo(t)
	h := &DashboardHandler{Repo: repo}

	const existingID = "minimax-replace-echo"
	// An account the router had already given up on: this is the state the
	// replace:true 500-bug left behind on every re-auth attempt.
	staleData := `{"apiKey":"mmoat_old","status":"disabled","testStatus":"disabled","lastError":"old token expired","providerSpecificData":{"authMethod":"device"}}`
	if err := repo.CreateProviderConnectionFull(existingID, "minimax-code-global", "oauth", "user@example.com", nil, staleData); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	if err := repo.SetConnectionStatus(existingID, false); err != nil {
		t.Fatalf("disable connection: %v", err)
	}

	body := `{"provider":"minimax-code-global","authType":"oauth","name":"user@example.com","apiKey":"mmoat_new","replace":true}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/connections", strings.NewReader(body))
	h.HandleCreateConnection(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Status     string         `json:"status"`
		Replaced   bool           `json:"replaced"`
		ID         string         `json:"id"`
		Connection map[string]any `json:"connection"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v (body %s)", err, rec.Body.String())
	}
	if !resp.Replaced {
		t.Errorf("replaced = false, want true (body %s)", rec.Body.String())
	}
	if resp.ID != existingID {
		t.Errorf("id = %q, want %q", resp.ID, existingID)
	}

	// The response must describe the row as it stands now, not the credential
	// that was just discarded.
	if got := resp.Connection["isActive"]; got != float64(1) {
		t.Errorf("connection.isActive = %v, want 1 (stale pre-write echo)", got)
	}
	if got := resp.Connection["status"]; got != "active" {
		t.Errorf("connection.status = %v, want active (stale pre-write echo)", got)
	}
	if got, ok := resp.Connection["lastError"]; ok {
		t.Errorf("connection.lastError = %v, want absent (describes the replaced token)", got)
	}

	// The stored row must agree with the response.
	stored, err := repo.GetProviderConnectionByID(existingID)
	if err != nil {
		t.Fatalf("re-read connection: %v", err)
	}
	if stored == nil {
		t.Fatal("connection disappeared after replace")
	}
	if stored.IsActive != 1 {
		t.Errorf("stored isActive = %d, want 1", stored.IsActive)
	}
	var storedData map[string]any
	if err := json.Unmarshal([]byte(stored.Data), &storedData); err != nil {
		t.Fatalf("decode stored data: %v", err)
	}
	if storedData["apiKey"] != "mmoat_new" {
		t.Errorf("stored apiKey = %v, want mmoat_new", storedData["apiKey"])
	}
	// The replace nulls the failure fields rather than deleting them (the same
	// shape SetConnectionStatus writes), so the key survives with a nil value.
	if v, ok := storedData["lastError"]; ok && v != nil {
		t.Errorf("stored lastError = %v, want cleared", v)
	}
}
