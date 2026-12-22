package executor

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"axonrouter/proxy/internal/lebrel"
	"axonrouter/proxy/internal/log"
)

// The native Lebrel lane.
//
// The provider used to be a surface for an external bridge process: the
// operator ran a Python service holding a pool of lebrel.ai session accounts
// and spoke plain OpenAI-compatible HTTP to it, and the gateway dialed that.
//
// This lane is the same provider without the bridge. The gateway owns the
// session accounts, rotates them over the free daily allowance, and talks to
// lebrel.ai's encrypted web endpoint directly.
//
// The two modes coexist, and which one a connection uses is decided by what
// the connection holds:
//
//   - a connection with session accounts (providerSpecificData.lebrelAccounts)
//     is NATIVE: the gateway speaks the Lebrel protocol itself;
//   - a connection with a bridge URL is a BRIDGE: the plain OpenAI
//     forwarder serves it, exactly as before.
//
// A connection cannot be both: a native connection has no bridge to dial,
// and a bridge connection has no accounts to rotate.

// LebrelAccountsKey is the connection field that carries the native
// account pool.
const LebrelAccountsKey = "lebrelAccounts"

// NativeLebrelEnabled reports whether a connection's provider-specific data
// carries native Lebrel accounts.
//
// The bridge mode is the default: a connection with neither accounts nor a
// bridge URL is a bridge connection that has not been configured yet, and it
// keeps failing the way it did before this lane existed.
func NativeLebrelEnabled(connData map[string]any) bool {
	if len(connData) == 0 {
		return false
	}
	raw, ok := connData[LebrelAccountsKey]
	if !ok || raw == nil {
		return false
	}
	switch typed := raw.(type) {
	case []any:
		return len(typed) > 0
	case []lebrel.Account:
		return len(typed) > 0
	case string:
		return strings.TrimSpace(typed) != ""
	}
	return false
}

// LebrelAccountsFromConnData reads the native account pool out of a
// connection's provider-specific data.
//
// The field holds the bridge's own account format, so an operator can import
// the accounts.jsonl the bridge used without reshaping anything.
func LebrelAccountsFromConnData(connData map[string]any) ([]lebrel.Account, error) {
	if len(connData) == 0 {
		return nil, nil
	}
	raw, ok := connData[LebrelAccountsKey]
	if !ok || raw == nil {
		return nil, nil
	}
	switch typed := raw.(type) {
	case []lebrel.Account:
		return typed, nil
	case []any:
		accounts := make([]lebrel.Account, 0, len(typed))
		for _, item := range typed {
			account, ok := lebrel.AccountFromMap(item)
			if !ok {
				continue
			}
			accounts = append(accounts, account)
		}
		return accounts, nil
	case string:
		// The operator pasted the bridge's account file.
		parsed, err := lebrel.ParseAccountsJSONL([]byte(typed))
		if err != nil {
			return nil, err
		}
		return parsed, nil
	}
	return nil, fmt.Errorf("lebrel: the connection's account pool has an unexpected shape")
}

// lebrelNativeState is one connection's live pool.
//
// The pool holds the rotation state — the turn counters and the per-account
// locks — that must not be rebuilt on every request: rebuilding it would
// hand the same twenty turns out twice.
type lebrelNativeState struct {
	// pool is the account pool.
	pool *lebrel.Pool
	// accounts is the pool's content as it was when the pool was built.
	// It is the fingerprint that tells a stale pool from a fresh one.
	accounts []lebrel.Account
	// persisted is the counter state that was last written to the
	// connection row. It is what tells a write that has something new to
	// say from a write that would repeat itself.
	persisted []lebrel.Account
}

// lebrelNativeMu guards the per-connection pools.
var lebrelNativeMu sync.Mutex

// lebrelPersistMu serialises the counter writes.
//
// The write is a read-modify-write over the connection row: read the row,
// put the counters back, write it. Two of those interleaving lose a turn,
// and the loss is silent — the row under-counts the allowance, so the
// restart that the persistence exists to survive re-issues turns the account
// has already spent.
var lebrelPersistMu sync.Mutex

