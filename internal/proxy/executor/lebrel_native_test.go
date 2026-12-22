package executor

import (
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	json "encoding/json/v2"

	"axonrouter/proxy/internal/lebrel"
)

// The credit refusal rotates the pool.
//
// An account with an empty balance is alive: its cookie works and its
// balance comes back at the daily reset. The lane parks it until the reset
// and asks the next candidate — it does not sign in again and it does not
// mark the account dead, because a dead account never comes back at all.
func TestLebrelCreditRefusalRotatesToTheNextAccount(t *testing.T) {
	lebrelCreditServer(t, []string{"tok-empty"}, "the second account answers")
	client, transport := lebrelCreditClient(t)
	accounts := []lebrel.Account{
		{Email: "empty@example.com", Password: "pw-empty",
			Cookies: map[string]string{lebrel.SessionCookieName: "tok-empty"}},
		{Email: "good@example.com", Password: "pw-good",
			Cookies: map[string]string{lebrel.SessionCookieName: "tok-good"}},
	}
	pool := lebrel.NewPool(accounts)
	req := &Request{Ctx: t.Context(), Client: client, Provider: "lebrel", ConnectionID: "lebrel-credit-rotate"}
	chat, err := lebrelNativeRun(t.Context(), client, req, pool, accounts,
		[]lebrel.Message{{Role: "user", Content: "hi"}}, lebrel.ModelDeepSeek, 16)
	if err != nil {
		t.Fatalf("lebrelNativeRun() error = %v", err)
	}
	if chat.account != "good@example.com" {
		t.Errorf("the answer came from %q, want good@example.com", chat.account)
	}
	if !strings.Contains(chat.text, "the second account answers") {
		t.Errorf("the answer text is %q, want the second account's answer", chat.text)
	}
	// The empty account is parked, not dead. A dead account never comes
	// back; a parked one comes back at the daily reset.
	if got := pool.DeadCount(); got != 0 {
		t.Errorf("the pool holds %d dead accounts, want 0 — a credit refusal is not a dead account", got)
	}
	now := time.Now()
	if got := pool.LockedCount(now); got != 1 {
		t.Errorf("the pool holds %d locked accounts, want 1 — the empty account is parked", got)
	}
	// The park runs to the next UTC midnight: the account is out of the
	// rotation now and back in it after the reset.
	if got := len(pool.Candidates(now)); got != 1 {
		t.Errorf("the pool offers %d accounts now, want 1", got)
	}
	if got := len(pool.Candidates(lebrelCreditTestReset(now))); got != 2 {
		t.Errorf("the pool offers %d accounts after the daily reset, want 2", got)
	}
	// No re-login was attempted: a credit refusal is not a session
	// refusal, so the lane must not spend a sign-in on an account whose
	// balance is empty.
	if got := transport.reloginAttempts(); got != 0 {
		t.Errorf("the lane attempted %d sign-ins, want 0", got)
	}
}

// A pool where every account is out of credit stays parked.
//
// The upstream-wide unlock below is for a failure every account SHARED.
// An empty balance belongs to one account, so the credit park survives the
// unlock: handing the empty account straight back would spend another turn
// to learn the same thing.
func TestLebrelCreditParkSurvivesThePoolUnlock(t *testing.T) {
	lebrelCreditServer(t, []string{"tok-a", "tok-b"}, "never answered")
	client, transport := lebrelCreditClient(t)
	accounts := []lebrel.Account{
		{Email: "a@example.com", Password: "pw-a",
			Cookies: map[string]string{lebrel.SessionCookieName: "tok-a"}},
		{Email: "b@example.com", Password: "pw-b",
			Cookies: map[string]string{lebrel.SessionCookieName: "tok-b"}},
	}
	pool := lebrel.NewPool(accounts)
	req := &Request{Ctx: t.Context(), Client: client, Provider: "lebrel", ConnectionID: "lebrel-credit-unlock"}
	_, err := lebrelNativeRun(t.Context(), client, req, pool, accounts,
		[]lebrel.Message{{Role: "user", Content: "hi"}}, lebrel.ModelDeepSeek, 16)
	if err == nil {
		t.Fatal("the run answered although every account was out of credit")
	}
	if !errors.Is(err, lebrel.ErrAccountExhausted) {
		t.Errorf("error = %v, want ErrAccountExhausted", err)
	}
	now := time.Now()
	if got := pool.LockedCount(now); got != 2 {
		t.Errorf("the pool holds %d locked accounts, want 2 — the credit park survives the unlock", got)
	}
	if got := pool.DeadCount(); got != 0 {
		t.Errorf("the pool holds %d dead accounts, want 0", got)
	}
	if got := transport.reloginAttempts(); got != 0 {
		t.Errorf("the lane attempted %d sign-ins, want 0", got)
	}
}

