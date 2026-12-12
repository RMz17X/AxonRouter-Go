package dashboard

import (
	"encoding/json/jsontext"
	"io"
	"net/http"
	"strings"
	"time"

	json "encoding/json/v2"

	"axonrouter/proxy/internal/db"
	"axonrouter/proxy/internal/handlerutil"
	"axonrouter/proxy/internal/lebrel"
	"axonrouter/proxy/internal/middleware"
	"axonrouter/proxy/internal/models"
	"axonrouter/proxy/internal/providers"
	"axonrouter/proxy/internal/proxy/executor"
)

// The Lebrel machine sync.
//
// The lebrel account pool is not something an operator should paste into the
// dashboard. The accounts are created and refreshed by Petanian, whose
// Collector database holds them; the gateway keeps a synced copy of that pool
// so it can serve the free allowance without a bridge process.
//
// The flow has two halves and this file is the gateway's half:
//
//   - Petanian's side: scripts/lebrel-petanian-sync.py reads the Collector
//     database read-only and POSTs the pool here.
//   - this side: the payload replaces the pool of the native lebrel
//     connections, in place. The credentials are the incoming ones
//     (Petanian's cookies are the freshest), the turn counters merge rather
//     than replace (the gateway's own spend must never be undone by a sync),
//     and an account that disappeared from the payload disappears from the
//     pool.
//
// ONE ACCOUNT, ONE ROW. The pool used to live in one connection row, and
// the dashboard showed that row as "1 connection" for a pool of thirty-five
// accounts while every other provider's accounts had their own rows. The
// sync now writes one row per account: the row id is the account's stable
// hash, so the same account always lands on the same row, and an account
// that left the payload takes its row with it.
//
// The gate is the dashboard's, not one of its own. The dashboard import
// (POST /api/providers/lebrel/import) is a human action; this one is a
// machine action, but it writes provider credentials into the gateway
// exactly like the import does, so it takes the same credential: an
// operator session, obtained by logging in with the dashboard password.
// The sync job does exactly what Petanian's other syncs do —
// POST /api/auth/login, keep the auth_token cookie, present it here — and
// an engine API key is refused (the dashboard group's write sweep).
//
// POST /api/providers/lebrel/sync
type lebrelSyncRequest struct {
	// Accounts is the account pool. It accepts the same account shape the
	// import takes: an array of account objects, or the bridge's JSONL
	// text. The sync job sends the array form.
	Accounts jsontext.Value `json:"accounts"`
	// ID is the pool's id. The sync maintained ONE native connection under
	// this id; with the accounts split into rows, it names the pool row the
	// sync replaces, and the accounts land on their own rows.
	ID string `json:"id"`
	// Name is the pool's display name.
	Name string `json:"name"`
}

// lebrelSyncDefaultConnectionID is the pool the sync maintains.
//
// The id is FIXED, not generated: the sync replaces the pool in place, so a
// second run updates the same rows instead of piling up a second set of
// accounts that would rotate beside the first one.
const lebrelSyncDefaultConnectionID = "lebrel-petanian-sync"

// lebrelSyncDefaultConnectionName is the display name of that pool.
const lebrelSyncDefaultConnectionName = "Lebrel (Petanian sync)"

// lebrelSyncMaxBodySize bounds the sync payload.
//
// The pool is tens of accounts of a few hundred bytes each, so a megabyte is
// already generous. The bound is set here rather than left to the global
// body limit because this endpoint's body IS the credential material: the
// ceiling it accepts is part of what the endpoint promises.
const lebrelSyncMaxBodySize = 1 << 20 // 1MB

// lebrelSyncTimeout bounds the database work of one sync.
//
// The handler reads the connection rows and writes them back; a minute is
// already far more than that needs, and a stuck database should fail the
// sync rather than hold a request open.
const lebrelSyncTimeout = 30 * time.Second