// lebrelNativePools holds one pool per connection.
var lebrelNativePools = map[string]*lebrelNativeState{}

// lebrelPoolOrder is the least-recently-used order of the pools.
//
// The map is keyed by a connection id, and a pool holds the session cookies
// in memory. A connection deleted outside the delete path would leave its
// pool behind forever, so the map is bounded: past the cap the least
// recently used pool is dropped. The bound is well above the number of
// lebrel connections an operator has, so it only ever bites on a leak.
const lebrelMaxPools = 64

// lebrelPoolOrder tracks which pool was used least recently.
var lebrelPoolOrder = []string{}

// lebrelTouchPool marks a pool as the most recently used one.
func lebrelTouchPool(connectionID string) {
	for i, id := range lebrelPoolOrder {
		if id == connectionID {
			lebrelPoolOrder = append(lebrelPoolOrder[:i], lebrelPoolOrder[i+1:]...)
			break
		}
	}
	lebrelPoolOrder = append(lebrelPoolOrder, connectionID)
	// Bound the map: drop the least recently used pools.
	for len(lebrelPoolOrder) > lebrelMaxPools {
		oldest := lebrelPoolOrder[0]
		lebrelPoolOrder = lebrelPoolOrder[1:]
		delete(lebrelNativePools, oldest)
	}
}

// lebrelPoolFor returns the connection's pool, building it when the
// connection's accounts changed.
//
// The pool is keyed by connection id, so two connections never share a
// rotation state, and a connection that is deleted drops its pool with it
// (see ForgetLebrelPool).
func lebrelPoolFor(connectionID string, accounts []lebrel.Account) *lebrel.Pool {
	lebrelNativeMu.Lock()
	defer lebrelNativeMu.Unlock()
	state, ok := lebrelNativePools[connectionID]
	if ok && lebrelCredentialsEqual(state.accounts, accounts) {
		lebrelTouchPool(connectionID)
		return state.pool
	}
	pool := lebrel.NewPool(accounts)
	lebrelNativePools[connectionID] = &lebrelNativeState{pool: pool, accounts: accounts}
	lebrelTouchPool(connectionID)
	return pool
}

// lebrelCredentialsEqual reports whether two account lists hold the same
// credentials.
//
// The comparison is on the credentials alone: the turn counters move as the
// pool serves, and a counter that moved is not a different account. A
// connection whose credentials changed gets a fresh pool.
//
// The freshness marker and the death mark ARE credentials here: a renewed
// cookie is a different cookie, and an account that was marked dead must
// not come back into the rotation because the pool kept the old shape.
func lebrelCredentialsEqual(a, b []lebrel.Account) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Email != b[i].Email || a[i].Password != b[i].Password ||
			a[i].APIKey != b[i].APIKey || a[i].SessionCookie() != b[i].SessionCookie() {
			return false
		}
		if a[i].SessionUpdatedAt != b[i].SessionUpdatedAt || a[i].DeadAt != b[i].DeadAt {
			return false
		}
	}
	return true
}