// lebrelCreditTestReset is the next 00:00 UTC.
//
// The test spells the instant out instead of calling the lane's own
// helper, so a wrong park length is caught here rather than hidden by a
// helper that has the same mistake.
func lebrelCreditTestReset(now time.Time) time.Time {
	utc := now.UTC()
	return time.Date(utc.Year(), utc.Month(), utc.Day(), 0, 0, 0, 0, time.UTC).Add(24 * time.Hour)
}

// lebrelCreditServer is a fake upstream that refuses the accounts whose
// session token is in creditTokens for lack of credit, and answers the
// others.
//
// The refusal is sealed the way the upstream seals its refusals, so the
// lane reads the upstream's own words.
func lebrelCreditServer(t *testing.T, creditTokens []string, answer string) *httptest.Server {
	t.Helper()
	up := newLebrelFakeUpstream(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case lebrel.EncryptionPath:
			up.serveEncryptionMeta(w)
		case lebrel.ChatEncryptedPath:
			clientEnc, err := hex.DecodeString(r.Header.Get(lebrel.EncHeader))
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			cookie := r.Header.Get("Cookie")
			refused := false
			for _, token := range creditTokens {
				if strings.Contains(cookie, token) {
					refused = true
					break
				}
			}
			var body []byte
			if refused {
				encoded, err := json.Marshal(map[string]any{"error": map[string]any{
					"code":    "insufficient_credit",
					"message": "Insufficient credit balance to reserve this request",
				}})
				if err != nil {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				body = encoded
			} else {
				body = []byte(lebrelFakeAnswer(answer))
			}
			sealed, err := up.sealResponse(clientEnc, body)
			if err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.Header().Set(lebrel.NonceHeader, hex.EncodeToString(up.respNonce))
			w.Header().Set("Content-Type", "application/json")
			if refused {
				w.WriteHeader(http.StatusForbidden)
			} else {
				w.WriteHeader(http.StatusOK)
			}
			_, _ = w.Write(sealed)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	previous := lebrelNativeBaseURL
	lebrelNativeBaseURL = srv.URL
	t.Cleanup(func() { lebrelNativeBaseURL = previous })
	return srv
}

// lebrelCreditTransport keeps the test off the network and counts the
// sign-ins the lane attempts.
//
// The only request the lane can make outside the fake upstream is the
// sign-in, so every off-machine request is a re-login attempt.
type lebrelCreditTransport struct {
	mu       sync.Mutex
	relogins int
}

// RoundTrip sends the request to the fake upstream, or refuses to leave
// the machine.
func (t *lebrelCreditTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	host := req.URL.Hostname()
	if host != "127.0.0.1" && host != "localhost" {
		t.mu.Lock()
		t.relogins++
		t.mu.Unlock()
		return nil, fmt.Errorf("lebrel: the test must not reach %s", host)
	}
	return http.DefaultTransport.RoundTrip(req)
}

// reloginAttempts returns how many sign-ins the lane attempted.
func (t *lebrelCreditTransport) reloginAttempts() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.relogins
}

// lebrelCreditClient builds the client the lane talks through.
func lebrelCreditClient(t *testing.T) (*http.Client, *lebrelCreditTransport) {
	t.Helper()
	transport := &lebrelCreditTransport{}
	return &http.Client{Transport: transport, Timeout: 10 * time.Second}, transport
}

// A connection without accounts is a bridge connection: the plain OpenAI
// forwarder serves it, exactly as before the native lane existed.
func TestNativeLebrelEnabled(t *testing.T) {
	tests := []struct {
		name     string
		connData map[string]any
		want     bool
	}{
		{name: "no provider data at all", connData: nil, want: false},
		{name: "an empty map", connData: map[string]any{}, want: false},
		{name: "no accounts field", connData: map[string]any{"baseUrl": "http://127.0.0.1:8897"}, want: false},
		{name: "a nil accounts field", connData: map[string]any{LebrelAccountsKey: nil}, want: false},
		{name: "an empty account list", connData: map[string]any{LebrelAccountsKey: []any{}}, want: false},
		{name: "one account", connData: map[string]any{LebrelAccountsKey: []any{
			map[string]any{"email": "a@example.com"},
		}}, want: true},
		{name: "a pasted account file", connData: map[string]any{
			LebrelAccountsKey: "{\"email\":\"a@example.com\"}\n",
		}, want: true},
		{name: "a typed account list", connData: map[string]any{
			LebrelAccountsKey: []lebrel.Account{{Email: "a@example.com"}},
		}, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NativeLebrelEnabled(tt.connData); got != tt.want {
				t.Errorf("NativeLebrelEnabled() = %v, want %v", got, tt.want)
			}
		})
	}
}

