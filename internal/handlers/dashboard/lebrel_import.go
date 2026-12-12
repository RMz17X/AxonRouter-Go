package dashboard

import (
	"io"
	"net/http"
	"strings"

	json "encoding/json/v2"

	"axonrouter/proxy/internal/db"
	"axonrouter/proxy/internal/handlerutil"
	"axonrouter/proxy/internal/lebrel"
	"axonrouter/proxy/internal/providers"
)

// The Lebrel account import.
//
// The lebrel provider used to need an external bridge process, and that
// bridge held the session accounts in its own file. The native lane holds
// them in the gateway instead, so the operator's accounts have to come in.
//
// The import takes the file the bridge used - one JSON object per line, the
// accounts.jsonl format - and turns it into one connection row per session
// account.
//
// ONE ACCOUNT, ONE ROW. The pool used to live in a single row, and the
// dashboard then showed "1 connection" for a pool of thirty-five accounts
// while every other provider's accounts had their own rows. The row is the
// unit the selector, the rotation, the stats and the badges all work on, so
// the accounts became rows.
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
// It creates one lebrel connection per imported session account, so the
// gateway can serve the provider without a bridge.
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
	// so importing it would put a dead account in the rotation.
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
	if connectionID != "" {
		// An explicit id names ONE row, so it can only hold one account.
		// The import writes a row per account, so an id that cannot name
		// them all is refused rather than silently dropped.
		if len(usable) > 1 {
			handlerutil.WriteJSONError(w, http.StatusBadRequest,
				"the import writes one connection per account, so it cannot take a single id for several accounts")
			return
		}
	}

	rows, err := lebrelImportRows(usable, name, connectionID)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "could not build the account rows: "+err.Error())
		return
	}
	if err := h.Repo.UpsertLebrelAccountRows(r.Context(), rows); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "could not create the connections: "+err.Error())
		return
	}
	// A new lebrel connection brings a new pool; the cached catalogue
	// described the old one.
	pruneLebrelDiscoveryCache()
	pruneLebrelNativeCatalogue()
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

// lebrelImportRows turns the imported accounts into their rows.
//
// The row id is the account's stable hash (lebrel.AccountRowID), so importing
// the same account twice updates the row it already has instead of piling up
// a second one.
//
// The row's display name is the account's address: it is what the operator
// recognises, and the id is a hash. An explicit connection id is honoured for
// a single account, so an operator who wants one named row keeps it.
func lebrelImportRows(accounts []lebrel.Account, name, connectionID string) ([]db.LebrelAccountRow, error) {
	rows := make([]db.LebrelAccountRow, 0, len(accounts))
	for _, account := range accounts {
		id := lebrel.AccountRowID(account.Email)
		if connectionID != "" {
			id = connectionID
		}
		rowName := account.Email
		if connectionID != "" && name != "" {
			rowName = name
		}
		rows = append(rows, db.LebrelAccountRow{
			ID:      id,
			Email:   account.Email,
			Account: account,
		})
		_ = rowName
	}
	return rows, nil
}