// ApplyLebrelPool applies a merged pool to the running gateway's pool.
//
// The sync's merge decides which session wins and which accounts are dead;
// the running pool still holds the old state. Without this the account the
// sync revived would stay out of the rotation until the next restart, and
// the pool would keep serving with a cookie the row no longer carries.
//
// The turn counters are NOT taken from the merged pool: the running pool
// is ahead of the row by the turn that is in flight, and the counters are
// the free allowance. Only the session and the death mark move.
//
// It returns how many accounts came back to the rotation.
func ApplyLebrelPool(connectionID string, accounts []lebrel.Account) int {
	if connectionID == "" {
		return 0
	}
	lebrelNativeMu.Lock()
	state, ok := lebrelNativePools[connectionID]
	lebrelNativeMu.Unlock()
	if !ok || state == nil {
		return 0
	}
	revived := 0
	for _, account := range accounts {
		if state.pool.ApplySession(account.Email, account) {
			revived++
		}
	}
	return revived
}
// LebrelPoolSnapshot returns the running gateway's live pool for a
// connection, or nil when the connection has no pool.
//
// It is the read path the sync uses: the row is written after every turn, so
// it trails the live pool by at most the turn in flight. Folding the live
// counters into a synced payload is what keeps a sync from undoing the turn
// that is being served right now.
func LebrelPoolSnapshot(connectionID string) []lebrel.Account {
	if connectionID == "" {
		return nil
	}
	lebrelNativeMu.Lock()
	state, ok := lebrelNativePools[connectionID]
	lebrelNativeMu.Unlock()
	if !ok || state == nil {
		return nil
	}
	return state.pool.Snapshot()
}

// ForgetLebrelPool drops a connection's pool.
//
// It is wired to the connection delete path so a deleted connection does not
// leave its rotation state behind.
func ForgetLebrelPool(connectionID string) {
	if connectionID == "" {
		return
	}
	lebrelNativeMu.Lock()
	defer lebrelNativeMu.Unlock()
	delete(lebrelNativePools, connectionID)
	for i, id := range lebrelPoolOrder {
		if id == connectionID {
			lebrelPoolOrder = append(lebrelPoolOrder[:i], lebrelPoolOrder[i+1:]...)
			break
		}
	}
}

// lebrelPersistCounters writes the pool's turn counters back to the
// connection row.
//
// The counters are the free allowance, so they have to survive a restart:
// without them the gateway would hand the same twenty turns out again and
// the account would answer 402 on the second turn.
//
// The write is skipped when the counters have not moved, so a busy day does
// not write the row on every request.
//
// The SESSION travels with the counters, and the DEATH MARK with them. The
// renewed cookie is the credential the account spends its allowance with:
// a cookie that lives only in the in-memory pool is gone after a restart,
// and the row then carries the stale cookie the upstream already refused.
// The death mark is the reason a dead account stays out of the rotation
// across a restart and a sync.
func lebrelPersistCounters(req *Request, pool *lebrel.Pool) {
	if req == nil || req.ConnUpdater == nil || req.ConnectionID == "" {
		return
	}
	// One write at a time per connection.
	//
	// Two concurrent turns can otherwise interleave: turn A snapshots
	// {1}, turn B snapshots {2}, and A's write lands after B's — the row
	// then says 1 while the pool says 2, and the under-count survives the
	// restart the persistence exists to survive.
	lebrelPersistMu.Lock()
	defer lebrelPersistMu.Unlock()

	current := pool.Snapshot()
	lebrelNativeMu.Lock()
	state, ok := lebrelNativePools[req.ConnectionID]
	if !ok {
		lebrelNativeMu.Unlock()
		return
	}
	if lebrelPersistedEqual(state.persisted, current) {
		lebrelNativeMu.Unlock()
		return
	}
	state.persisted = current
	lebrelNativeMu.Unlock()

	conn, err := req.ConnUpdater.GetProviderConnectionByID(req.ConnectionID)
	if err != nil || conn == nil {
		return
	}
	raw := map[string]any{}
	if conn.Data != "" {
		if err := json.Unmarshal([]byte(conn.Data), &raw); err != nil {
			return
		}
	}
	psd, _ := raw["providerSpecificData"].(map[string]any)
	if psd == nil {
		return
	}
	accounts, ok := psd[LebrelAccountsKey].([]any)
	if !ok {
		return
	}
	// The counters, the session and the death mark move; the credentials
	// the operator imported stay as they were left.
	//
	// The picture counters ride along too: the two allowances are spent
	// and persisted independently, and a write that carried only the chat
	// counter would hand the same 20 pictures out again after a restart.
	//
	// The session is written only when the pool holds a FRESHER cookie
	// than the row: a write that carried an older cookie back would undo
	// the renewal the write exists to preserve.
	live := map[string]lebrel.Account{}
	for _, account := range current {
		live[account.Email] = account
	}
	for _, item := range accounts {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		email, _ := entry["email"].(string)
		account, ok := live[email]
		if !ok {
			continue
		}
		// The row's own account is read BEFORE the entry is rewritten:
		// the comparison is against what the row holds now.
		stored, _ := lebrel.AccountFromMap(entry)
		entry["turnsUsed"] = account.TurnsUsed
		entry["day"] = account.Day
		entry["imagesUsed"] = account.ImagesUsed
		entry["imageDay"] = account.ImageDay
		// The freshness marker moves only FORWARD. The row may be
		// ahead of the in-memory pool — a sync wrote a fresher cookie
		// there — and writing the pool's older marker would make the
		// row's fresher cookie look old, and a later sync with a
		// middling cookie would then win it.
		if account.SessionUpdatedAt != "" &&
			lebrel.NewerMarker(account.SessionUpdatedAt, stored.SessionUpdatedAt) == account.SessionUpdatedAt {
			entry[lebrel.SessionUpdatedAtField] = account.SessionUpdatedAt
		}
		if account.DeadAt != "" {
			// The death mark moves only forward too: the newest mark
			// is the one that describes the account's state.
			entry[lebrel.DeadAtField] = lebrel.NewerMarker(account.DeadAt, stored.DeadAt)
		}
		// A pool without a death mark does NOT clear the row's: the row
		// may carry a mark the in-memory pool never saw — the pool was
		// built before the mark was written, or the row was synced
		// with it. Clearing it here would put a dead account back into
		// the rotation on the next restart.
		// The cookie is written only when the pool's is fresher than the
		// row's. A row without a marker holds an untimed cookie, which is
		// the oldest of all, so a timed cookie always wins.
		if lebrel.NewerSession(account, stored) {
			entry["cookies"] = account.Cookies
		}
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return
	}
	if err := req.ConnUpdater.UpdateConnectionData(req.ConnectionID, string(encoded)); err != nil {
		log.Warn("lebrel", "could not store the turn counters", "conn", req.ConnectionID, "error", err)
	}
}

