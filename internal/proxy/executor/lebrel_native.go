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
}

// lebrelNativeMu guards the per-connection pools.
var lebrelNativeMu sync.Mutex

// lebrelNativePools holds one pool per connection.
var lebrelNativePools = map[string]*lebrelNativeState{}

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
	if ok && lebrelAccountsEqual(state.accounts, accounts) {
		return state.pool
	}
	pool := lebrel.NewPool(accounts)
	lebrelNativePools[connectionID] = &lebrelNativeState{pool: pool, accounts: accounts}
	return pool
}

// lebrelAccountsEqual reports whether two account lists are the same pool.
//
// The comparison is on the credentials and the counters: a connection whose
// account list changed gets a fresh pool, and a connection whose counters
// moved keeps the one it had.
func lebrelAccountsEqual(a, b []lebrel.Account) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Email != b[i].Email || a[i].Password != b[i].Password ||
			a[i].APIKey != b[i].APIKey || a[i].TurnsUsed != b[i].TurnsUsed ||
			a[i].Day != b[i].Day || a[i].SessionCookie() != b[i].SessionCookie() {
			return false
		}
	}
	return true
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
