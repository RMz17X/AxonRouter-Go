package chat

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"axonrouter/proxy/internal/db"
	"axonrouter/proxy/internal/db/dbtest"
	"axonrouter/proxy/internal/proxy/executor"
)

// The native Lebrel pool on the account-fallback path.
//
// The incident these cases pin (2026-12-11): the pool connection carried its
// session accounts in providerSpecificData.lebrelAccounts and no top-level
// apiKey, because the account pool IS its credential. The fallback loop in
// handleAccountFallback refuses a connection with no API key before the
// attempt is ever made, so the pool was skipped and the whole lane was
// unreachable even though tryForwardWithConnection already exempts it.
//
// The executor-level test (lebrel_native_path_test.go) cannot catch this: it
// calls tryForwardWithConnection directly, so it never walks the loop that
// decides whether a connection is even offered to it. These cases drive
// handleAccountFallback itself, against the real repository, and read the
// FallbackAttemptRecorder to prove which connections reached the executor.

const lebrelFallbackModel = "lebrel/deepseek-v4.1-flash-uncensored"

// lebrelFallbackRepo provisions a scratch PostgreSQL schema for the cases.
// They skip cleanly when no scratch database is configured, the same contract
// every DB-backed suite in this repo keeps.
func lebrelFallbackRepo(t *testing.T) *db.Repo {
	t.Helper()
	handle, _, cleanup, err := dbtest.NewSchemaHandle("lebrelfallback")
	if err != nil {
		if errors.Is(err, dbtest.ErrNoDatabase) {
			t.Skip("no database configured")
		}
		t.Fatalf("provision the scratch schema: %v", err)
	}
	t.Cleanup(cleanup)
	if err := db.EnsureCoreSchema(handle); err != nil {
		t.Fatalf("apply the schema: %v", err)
	}
	return db.NewRepo(handle)
}

// seedLebrelConnection writes one lebrel connection row.
func seedLebrelConnection(t *testing.T, repo *db.Repo, id, dataJSON string, priority int) {
	t.Helper()
	if err := repo.CreateProviderConnectionFull(id, "lebrel", "api_key", id, &priority, dataJSON); err != nil {
		t.Fatalf("seed connection %s: %v", id, err)
	}
}

// nativePoolData is the pool's shape: session accounts, no top-level apiKey.
//
// The account has turns left, so the selector offers the connection and the
// executor is reached. The native lane dials a fake upstream (see
// newLebrelFallbackServer), so this unit suite never touches lebrel.ai.
//
// The suite used to make the pool EXHAUSTED instead, as a device for "the
// upstream refuses". That was a different thing wearing the same coat: an
// exhausted account is one the selector must SKIP, so the connection was
// never offered and the case stopped proving what it claimed to prove.
func nativePoolData() string {
	day := time.Now().UTC().Format("2006-01-02")
	return fmt.Sprintf(
		`{"providerSpecificData":{"lebrelAccounts":[{"email":"pool@example.com","turnsUsed":0,"day":%q,"cookies":{"__Secure-lebrel_identity.session_token":"session-pool"}}]}}`,
		day,
	)
}