// lebrelPersistedEqual reports whether two account lists carry the same
// persisted state.
//
// The persisted state is what the connection row holds: the turn counters,
// the picture counters, the session cookie, the freshness marker and the
// death mark. A write that would repeat them says nothing new, and skipping
// it keeps a busy day from writing the row on every request.
//
// The comparison is on the CREDENTIALS and the marks, not on the session
// cookie alone: a renewed cookie changes the value, and a death mark
// changes the account's state.
func lebrelPersistedEqual(a, b []lebrel.Account) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Email != b[i].Email || a[i].TurnsUsed != b[i].TurnsUsed || a[i].Day != b[i].Day ||
			a[i].ImagesUsed != b[i].ImagesUsed || a[i].ImageDay != b[i].ImageDay {
			return false
		}
		if a[i].SessionUpdatedAt != b[i].SessionUpdatedAt || a[i].DeadAt != b[i].DeadAt {
			return false
		}
		if a[i].SessionCookie() != b[i].SessionCookie() {
			return false
		}
	}
	return true
}

// lebrelMarkAccountDead takes an account out of the rotation and writes
// the mark down.
//
// The mark is persistent on purpose. An in-memory lock is a pause: it comes
// back on its own, and the account goes into the rotation with the cookie
// that could not work. The mark travels with the account in the connection
// row, so it survives a restart and a sync — and a sync that brings the
// SAME stale cookie does not bring the account back.
//
// The write is the same one the turn counters use, so the row is written
// once per change and never carries a credential into a log line.
func lebrelMarkAccountDead(req *Request, pool *lebrel.Pool, email string, at time.Time) {
	if pool == nil {
		return
	}
	if !pool.MarkDead(email, at) {
		return
	}
	lebrelPersistCounters(req, pool)
}