// The account pool is read out of the connection's provider-specific data.
func TestLebrelAccountsFromConnData(t *testing.T) {
	tests := []struct {
		name     string
		connData map[string]any
		want     int
		wantErr  bool
	}{
		{name: "no provider data", connData: nil, want: 0},
		{name: "no accounts field", connData: map[string]any{"baseUrl": "x"}, want: 0},
		{
			name: "decoded accounts",
			connData: map[string]any{LebrelAccountsKey: []any{
				map[string]any{
					"email":    "a@example.com",
					"password": "pw",
					"cookies":  map[string]any{"__Secure-lebrel_identity.session_token": "tok"},
				},
			}},
			want: 1,
		},
		{
			name: "an account without an email is skipped",
			connData: map[string]any{LebrelAccountsKey: []any{
				map[string]any{"password": "pw"},
			}},
			want: 0,
		},
		{
			name:     "a pasted account file",
			connData: map[string]any{LebrelAccountsKey: "{\"email\":\"a@example.com\",\"cookies\":{\"__Secure-lebrel_identity.session_token\":\"tok\"}}\n"},
			want:     1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			accounts, err := LebrelAccountsFromConnData(tt.connData)
			if (err != nil) != tt.wantErr {
				t.Fatalf("LebrelAccountsFromConnData() error = %v, wantErr %v", err, tt.wantErr)
			}
			if len(accounts) != tt.want {
				t.Fatalf("LebrelAccountsFromConnData() returned %d accounts, want %d", len(accounts), tt.want)
			}
		})
	}
}

// The pool is kept per connection, so two connections never share a
// rotation state, and a connection whose accounts changed gets a fresh one.
func TestLebrelPoolForIsPerConnection(t *testing.T) {
	accountsA := []lebrel.Account{{
		Email:   "a@example.com",
		Cookies: map[string]string{"__Secure-lebrel_identity.session_token": "tok-a"},
	}}
	accountsB := []lebrel.Account{{
		Email:   "b@example.com",
		Cookies: map[string]string{"__Secure-lebrel_identity.session_token": "tok-b"},
	}}
	defer ForgetLebrelPool("conn-a")
	defer ForgetLebrelPool("conn-b")

	poolA := lebrelPoolFor("conn-a", accountsA)
	poolB := lebrelPoolFor("conn-b", accountsB)
	if poolA == poolB {
		t.Fatalf("two connections share one pool")
	}
	// The same connection with the same accounts keeps its pool: the turn
	// counters must survive a request.
	if again := lebrelPoolFor("conn-a", accountsA); again != poolA {
		t.Fatalf("the pool was rebuilt for an unchanged connection")
	}
	// A changed account list gets a fresh pool.
	changed := []lebrel.Account{{
		Email:   "a@example.com",
		Cookies: map[string]string{"__Secure-lebrel_identity.session_token": "tok-a2"},
	}}
	if fresh := lebrelPoolFor("conn-a", changed); fresh == poolA {
		t.Fatalf("the pool was kept for a changed account list")
	}
}

// The pool's rotation state survives a request, so the same account is not
// handed out twice.
func TestLebrelPoolKeepsItsRotationState(t *testing.T) {
	accounts := []lebrel.Account{{
		Email:   "a@example.com",
		Cookies: map[string]string{"__Secure-lebrel_identity.session_token": "tok-a"},
	}}
	defer ForgetLebrelPool("conn-rotation")
	pool := lebrelPoolFor("conn-rotation", accounts)
	first := pool.Candidates(time.Now())
	if len(first) != 1 {
		t.Fatalf("Candidates() returned %d accounts, want 1", len(first))
	}
	pool.NoteTurn(first[0].Email, time.Now())
	again := lebrelPoolFor("conn-rotation", accounts)
	if again != pool {
		t.Fatalf("the pool was rebuilt, so the turn counter was lost")
	}
	snapshot := again.Snapshot()
	if snapshot[0].TurnsUsed != 1 {
		t.Errorf("turns used = %d, want 1", snapshot[0].TurnsUsed)
	}
}
