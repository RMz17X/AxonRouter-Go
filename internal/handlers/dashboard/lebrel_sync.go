package dashboard

import (
	"encoding/json/jsontext"
	"io"
	"net/http"
	"strings"
	"time"

	json "encoding/json/v2"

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
//   - this side: the payload replaces the pool of ONE native connection, in
//     place. The credentials are the incoming ones (Petanian's cookies are
//     the freshest), the turn counters merge rather than replace (the
//     gateway's own spend must never be undone by a sync), and an account
//     that disappeared from the payload disappears from the pool.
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
	// ID is the connection's id. The sync maintains ONE native
	// connection, so the id is fixed by default and a payload may name
	// another one.
	ID string `json:"id"`
	// Name is the connection's display name.
	Name string `json:"name"`
}

// lebrelSyncDefaultConnectionID is the connection the sync maintains.
//
// The id is FIXED, not generated: the sync replaces the pool in place, so a
// second run updates the same row instead of piling up a second connection
// that would rotate beside the first one.
const lebrelSyncDefaultConnectionID = "lebrel-petanian-sync"

// lebrelSyncDefaultConnectionName is the display name of that connection.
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
// The handler reads one connection row and writes it back; a minute is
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
		// there would put lebrel credentials on someone else's row, so
		// the sync refuses instead of overwriting.
		handlerutil.WriteJSONError(w, http.StatusConflict,
			"that connection id belongs to another provider; the sync maintains its own lebrel connection")
		return
	}

	merged, replaced := h.lebrelSyncMergeCounters(connectionID, existing, usable)

	encoded := make([]any, 0, len(merged))
	for _, account := range merged {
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
		// The freshness marker travels with the cookie it describes: a
		// cookie without its marker would be an untimed cookie, and the
		// next merge would treat it as the oldest.
		if account.SessionUpdatedAt != "" {
			entry[lebrel.SessionUpdatedAtField] = account.SessionUpdatedAt
		}
		// The death mark travels with the account it describes, so the
		// account stays out of the rotation across a restart.
		if account.DeadAt != "" {
			entry[lebrel.DeadAtField] = account.DeadAt
		}
		encoded = append(encoded, entry)
	}
	dataStr, err := json.Marshal(map[string]any{
		"providerSpecificData": map[string]any{
			"lebrelAccounts": encoded,
		},
	})
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to encode connection data")
		return
	}

	if existing == nil {
		if err := h.Repo.CreateProviderConnectionFull(connectionID, providers.LebrelID, "apikey", name, nil, string(dataStr)); err != nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, "could not create the connection: "+err.Error())
			return
		}
	} else if err := h.Repo.ReplaceProviderConnectionPayload(connectionID, name, string(dataStr)); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "could not update the connection: "+err.Error())
		return
	}

	// The running gateway's pool still holds the old state, so a revived
	// account would stay out of the rotation until the pool is rebuilt.
	// Applying the merged pool now is what makes the revival take effect
	// on the next turn rather than on the next restart.
	revived := executor.ApplyLebrelPool(connectionID, merged)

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

// lebrelSyncParseAccounts reads the account pool out of the payload.
//
// Two shapes are accepted: an array of account objects (what the sync job
// sends) and the bridge's JSONL text (what the operator's import takes).
// The array form is read through lebrel.AccountFromMap, so the field
// spellings are the ones the connection rows already use (email, password,
// cookies, apiKey/api_key, turnsUsed/turns_used, day).
//
// An entry that is not an account — no email, or a shape the reader cannot
// read — is skipped rather than fatal: the pool is the operator's asset and
// one bad entry must not cost the other ninety.
func lebrelSyncParseAccounts(value jsontext.Value) ([]lebrel.Account, int) {
	if len(value) == 0 {
		return nil, 0
	}
	trimmed := strings.TrimSpace(string(value))
	if trimmed == "" || trimmed == "null" {
		return nil, 0
	}
	// The JSONL form: a string holding one JSON object per line.
	if strings.HasPrefix(trimmed, "\"") {
		var text string
		if err := json.Unmarshal(value, &text); err == nil {
			parsed, err := lebrel.ParseAccountsJSONL([]byte(text))
			if err != nil {
				return nil, 0
			}
			return parsed, 0
		}
		return nil, 0
	}
	var items []any
	if err := json.Unmarshal(value, &items); err != nil {
		return nil, 0
	}
	accounts := make([]lebrel.Account, 0, len(items))
	invalid := 0
	for _, item := range items {
		account, ok := lebrel.AccountFromMap(item)
		if !ok {
			invalid++
			continue
		}
		accounts = append(accounts, account)
	}
	return accounts, invalid
}

