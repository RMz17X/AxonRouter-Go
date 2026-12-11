package executor

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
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
func lebrelCredentialsEqual(a, b []lebrel.Account) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Email != b[i].Email || a[i].Password != b[i].Password ||
			a[i].APIKey != b[i].APIKey || a[i].SessionCookie() != b[i].SessionCookie() {
			return false
		}
	}
	return true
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
	if lebrelCountersEqual(state.persisted, current) {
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
	// Only the counters move. The credentials stay as the operator's import
	// left them, so a write can never lose a session cookie. The picture
	// counters ride along: the two allowances are spent and persisted
	// independently, and a write that carried only the chat counter would
	// hand the same 20 pictures out again after a restart.
	counters := map[string]int{}
	images := map[string]int{}
	for _, account := range current {
		counters[account.Email] = account.TurnsUsed
		images[account.Email] = account.ImagesUsed
	}
	for _, item := range accounts {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		email, _ := entry["email"].(string)
		used, ok := counters[email]
		if !ok {
			continue
		}
		entry["turnsUsed"] = used
		entry["day"] = accountDay(current, email)
		entry["imagesUsed"] = images[email]
		entry["imageDay"] = accountImageDay(current, email)
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return
	}
	if err := req.ConnUpdater.UpdateConnectionData(req.ConnectionID, string(encoded)); err != nil {
		log.Warn("lebrel", "could not store the turn counters", "conn", req.ConnectionID, "error", err)
	}
}

// accountDay returns the UTC day an account's counter belongs to.
func accountDay(accounts []lebrel.Account, email string) string {
	for _, account := range accounts {
		if account.Email == email {
			return account.Day
		}
	}
	return ""
}

// accountImageDay returns the UTC day an account's picture counter belongs to.
func accountImageDay(accounts []lebrel.Account, email string) string {
	for _, account := range accounts {
		if account.Email == email {
			return account.ImageDay
		}
	}
	return ""
}

// lebrelCountersEqual reports whether two account lists carry the same
// counters.
func lebrelCountersEqual(a, b []lebrel.Account) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Email != b[i].Email || a[i].TurnsUsed != b[i].TurnsUsed || a[i].Day != b[i].Day ||
			a[i].ImagesUsed != b[i].ImagesUsed || a[i].ImageDay != b[i].ImageDay {
			return false
		}
	}
	return true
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
func lebrelNativeRun(ctx context.Context, client *http.Client, req *Request, pool *lebrel.Pool, accounts []lebrel.Account,
	messages []lebrel.Message, model string, maxTokens int) (*lebrelNativeChat, error) {
	now := time.Now()
	candidates := pool.Candidates(now)
	if len(candidates) == 0 {
		return nil, lebrel.ErrAccountExhausted
	}
	upstream := lebrel.NewClient(lebrel.WithHTTPClient(client))
	lastErr := error(nil)
	for _, account := range candidates {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		result, err := upstream.Chat(ctx, account.Cookies, messages, model, maxTokens)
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
		lastErr = err
		// A session that expired is the account's problem, and it is
		// fixable: sign in again and retry the turn once.
		if errors.Is(err, lebrel.ErrSessionExpired) && account.Password != "" {
			fresh, signInErr := lebrel.SignIn(ctx, client, account.Email, account.Password)
			if signInErr != nil {
				pool.Lock(account.Email, "re-login failed: "+signInErr.Error(), now.Add(5*time.Minute))
				continue
			}
			pool.UpdateSession(account.Email, fresh)
			result, retryErr := upstream.Chat(ctx, fresh, messages, model, maxTokens)
			if retryErr == nil {
				pool.NoteTurn(account.Email, now)
				lebrelPersistCounters(req, pool)
				return &lebrelNativeChat{text: result.Text, account: account.Email}, nil
			}
			err = retryErr
			if errors.Is(err, lebrel.ErrModelNotAllowed) {
				return nil, err
			}
			lastErr = err
		}
		// The account failed: park it. A session refusal parks the account
		// for longer than a transient failure.
		lock := 60 * time.Second
		if errors.Is(err, lebrel.ErrSessionExpired) {
			lock = 600 * time.Second
		}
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
	}
	return nil, lastErr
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
	Role    string `json:"role"`
	Content string `json:"content"`
}

// openAIMessagesFromBody reads the message array out of an OpenAI chat
// request.
//
// The array is read as raw JSON values rather than into a typed struct,
// because a message's content may be a string or an array of content parts
// and the upstream wants the text of both.
func openAIMessagesFromBody(body []byte) []jsontext.Value {
	var payload struct {
		Messages []jsontext.Value `json:"messages"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil
	}
	return payload.Messages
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