// lebrelNativeChat is what one native turn produced.
type lebrelNativeChat struct {
	// text is the assistant's reply.
	text string
	// account is the account that served the turn.
	account string
}

// lebrelNativeRun runs one turn on the connection's pool.
//
// The rotation is the bridge's: take the accounts that can serve, try them
// in round-robin order, and stop at the first one that answers. A model the
// upstream does not carry stops the loop immediately — every account would
// get the same refusal, so trying the next one only burns turns.
//
// A session that expired is signed in again once and the turn is retried,
// exactly as the bridge did.
//
// Every attempt runs under its OWN deadline (lebrelAccountTimeout). That is
// the difference between a slow account and a broken turn: a stalled
// account is given a bounded amount of time and the loop moves on to the
// next candidate, so the pool's size is what decides the latency instead of
// the luck of the rotation order.
//
// The bound matters because the upstream does not answer a refused model
// fast enough to be cheap: it answers HTTP 400, but the free endpoint's
// refusal for a model it does not carry arrives after the connection has
// been accepted and the model has been queued. Measured on the production
// pool on 2026-12-11: 2 of 4 turns through the `lebrel-free` combo died at
// exactly 90 s (the first-byte deadline), while 130 healthy accounts sat
// unused.
func lebrelNativeRun(ctx context.Context, client *http.Client, req *Request, pool *lebrel.Pool, accounts []lebrel.Account,
	messages []lebrel.Message, model string, maxTokens int) (*lebrelNativeChat, error) {
	now := time.Now()
	candidates := pool.Candidates(now)
	if len(candidates) == 0 {
		return nil, lebrel.ErrAccountExhausted
	}
	upstream := lebrelNewUpstreamClient(client)
	accountTimeout := lebrelAccountTimeout()
	lastErr := error(nil)
	// creditLocked holds the accounts this run parked for lack of credit.
	//
	// The set is run-local because the park is about ONE account's empty
	// balance: the account is out of credit until the daily reset, and the
	// request moves on to the next candidate. It is also what keeps the
	// upstream-wide unlock below from handing the empty account straight
	// back.
	creditLocked := map[string]bool{}
	for _, account := range candidates {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		result, err := lebrelChatAttempt(ctx, upstream, account, account.Cookies, messages, model, maxTokens, accountTimeout)
		if err == nil {
			pool.NoteTurn(account.Email, now)
			lebrelPersistCounters(req, pool)
			return &lebrelNativeChat{text: result.Text, account: account.Email}, nil
		}
		// A model the upstream does not carry is a property of the model,
		// not of the account: every account gets the same refusal.
		if errors.Is(err, lebrel.ErrModelNotAllowed) {
			return nil, err
		}
		// A request the upstream refuses is a property of the REQUEST, not of
		// the account: every account gets the same refusal, because every
		// account is asked the same question. Asking the next account only
		// spends a turn of its daily allowance — and a pool that spends its
		// whole allowance on a request nobody could serve is a pool that is
		// out of turns for the rest of the day.
		if errors.Is(err, lebrel.ErrRequestRejected) {
			return nil, err
		}
		// An account with an empty balance is not a broken account. Its
		// session is fine and its cookie works; the balance comes back at
		// the daily reset. So the account is parked until then and the
		// request moves on to the next candidate — no re-login, and no
		// death mark, because a dead account never comes back at all.
		if errors.Is(err, lebrel.ErrInsufficientCredit) {
			lebrelLockForCredit(pool, account.Email, err, now)
			creditLocked[account.Email] = true
			continue
		}
		lastErr = err
		// A session that expired is the account's problem, and it is
		// fixable: sign in again and retry the turn once.
		if errors.Is(err, lebrel.ErrSessionExpired) && account.Password != "" {
			fresh, signInErr := lebrelSignIn(ctx, client, account, accountTimeout)
			if signInErr != nil {
				// The re-login failed, so the account cannot be renewed
				// from here: the upstream asks for a human check the
				// gateway cannot pass. The account is dead, not paused:
				// a ten-minute lock would put it back into the rotation
				// with the same cookie that cannot work.
				lebrelMarkAccountDead(req, pool, account.Email, now)
				continue
			}
			// The fresh cookie is stamped with the moment it was
			// issued. The marker is what tells a later sync that this
			// cookie is newer than the one the Collector holds.
			pool.UpdateSession(account.Email, fresh, now)
			result, retryErr := lebrelChatAttempt(ctx, upstream, account, fresh, messages, model, maxTokens, accountTimeout)
			if retryErr == nil {
				pool.NoteTurn(account.Email, now)
				lebrelPersistCounters(req, pool)
				return &lebrelNativeChat{text: result.Text, account: account.Email}, nil
			}
			err = retryErr
			if errors.Is(err, lebrel.ErrModelNotAllowed) {
				return nil, err
			}
			if errors.Is(err, lebrel.ErrRequestRejected) {
				return nil, err
			}
			// The renewed session ran into an empty balance. The account
			// is out of credit, not out of session: park it until the
			// daily reset and take the next candidate.
			if errors.Is(err, lebrel.ErrInsufficientCredit) {
				lebrelLockForCredit(pool, account.Email, err, now)
				creditLocked[account.Email] = true
				continue
			}
			lastErr = retryErr
			// The renewed cookie was refused too. The account is dead:
			// the password does not buy a working session.
			if errors.Is(err, lebrel.ErrSessionExpired) {
				lebrelMarkAccountDead(req, pool, account.Email, now)
				continue
			}
		}
		if errors.Is(err, lebrel.ErrSessionExpired) {
			// An account without a password cannot be renewed at all, so
			// the session refusal is final for it.
			lebrelMarkAccountDead(req, pool, account.Email, now)
			continue
		}
		// The account failed: park it. A session refusal parks the account
		// for longer than a transient failure.
		lock := 60 * time.Second
		pool.Lock(account.Email, err.Error(), now.Add(lock))
	}
	if lastErr == nil {
		lastErr = lebrel.ErrAccountExhausted
	}
	// Every candidate failed. When the failure was upstream-wide, the
	// per-account locks are wrong: they take the whole pool out of service
	// for something the accounts did not do.
	if len(candidates) >= len(accounts) && len(accounts) > 1 {
		pool.UnlockAll()
		// The unlock above is for a failure every account shared. An account
		// that is out of CREDIT is a different case: its balance is its
		// own, and handing it straight back would spend another turn to
		// learn the same thing. The credit park is re-applied here.
		for email := range creditLocked {
			pool.Lock(email, "lebrel: insufficient credit", lebrelDailyReset(now))
		}
	}
	return nil, lastErr
}