// lebrelSyncMergeCounters merges the incoming counters into the stored ones.
//
// The rule the sync has to honour: the turn counter is the free allowance,
// and it must never move BACKWARDS. The gateway spends turns the source
// never sees, so an incoming counter of 3 against a stored counter of 7
// means "3 of the 7 turns are accounted for", not "the account spent 3".
//
// The counters are therefore folded over the days they belong to:
//
//   - same day: the higher count wins.
//   - a different day: the NEWER day wins outright. The older day's
//     counter is spent allowance of a day that is over, and the upstream
//     resets the allowance at 00:00 UTC, exactly like the gateway's own
//     Account.RollDay.
//
// Three sources are folded: the stored row, the live in-memory pool (the
// gateway's own spend, which is ahead of the row by at most the turn that
// is in flight), and the incoming payload.
//
// The SESSION is merged by freshness, and the DEATH MARK with it:
//
//   - the session that was issued LAST wins. The gateway renews a stale
//     cookie itself and times it; the Collector refreshes the same
//     accounts on its own schedule and times them. Without this rule the
//     sync would roll a cookie the gateway just renewed back to the
//     Collector's older one — the exact failure the persistence exists to
//     prevent.
//   - a dead account stays dead unless the incoming session is FRESHER
//     than its death mark. A sync that carries the same stale cookie
//     cannot bring the account back, and a sync that carries a fresher one
//     means somebody actually re-signed the account in.
func (h *DashboardHandler) lebrelSyncMergeCounters(connectionID string,
	existing *models.ProviderConnection, incoming []lebrel.Account) ([]lebrel.Account, bool) {
	stored := map[string]lebrel.Account{}
	if existing != nil {
		for _, account := range lebrelSyncStoredAccounts(existing) {
			stored[account.Email] = account
		}
	}
	live := map[string]lebrel.Account{}
	for _, account := range lebrelSyncLiveAccounts(connectionID) {
		live[account.Email] = account
	}

	merged := make([]lebrel.Account, 0, len(incoming))
	for _, account := range incoming {
		prior, hasStored := stored[account.Email]
		liveAccount, hasLive := live[account.Email]
		var storedPtr, livePtr *lebrel.Account
		if hasStored {
			storedPtr = &prior
		}
		if hasLive {
			livePtr = &liveAccount
		}
		// The counters and the session are merged separately: a counter
		// never moves backwards, and a cookie never moves backwards
		// either. Both read the same three sources.
		account = lebrelMergeAccountCounters(account, storedPtr, livePtr)
		merged = append(merged, lebrelSyncMergeSession(account, stored, live))
	}
	return merged, existing != nil
}

// lebrelMergeAccountCounters folds one account's chat and picture counters over
// the stored row and the live pool.
//
// The two allowances are merged independently, because the upstream meters
// them independently: a source that only knows the chat counter must not drag
// the picture counter backwards, and the reverse. Both follow the same rule —
// the newest day wins, and on that day the highest count wins — so a source
// with no reading of one allowance (an empty day, zero used) never overrides a
// day the gateway has actually spent.
func lebrelMergeAccountCounters(account lebrel.Account, stored, live *lebrel.Account) lebrel.Account {
	chat := []lebrelCounter{{day: account.Day, used: account.TurnsUsed}}
	pictures := []lebrelCounter{{day: account.ImageDay, used: account.ImagesUsed}}
	if stored != nil {
		chat = append(chat, lebrelCounter{day: stored.Day, used: stored.TurnsUsed})
		pictures = append(pictures, lebrelCounter{day: stored.ImageDay, used: stored.ImagesUsed})
	}
	if live != nil {
		chat = append(chat, lebrelCounter{day: live.Day, used: live.TurnsUsed})
		pictures = append(pictures, lebrelCounter{day: live.ImageDay, used: live.ImagesUsed})
	}
	account.Day, account.TurnsUsed = lebrelCounterMax(chat)
	account.ImageDay, account.ImagesUsed = lebrelCounterMax(pictures)
	return account
}