// HandleLebrelSyncConnection handles POST /api/providers/lebrel/sync.
//
// The credential is the dashboard session, checked by the gates the route
// sits behind (RequireDashboardAuth + RequireOperatorForWrites). The
// handler itself does not re-check it: the write sweep's job is the
// router's wiring, and a second, hand-rolled credential check in the
// handler would be a second source of truth for the same gate.
func (h *DashboardHandler) HandleLebrelSyncConnection(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, lebrelSyncMaxBodySize))
	if err != nil {
		middleware.WriteBodyReadError(w, r, err)
		return
	}
	defer r.Body.Close()

	var req lebrelSyncRequest
	if len(body) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
	}

	accounts, invalid := lebrelSyncParseAccounts(req.Accounts)
	// An account without a session cookie cannot spend the free allowance:
	// the inference key alone answers 402 insufficient_quota. Skipping it
	// keeps a dead account out of the pool, and the count tells the
	// operator how many were dropped.
	usable := make([]lebrel.Account, 0, len(accounts))
	for _, account := range accounts {
		if account.HasSession() {
			usable = append(usable, account)
		}
	}
	if len(usable) == 0 {
		handlerutil.WriteJSONError(w, http.StatusBadRequest,
			"the payload carried no account with a session cookie, so none of them can spend the free allowance")
		return
	}
	lebrel.SortAccounts(usable)

	connectionID := strings.TrimSpace(req.ID)
	if connectionID == "" {
		connectionID = lebrelSyncDefaultConnectionID
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = lebrelSyncDefaultConnectionName
	}

	existing, err := h.Repo.GetProviderConnectionByID(connectionID)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "could not read the connection: "+err.Error())
		return
	}
	if existing != nil && existing.Provider != providers.LebrelID {
		// The id names another provider's connection. Writing the pool
		// there would put lebrel credentials on someone else's row, so the
		// sync refuses instead of overwriting.
		handlerutil.WriteJSONError(w, http.StatusConflict,
			"that connection id belongs to another provider; the sync maintains its own lebrel connection")
		return
	}
	if existing != nil && lebrelRowIsBridge(existing) {
		// The id names a BRIDGE row: a connection the operator runs
		// themselves, with its own URL and key. Replacing it with session
		// accounts would destroy that configuration, so the sync refuses.
		handlerutil.WriteJSONError(w, http.StatusConflict,
			"that connection id belongs to a lebrel bridge connection; the sync maintains its own session-account rows")
		return
	}

	// The pool's accounts live in their own rows, so the merge reads the
	// stored accounts and the live counters from every lebrel row rather
	// than from one pool row.
	stored, live := h.lebrelSyncReadPoolState()

	merged, replaced := h.lebrelSyncMergeAccounts(existing, usable, stored, live)

	rows := make([]db.LebrelAccountRow, 0, len(merged))
	incoming := make(map[string]bool, len(merged))
	for _, account := range merged {
		id := lebrel.AccountRowID(account.Email)
		incoming[id] = true
		rows = append(rows, db.LebrelAccountRow{
			ID:      id,
			Email:   account.Email,
			Account: account,
		})
	}

	// The rows that are no longer in the payload lose their row: an
	// account the operator retired must not keep serving.
	stale := h.lebrelSyncStaleRowIDs(incoming)

	if err := h.Repo.UpsertLebrelAccountRows(r.Context(), rows); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "could not write the accounts: "+err.Error())
		return
	}
	if len(stale) > 0 {
		if err := h.Repo.DeleteLebrelAccountRows(r.Context(), stale); err != nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, "could not remove the retired accounts: "+err.Error())
			return
		}
		// The rows are gone, so their rotation state must go with them.
		for _, id := range stale {
			executor.ForgetLebrelPool(id)
		}
	}
	// The old pool row has served its purpose: its accounts are rows now.
	// It is dropped only after the account rows exist, because it held the
	// only copy of those credentials until then.
	if existing != nil {
		if err := h.Repo.DeleteProviderConnection(connectionID); err != nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, "could not drop the old pool row: "+err.Error())
			return
		}
		executor.ForgetLebrelPool(connectionID)
	}

	// The running gateway's pools still hold the old state, so a revived
	// account would stay out of the rotation until the pool is rebuilt.
	// Applying the merged accounts now is what makes the revival take
	// effect on the next turn rather than on the next restart.
	revived := 0
	for _, account := range merged {
		revived += executor.ApplyLebrelPool(lebrel.AccountRowID(account.Email), []lebrel.Account{account})
	}

	// The pool changed, so the cached catalogue described the old one.
	pruneLebrelDiscoveryCache()
	pruneLebrelNativeCatalogue()
	InvalidateProviderStatsCache()

	stats := lebrel.Stats(merged, time.Now())
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"status":           "ok",
		"id":               connectionID,
		"provider":         providers.LebrelID,
		"name":             name,
		"accounts":         len(merged),
		"connected":        stats.Connected,
		"dead":             stats.Dead,
		"revived":          revived,
		"skippedNoSession": len(accounts) - len(usable),
		"skippedInvalid":   invalid,
		"replaced":         replaced,
	})
}

// lebrelRowIsBridge reports whether a lebrel row is a BRIDGE connection: one
// the operator runs themselves, with its own URL and key.
//
// The bridge holds no session account, so it is never a pool row and never
// a row the sync may replace.
func lebrelRowIsBridge(conn *models.ProviderConnection) bool {
	if conn == nil {
		return false
	}
	data := connDataMap(conn)
	if strings.TrimSpace(dataStr(data, "baseUrl")) != "" {
		return true
	}
	psd := dataMap(data, "providerSpecificData")
	return strings.TrimSpace(dataStr(psd, "baseUrl")) != ""
}

// lebrelSyncReadPoolState reads the stored accounts and the live counters of
// every lebrel row.
//
// The stored map is what the rows hold; the live map is what the running
// gateway's pools hold, which is ahead of the rows by at most the turn that
// is in flight. Folding the live counters in is what keeps a sync from undoing
// the turn that is being served right now.
//
// It is TWO reads of the same rows, not two per row: the rows are read once
// and the live state is read per pool, so a pool of ninety accounts does not
// cost ninety queries.
func (h *DashboardHandler) lebrelSyncReadPoolState() (map[string]lebrel.Account, map[string]lebrel.Account) {
	stored := map[string]lebrel.Account{}
	live := map[string]lebrel.Account{}
	conns, err := h.Repo.GetProviderConnections(providers.LebrelID, false)
	if err != nil {
		return stored, live
	}
	for _, conn := range conns {
		if conn == nil {
			continue
		}
		for _, account := range lebrelSyncStoredAccounts(conn) {
			stored[account.Email] = account
		}
		for _, account := range executor.LebrelPoolSnapshot(conn.ID) {
			live[account.Email] = account
		}
	}
	return stored, live
}

// lebrelSyncStaleRowIDs returns the ids of the rows that carry an account
// which is no longer in the payload.
//
// A row that carries NO account is left alone: a bridge row is the
// operator's own configuration and the sync has no business removing it.
func (h *DashboardHandler) lebrelSyncStaleRowIDs(incoming map[string]bool) []string {
	conns, err := h.Repo.GetProviderConnections(providers.LebrelID, false)
	if err != nil {
		return nil
	}
	var stale []string
	for _, conn := range conns {
		if conn == nil {
			continue
		}
		accounts := lebrelSyncStoredAccounts(conn)
		if len(accounts) == 0 {
			// Not an account row: a bridge connection.
			continue
		}
		if !incoming[conn.ID] {
			stale = append(stale, conn.ID)
		}
	}
	return stale
}