// lebrelLockForCredit parks an account that ran out of credit until the
// daily reset.
//
// The park is a pause, not a death: the balance comes back at 00:00 UTC, and
// the account is in the rotation again afterwards.
func lebrelLockForCredit(pool *lebrel.Pool, email string, err error, now time.Time) {
	if pool == nil {
		return
	}
	pool.Lock(email, err.Error(), lebrelDailyReset(now))
}

// lebrelDailyReset is the instant the upstream's free allowance comes back:
// the next 00:00 UTC.
func lebrelDailyReset(now time.Time) time.Time {
	utc := now.UTC()
	return time.Date(utc.Year(), utc.Month(), utc.Day(), 0, 0, 0, 0, time.UTC).Add(24 * time.Hour)
}

// lebrelPerAccountTimeoutEnv names the environment variable that overrides
// the per-account wait.
const lebrelPerAccountTimeoutEnv = "LEBREL_ACCOUNT_TIMEOUT_MS"

// lebrelDefaultAccountTimeout bounds the wait for ONE account's answer.
//
// The rotation loop walks the pool until an account answers. Without a
// per-account bound, one account that accepts the request and then stalls
// holds the whole turn: the client waits for the gateway's first-byte
// deadline (90 s by default) and gets a 504, while 130 healthy accounts
// sit unused. Measured on the production pool on 2026-12-11: 2 of 4 turns
// through the `lebrel-free` combo died at exactly 90 s.
//
// The bound is short enough that several accounts can be tried inside the
// first-byte deadline, and long enough for a normal turn: the production
// pool answers in 2–8 s.
const lebrelDefaultAccountTimeout = 25 * time.Second