// lebrelSyncMergeSession folds the session and the death mark of one
// account.
//
// The session that was issued last wins, and the death mark is decided
// against that session: an account marked dead comes back only when the
// winning session was issued after it died.
//
// The candidates are the incoming account, the stored row's account and
// the live pool's account. The live pool is the gateway's own truth — it
// holds the cookie the gateway renewed a moment ago, which the row has
// not caught up with yet — so it is folded in the same way as the row.
func lebrelSyncMergeSession(account lebrel.Account, stored, live map[string]lebrel.Account) lebrel.Account {
	// The dead mark travels with the account it describes, so the newest
	// mark wins: the gateway marks an account dead at the moment it saw
	// the refusal, and a sync that never heard of the refusal carries no
	// mark at all.
	deadAt := account.DeadAt
	if prior, ok := stored[account.Email]; ok && prior.DeadAt != "" {
		deadAt = lebrelNewerMark(deadAt, prior.DeadAt)
	}
	if prior, ok := live[account.Email]; ok && prior.DeadAt != "" {
		deadAt = lebrelNewerMark(deadAt, prior.DeadAt)
	}

	// The session that was issued last wins.
	winner := account
	if prior, ok := stored[account.Email]; ok {
		winner = lebrel.MergeSession(winner, prior)
	}
	if prior, ok := live[account.Email]; ok {
		winner = lebrel.MergeSession(winner, prior)
	}
	winner.DeadAt = deadAt

	// The death mark is the verdict against the winning session: the
	// account comes back only when the session it now holds was issued
	// after the account died.
	if winner.DeadAt != "" {
		dead := lebrel.MarkerTime(winner.DeadAt)
		fresh := lebrel.MarkerTime(winner.SessionUpdatedAt)
		if !dead.IsZero() && fresh.After(dead) {
			winner.DeadAt = ""
		}
	}
	return winner
}

// lebrelNewerMark returns the newer of two markers.
//
// An empty marker is the oldest of all: it says "nothing was marked here",
// not "marked at the epoch".
func lebrelNewerMark(a, b string) string {
	if b == "" {
		return a
	}
	if a == "" {
		return b
	}
	return lebrel.NewerMarker(a, b)
}

// lebrelCounter is one account's turn counter and the day it belongs to.
type lebrelCounter struct {
	// day is the UTC day (YYYY-MM-DD) the counter belongs to.
	day string
	// used is how many turns were spent on that day.
	used int
}

// lebrelCounterMax folds counters into the one that counts.
//
// The newest day wins, and on that day the highest count wins. The day
// strings are YYYY-MM-DD, so their order is their chronology. An empty day
// is the oldest of all: it means "no day was recorded", not "day zero".
func lebrelCounterMax(counters []lebrelCounter) (string, int) {
	best := lebrelCounter{}
	for _, counter := range counters {
		if counter.day > best.day || (counter.day == best.day && counter.used > best.used) {
			best = counter
		}
	}
	return best.day, best.used
}

// lebrelSyncStoredAccounts reads the pool out of a stored connection row.
func lebrelSyncStoredAccounts(existing *models.ProviderConnection) []lebrel.Account {
	if existing == nil || existing.Data == "" {
		return nil
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(existing.Data), &raw); err != nil {
		return nil
	}
	psd, _ := raw["providerSpecificData"].(map[string]any)
	if psd == nil {
		return nil
	}
	accounts, err := executor.LebrelAccountsFromConnData(psd)
	if err != nil {
		return nil
	}
	return accounts
}

// lebrelSyncLiveAccounts reads the pool out of the running gateway's
// in-memory state.
//
// The row is written after every turn, so it trails the live pool by at
// most the turn in flight. Folding the live counters in is what keeps a
// sync from undoing the turn that is being served right now.
func lebrelSyncLiveAccounts(connectionID string) []lebrel.Account {
	if connectionID == "" {
		return nil
	}
	return executor.LebrelPoolSnapshot(connectionID)
}