// newLebrelFallbackServer points the native lanes at a fake upstream and
// returns it.
//
// The fake refuses every request with a 500. The lane must still have REACHED
// the upstream: the credential gate under test sits in the fallback loop,
// before the executor, and a refusal from the upstream is the proof that the
// gate let the connection through.
func newLebrelFallbackServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"code":"fake_upstream","message":"the fake upstream refuses"}}`))
	}))
	t.Cleanup(srv.Close)
	executor.SetLebrelNativeBaseURLForTest(srv.URL)
	t.Cleanup(func() { executor.SetLebrelNativeBaseURLForTest("") })
	return srv
}

// lebrelRequestBody is a minimal chat-completions request for the lane.
func lebrelRequestBody() []byte {
	return []byte(`{"model":"` + lebrelFallbackModel + `","messages":[{"role":"user","content":"hi"}]}`)
}

// lebrelAttempted reports whether the recorder saw an attempt for connID.
func lebrelAttempted(attempts []FallbackAttempt, connID string) bool {
	for _, attempt := range attempts {
		if attempt.ConnectionID == connID {
			return true
		}
	}
	return false
}

// (a) A native pool with no top-level apiKey reaches the executor.
//
// There is no upstream, so the attempt fails — but it has to fail at the
// upstream, after the credential gate, not be skipped for a missing key.
func TestNativeLebrelPoolPassesTheFallbackCredentialGate(t *testing.T) {
	repo := lebrelFallbackRepo(t)
	seedLebrelConnection(t, repo, "lebrel-pool", nativePoolData(), 1)
	newLebrelFallbackServer(t)

	h := NewChatHandler(repo)
	recorder := NewFallbackAttemptRecorder()
	ctx := WithFallbackAttemptRecorder(context.Background(), recorder)

	err := h.handleAccountFallback(ctx, httptest.NewRecorder(), "lebrel", lebrelFallbackModel,
		"", lebrelRequestBody(), false, false, "/v1/chat/completions")

	if !lebrelAttempted(recorder.Snapshot(), "lebrel-pool") {
		t.Fatalf("the native pool never reached the executor; attempts=%+v err=%v", recorder.Snapshot(), err)
	}
	if err != nil && strings.Contains(err.Error(), "has no API key") {
		t.Fatalf("the native pool was refused for a missing API key: %v", err)
	}
}

// (b) A stale apiKey-only row ahead of the pool does not block it.
//
// The ledger the incident left behind: per-account lebrel rows with a key but
// neither a bridge URL nor session accounts, ordered before the pool. They
// cannot serve, and must be skipped without spending the request's attempt
// budget — otherwise the loop exhausts its ten attempts on them and returns a
// config error before the pool is ever offered.
func TestStaleLebrelRowDoesNotBlockTheNativePool(t *testing.T) {
	repo := lebrelFallbackRepo(t)
	seedLebrelConnection(t, repo, "lebrel-stale-row", `{"apiKey":"stale-key"}`, 1)
	seedLebrelConnection(t, repo, "lebrel-pool", nativePoolData(), 2)
	newLebrelFallbackServer(t)

	h := NewChatHandler(repo)
	recorder := NewFallbackAttemptRecorder()
	ctx := WithFallbackAttemptRecorder(context.Background(), recorder)

	err := h.handleAccountFallback(ctx, httptest.NewRecorder(), "lebrel", lebrelFallbackModel,
		"", lebrelRequestBody(), false, false, "/v1/chat/completions")

	attempts := recorder.Snapshot()
	if !lebrelAttempted(attempts, "lebrel-pool") {
		t.Fatalf("the pool behind the stale row was never attempted; attempts=%+v err=%v", attempts, err)
	}
	if lebrelAttempted(attempts, "lebrel-stale-row") {
		t.Fatalf("the unusable row consumed an attempt instead of being skipped: %+v", attempts)
	}
	if err != nil {
		msg := err.Error()
		if strings.Contains(msg, "needs the bridge URL") || strings.Contains(msg, "no available connections") {
			t.Fatalf("the stale row blocked the pool: %v", err)
		}
	}
}

// (c) Bridge mode (baseUrl + key) is unchanged by the native-lane gate: the
// request still reaches the bridge and still carries its bearer key.
func TestLebrelBridgeModeIsUnchangedByTheNativeGate(t *testing.T) {
	repo := lebrelFallbackRepo(t)

	var mu sync.Mutex
	var gotAuth, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"chatcmpl-bridge","object":"chat.completion","created":1,"model":"` + lebrelFallbackModel + `","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer srv.Close()

	seedLebrelConnection(t, repo, "lebrel-bridge", `{"apiKey":"bridge-key","baseUrl":"`+srv.URL+`"}`, 1)

	h := NewChatHandler(repo)
	rec := httptest.NewRecorder()

	err := h.handleAccountFallback(context.Background(), rec, "lebrel", lebrelFallbackModel,
		"", lebrelRequestBody(), false, false, "/v1/chat/completions")
	if err != nil {
		t.Fatalf("bridge mode failed: %v", err)
	}

	mu.Lock()
	auth, path := gotAuth, gotPath
	mu.Unlock()
	if auth != "Bearer bridge-key" {
		t.Fatalf("bridge mode sent Authorization %q, want %q", auth, "Bearer bridge-key")
	}
	if !strings.HasSuffix(path, "/chat/completions") {
		t.Fatalf("bridge mode dialled %q, not a chat-completions route", path)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("bridge mode answered HTTP %d: %s", rec.Code, rec.Body.String())
	}
}