// lebrelAccountTimeout returns the per-account wait.
func lebrelAccountTimeout() time.Duration {
	raw := strings.TrimSpace(os.Getenv(lebrelPerAccountTimeoutEnv))
	if raw == "" {
		return lebrelDefaultAccountTimeout
	}
	ms, err := strconv.Atoi(raw)
	if err != nil || ms <= 0 {
		// A typo must not silently disable the bound and bring the
		// 90 s stall back.
		return lebrelDefaultAccountTimeout
	}
	return time.Duration(ms) * time.Millisecond
}

// lebrelSignIn renews a session under the account's own bound.
//
// The sign-in is part of the account's attempt, so it may not take longer
// than the attempt may: a sign-in that hangs would stall the turn exactly
// like a chat that hangs.
func lebrelSignIn(ctx context.Context, client *http.Client, account lebrel.Account, timeout time.Duration) (map[string]string, error) {
	if timeout <= 0 {
		return lebrel.SignIn(ctx, client, account.Email, account.Password)
	}
	signInCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return lebrel.SignIn(signInCtx, client, account.Email, account.Password)
}

// lebrelChatAttempt runs one chat turn on one account under its own
// deadline.
//
// The deadline is per attempt, not per turn: the point is that a stalled
// account costs its own bound and not the rest of the pool's budget.
func lebrelChatAttempt(ctx context.Context, upstream *lebrel.Client, account lebrel.Account, cookies map[string]string,
	messages []lebrel.Message, model string, maxTokens int, timeout time.Duration) (*lebrel.ChatResult, error) {
	if timeout <= 0 {
		return upstream.Chat(ctx, cookies, messages, model, maxTokens)
	}
	attemptCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	result, err := upstream.Chat(attemptCtx, cookies, messages, model, maxTokens)
	if err == nil {
		return result, nil
	}
	// The attempt's own deadline ran out. Report it as a timeout of the
	// account, not of the request: the request's context is still alive,
	// and the loop has to be able to try the next account.
	if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
		return nil, fmt.Errorf("lebrel: account %s did not answer within %s: %w", account.Email, timeout, err)
	}
	return nil, err
}

// lebrelChatCompletion is the OpenAI-shaped answer the native lane writes.
type lebrelChatCompletion struct {
	ID      string             `json:"id"`
	Object  string             `json:"object"`
	Created int64              `json:"created"`
	Model   string             `json:"model"`
	Choices []lebrelChatChoice `json:"choices"`
	Usage   map[string]int     `json:"usage"`
}

// lebrelChatChoice is one choice of the answer.
type lebrelChatChoice struct {
	Index        int           `json:"index"`
	Message      lebrelChatMsg `json:"message"`
	FinishReason string        `json:"finish_reason"`
}

// lebrelChatMsg is the assistant's message.
type lebrelChatMsg struct {
	Role      string           `json:"role"`
	Content   string           `json:"content"`
	ToolCalls []map[string]any `json:"tool_calls,omitempty"`
}

// lebrelRandomID renders a random id for a completion.
//
// It is the bridge's id shape: twelve random bytes in hex.
func lebrelRandomID() string {
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		return "000000000000000000000000"
	}
	return hex.EncodeToString(buf)
}

// lebrelFrameSeparator ends one SSE frame.
//
// The OpenAI stream format separates its frames with a blank line.
const lebrelFrameSeparator = "\n\n"
