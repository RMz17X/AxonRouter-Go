package dashboard

import (
	"io"
	"net/http"
	"strings"

	"axonrouter/proxy/internal/handlerutil"
	"axonrouter/proxy/internal/lebrel"
	"axonrouter/proxy/internal/providers"
	json "encoding/json/v2"
	"github.com/google/uuid"
)

// The Lebrel account import.
//
// The lebrel provider used to need an external bridge process, and that
// bridge held the session accounts in its own file. The native lane holds
// them in the gateway instead, so the operator's accounts have to come in.
//
// The import takes the file the bridge used - one JSON object per line, the
// accounts.jsonl format - and turns it into a lebrel connection whose
// providerSpecificData carries the pool.
//
// The credentials are read, never printed: the response names the counts,
// not the cookies.
//
// POST /api/providers/lebrel/import
type lebrelImportRequest struct {
	// Accounts is the account file's content: the bridge's JSONL, one
	// JSON object per line.
	Accounts string `json:"accounts"`
	// Name is the connection's display name. It defaults to a name that
	// says what the connection holds.
	Name string `json:"name"`
	// ID is the connection's id. One is generated when it is empty.
	ID string `json:"id"`
	// Priority is the connection's place in the rotation.
	Priority *int `json:"priority"`
}

// HandleLebrelImportConnection handles POST /api/providers/lebrel/import.
//
// It creates a lebrel connection that holds the imported session accounts,
// so the gateway can serve the provider without a bridge.
func (h *DashboardHandler) HandleLebrelImportConnection(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	defer r.Body.Close()
	var req lebrelImportRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
	}
	accounts, err := lebrel.ParseAccountsJSONL([]byte(req.Accounts))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "could not read the account file: "+err.Error())
		return
	}
	if len(accounts) == 0 {
		handlerutil.WriteJSONError(w, http.StatusBadRequest,
			"the account file carried no account (one JSON object per line, each with an email and a session cookie)")
		return
	}
	// An account without a session cookie cannot spend the free allowance,
	// so importing it would put a dead account in the pool.
	usable := make([]lebrel.Account, 0, len(accounts))
	for _, account := range accounts {
		if account.HasSession() {
			usable = append(usable, account)
		}
	}
	if len(usable) == 0 {
		handlerutil.WriteJSONError(w, http.StatusBadRequest,
			"none of the accounts carries a session cookie, so none of them can spend the free allowance")
		return
	}
	lebrel.SortAccounts(usable)

	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "Lebrel accounts"
	}
	connectionID := strings.TrimSpace(req.ID)
	if connectionID == "" {
		connectionID = uuid.New().String()
	}

	// The pool travels in providerSpecificData, next to the connection's
	// other settings.
	encoded := make([]any, 0, len(usable))
	for _, account := range usable {
		entry := map[string]any{
			"email":      account.Email,
			"password":   account.Password,
			"cookies":    account.Cookies,
			"apiKey":     account.APIKey,
			"turnsUsed":  account.TurnsUsed,
			"day":        account.Day,
			"imagesUsed": account.ImagesUsed,
			"imageDay":   account.ImageDay,
		}
		// The freshness marker and the death mark travel with the
		// account: an imported pool that was synced before carries both,
		// and dropping them would put a dead account back into the
		// rotation.
		if account.SessionUpdatedAt != "" {
			entry[lebrel.SessionUpdatedAtField] = account.SessionUpdatedAt
		}
		if account.DeadAt != "" {
			entry[lebrel.DeadAtField] = account.DeadAt
		}
		encoded = append(encoded, entry)
	}
	dataMap := map[string]any{
		"providerSpecificData": map[string]any{
			"lebrelAccounts": encoded,
		},
	}
	dataStr, err := json.Marshal(dataMap)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to encode connection data")
		return
	}
	if err := h.Repo.CreateProviderConnectionFull(connectionID, providers.LebrelID, "apikey", name, req.Priority, string(dataStr)); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "could not create the connection: "+err.Error())
		return
	}
	// A new lebrel connection brings a new pool; the cached catalogue
	// described the old one.
	pruneLebrelDiscoveryCache()
	InvalidateProviderStatsCache()
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"status":           "ok",
		"id":               connectionID,
		"provider":         providers.LebrelID,
		"name":             name,
		"accounts":         len(usable),
		"skippedNoSession": len(accounts) - len(usable),
	})
}
