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
)

// The 405 rotation on the account-fallback path.
//
// The incident these cases pin (2026-12-20, production v1.10.159): the
// MiniMax Code edge answered one account with an Aliyun HTML 405 page
// (`<!doctypehtml>…errors.aliyun.com…`) while the same model served 200s
// on the other ~6,278 accounts. 405 classified as request-scoped, so
// nothing was locked, and the resolver was handed an empty exclusion list
// — so the SAME account was dialled again inside the same request (three
// attempts at 22:18:48) until the request died.
//
// These cases drive handleAccountFallback itself, against the real
// repository, and read the FallbackAttemptRecorder to prove which
// connections reached the executor and how often.

const (
	upstream405Provider = "deepseek"
	upstream405Model    = "deepseek-chat"
)

// aliyun405Body is the edge page measured in production. The mangled
// doctype (the space eaten) is the real shape, so the classifier has to
// recognise it as an HTML page and not as an API payload.
const aliyun405Body = `<!doctypehtml><html lang="zh-cn"><head><title>405</title></head><body>errors.aliyun.com</body></html>`

// upstream405Repo provisions a scratch PostgreSQL schema for the cases.
// They skip cleanly when no scratch database is configured, the same
// contract every DB-backed suite in this repo keeps.
func upstream405Repo(t *testing.T) *db.Repo {
	t.Helper()
	handle, _, cleanup, err := dbtest.NewSchemaHandle("upstream405")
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

// seedUpstream405Connection writes one connection row pointing at the
// fake upstream. The base URL rides on the connection, so two connections
// can be served by two different upstreams.
func seedUpstream405Connection(t *testing.T, repo *db.Repo, id, key, baseURL string, priority int) {
	t.Helper()
	seedUpstream405ConnectionFor(t, repo, upstream405Provider, id, key, baseURL, priority)
}

// seedUpstream405ConnectionFor is the same row on a named provider, for the
// case that drives a lane other than the OpenAI one.
func seedUpstream405ConnectionFor(t *testing.T, repo *db.Repo, provider, id, key, baseURL string, priority int) {
	t.Helper()
	data := fmt.Sprintf(`{"apiKey":%q,"baseUrl":%q}`, key, baseURL)
	if err := repo.CreateProviderConnectionFull(id, provider, "apikey", id, &priority, data); err != nil {
		t.Fatalf("seed connection %s: %v", id, err)
	}
}

// upstream405RequestBody is a minimal chat-completions request.
func upstream405RequestBody() []byte {
	return []byte(`{"model":"` + upstream405Model + `","messages":[{"role":"user","content":"hi"}]}`)
}

// upstream405SuccessBody is the 200 the healthy account answers with.
func upstream405SuccessBody() string {
	return `{"id":"chatcmpl-ok","object":"chat.completion","created":1,"model":"` + upstream405Model +
		`","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],` +
		`"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`
}

// upstream405ClaudeSuccessBody is the 200 the healthy account answers with
// on the Claude Messages lanes.
func upstream405ClaudeSuccessBody() string {
	return `{"id":"msg_01","type":"message","role":"assistant","model":"MiniMax-M3.1-Flash",` +
		`"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn",` +
		`"usage":{"input_tokens":1,"output_tokens":1}}`
}

// upstream405Server answers per credential: the keys listed in refused
// get the Aliyun 405 page, every other key gets a 200. The returned
// counter says how many requests each credential drew, so a case can
// prove how often an account was dialled.
//
// The 200 body follows the route the request came in on: the Claude
// Messages lanes (the MiniMax Code executor) expect a `content[]` reply,
// the OpenAI lanes a `choices[]` one. The upstream's wire shape is the
// provider's own, so the fake upstream answers in that shape too.
// upstream405Fake is the fake upstream: it answers per credential and
// remembers what each credential saw.
type upstream405Fake struct {
	mu     sync.Mutex
	counts map[string]int
	paths  map[string]string
}

// hits says how many requests a credential drew.
func (f *upstream405Fake) hits(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.counts[key]
}

// path says which route a credential's request landed on.
func (f *upstream405Fake) path(key string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.paths[key]
}

// upstream405Server answers per credential: the keys listed in refused
// get the Aliyun 405 page, every other key gets a 200. The counters say
// how often an account was dialled and which route it dialled, so a case
// can prove both.
//
// The 200 body follows the route the request came in on: the Claude
// Messages lanes (the MiniMax Code executor) expect a `content[]` reply,
// the OpenAI lanes a `choices[]` one. The upstream's wire shape is the
// provider's own, so the fake upstream answers in that shape too.
func upstream405Server(t *testing.T, refused ...string) (*httptest.Server, *upstream405Fake) {
	t.Helper()
	fake := &upstream405Fake{counts: map[string]int{}, paths: map[string]string{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		fake.mu.Lock()
		fake.counts[key]++
		fake.paths[key] = r.URL.Path
		fake.mu.Unlock()
		for _, bad := range refused {
			if key == bad {
				w.Header().Set("Content-Type", "text/html")
				w.WriteHeader(http.StatusMethodNotAllowed)
				_, _ = w.Write([]byte(aliyun405Body))
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if strings.HasSuffix(r.URL.Path, "/messages") {
			_, _ = w.Write([]byte(upstream405ClaudeSuccessBody()))
			return
		}
		_, _ = w.Write([]byte(upstream405SuccessBody()))
	}))
	t.Cleanup(srv.Close)
	return srv, fake
}

// upstream405Attempts counts how many times a connection was dialled.
func upstream405Attempts(attempts []FallbackAttempt, connID string) int {
	n := 0
	for _, attempt := range attempts {
		if attempt.ConnectionID == connID {
			n++
		}
	}
	return n
}

// upstream405Status returns the status the recorder saw for a connection.
func upstream405Status(attempts []FallbackAttempt, connID string) int {
	for _, attempt := range attempts {
		if attempt.ConnectionID == connID {
			return attempt.StatusCode
		}
	}
	return 0
}

// upstream405Row is the slice of a connection row these cases assert on.
type upstream405Row struct {
	data string
}

// modelLocked reports whether the row carries a per-model lock.
func (r *upstream405Row) modelLocked(model string) bool {
	return strings.Contains(r.data, "modelLock_"+model)
}

// cooledDown reports whether the row carries an account-scoped cooldown.
func (r *upstream405Row) cooledDown() bool {
	until, ok := db.ConnectionCooldownUntil(r.data)
	return ok && until.After(time.Now().UTC())
}

// upstream405Connection reads a connection row straight from the database,
// so the assertions see what the lock writers persisted rather than what
// a cache still holds.
func upstream405Connection(t *testing.T, repo *db.Repo, id string) *upstream405Row {
	t.Helper()
	conn, err := repo.GetProviderConnectionByID(id)
	if err != nil {
		t.Fatalf("read connection %s: %v", id, err)
	}
	if conn == nil {
		t.Fatalf("connection %s is gone", id)
	}
	return &upstream405Row{data: conn.Data}
}

// (a) A 405 HTML page rotates to the next candidate and the request
// succeeds there.
//
// The failing account is the FIRST candidate, so this proves the chain
// moves on rather than dying on the account that answered wrongly.
func TestUpstream405HTMLRotatesToNextAccount(t *testing.T) {
	ResetProviderBreaker()
	repo := upstream405Repo(t)
	srv, _ := upstream405Server(t, "key-a")
	seedUpstream405Connection(t, repo, "conn-a", "key-a", srv.URL, 1)
	seedUpstream405Connection(t, repo, "conn-b", "key-b", srv.URL, 2)

	h := NewChatHandler(repo)
	recorder := NewFallbackAttemptRecorder()
	ctx := WithFallbackAttemptRecorder(context.Background(), recorder)
	rec := httptest.NewRecorder()

	err := h.handleAccountFallback(ctx, rec, upstream405Provider, upstream405Model,
		"", upstream405RequestBody(), false, false, "/v1/chat/completions")
	if err != nil {
		t.Fatalf("the 405 did not rotate to the next account: %v", err)
	}

	attempts := recorder.Snapshot()
	if got := upstream405Status(attempts, "conn-a"); got != http.StatusMethodNotAllowed {
		t.Fatalf("the failing account was not recorded as a 405: status=%d attempts=%+v", got, attempts)
	}
	if got := upstream405Status(attempts, "conn-b"); got != http.StatusOK {
		t.Fatalf("the healthy account was not reached: status=%d attempts=%+v", got, attempts)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("the request answered HTTP %d: %s", rec.Code, rec.Body.String())
	}
}

// (b) The account that answered 405 is cooled down and locked.
//
// Without the lock the account comes back on the next request and eats
// the same failure again — which is what the production log showed.
func TestUpstream405HTMLLocksAndCoolsTheAccount(t *testing.T) {
	ResetProviderBreaker()
	repo := upstream405Repo(t)
	srv, _ := upstream405Server(t, "key-a")
	seedUpstream405Connection(t, repo, "conn-a", "key-a", srv.URL, 1)
	seedUpstream405Connection(t, repo, "conn-b", "key-b", srv.URL, 2)

	h := NewChatHandler(repo)
	recorder := NewFallbackAttemptRecorder()
	ctx := WithFallbackAttemptRecorder(context.Background(), recorder)

	if err := h.handleAccountFallback(ctx, httptest.NewRecorder(), upstream405Provider, upstream405Model,
		"", upstream405RequestBody(), false, false, "/v1/chat/completions"); err != nil {
		t.Fatalf("the 405 did not rotate to the next account: %v", err)
	}

	failed := upstream405Connection(t, repo, "conn-a")
	if !failed.modelLocked(upstream405Model) {
		t.Fatalf("the 405 account carries no model lock: %s", failed.data)
	}
	if !failed.cooledDown() {
		t.Fatalf("the 405 account carries no account cooldown: %s", failed.data)
	}

	healthy := upstream405Connection(t, repo, "conn-b")
	if healthy.modelLocked(upstream405Model) || healthy.cooledDown() {
		t.Fatalf("the healthy account was locked as well: %s", healthy.data)
	}
}

// (c) The same connection is never dialled twice in one request.
//
// The production run dialled the same account three times at 22:18:48
// and twice more at 22:18:50 before the request died.
func TestUpstream405NeverRetriesTheSameConnection(t *testing.T) {
	ResetProviderBreaker()
	repo := upstream405Repo(t)
	srv, fake := upstream405Server(t, "key-a", "key-b")
	seedUpstream405Connection(t, repo, "conn-a", "key-a", srv.URL, 1)
	seedUpstream405Connection(t, repo, "conn-b", "key-b", srv.URL, 2)

	h := NewChatHandler(repo)
	recorder := NewFallbackAttemptRecorder()
	ctx := WithFallbackAttemptRecorder(context.Background(), recorder)

	err := h.handleAccountFallback(ctx, httptest.NewRecorder(), upstream405Provider, upstream405Model,
		"", upstream405RequestBody(), false, false, "/v1/chat/completions")
	if err == nil {
		t.Fatalf("the request succeeded although every candidate answered 405")
	}

	attempts := recorder.Snapshot()
	if got := upstream405Attempts(attempts, "conn-a"); got != 1 {
		t.Fatalf("the failing account was dialled %d times in one request: %+v", got, attempts)
	}
	if got := upstream405Attempts(attempts, "conn-b"); got != 1 {
		t.Fatalf("the second account was dialled %d times in one request: %+v", got, attempts)
	}
	if got := fake.hits("key-a"); got != 1 {
		t.Fatalf("the upstream saw %d requests for the failing account, want 1", got)
	}
	if got := fake.hits("key-b"); got != 1 {
		t.Fatalf("the upstream saw %d requests for the second account, want 1", got)
	}
}

// (d) When every candidate answers 405, the upstream error is returned
// once — the existing shape, with the upstream's own status and body.
func TestUpstream405EveryCandidateFailsReturnsUpstreamError(t *testing.T) {
	ResetProviderBreaker()
	repo := upstream405Repo(t)
	srv, _ := upstream405Server(t, "key-a", "key-b")
	seedUpstream405Connection(t, repo, "conn-a", "key-a", srv.URL, 1)
	seedUpstream405Connection(t, repo, "conn-b", "key-b", srv.URL, 2)

	h := NewChatHandler(repo)
	recorder := NewFallbackAttemptRecorder()
	ctx := WithFallbackAttemptRecorder(context.Background(), recorder)

	err := h.handleAccountFallback(ctx, httptest.NewRecorder(), upstream405Provider, upstream405Model,
		"", upstream405RequestBody(), false, false, "/v1/chat/completions")
	if err == nil {
		t.Fatalf("the request succeeded although every candidate answered 405")
	}
	var ue *upstreamError
	if !errors.As(err, &ue) {
		t.Fatalf("the failure is not the upstream error shape: %T %v", err, err)
	}
	if ue.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("the upstream error carries status %d, want 405", ue.StatusCode)
	}
	if !strings.Contains(string(ue.Body), "errors.aliyun.com") {
		t.Fatalf("the upstream error lost the upstream body: %s", ue.Body)
	}
	attempts := recorder.Snapshot()
	if got := len(attempts); got != 2 {
		t.Fatalf("the chain dialled %d accounts, want 2: %+v", got, attempts)
	}
}

// (g) The rotation sweep does not re-pick the account that just failed.
//
// The chain only consults the strategy sweep when the pinned candidate is
// ineligible, so a candidate that is already in cooldown is what opens the
// sweep. Without the request's exclusions travelling into the resolver,
// the sweep answered with the account that had just answered 405 — the
// production run dialled that same account three times at 22:18:48 and
// twice more at 22:18:50 before the request died.
func TestUpstream405RotationSweepSkipsTheFailedAccount(t *testing.T) {
	ResetProviderBreaker()
	repo := upstream405Repo(t)
	srv, fake := upstream405Server(t, "key-a")
	seedUpstream405Connection(t, repo, "conn-a", "key-a", srv.URL, 1)
	// The second candidate is already in cooldown, so the resolver cannot
	// answer with it and falls through to the strategy sweep.
	seedUpstream405Connection(t, repo, "conn-b", "key-b", srv.URL, 2)
	seedUpstream405Connection(t, repo, "conn-c", "key-c", srv.URL, 3)
	until := time.Now().UTC().Add(10 * time.Minute).Format(time.RFC3339)
	if err := repo.ReplaceProviderConnectionPayload("conn-b", "conn-b",
		fmt.Sprintf(`{"apiKey":"key-b","baseUrl":%q,"rateLimitedUntil":%q}`, srv.URL, until)); err != nil {
		t.Fatalf("put conn-b in cooldown: %v", err)
	}

	h := NewChatHandler(repo)
	recorder := NewFallbackAttemptRecorder()
	ctx := WithFallbackAttemptRecorder(context.Background(), recorder)

	if err := h.handleAccountFallback(ctx, httptest.NewRecorder(), upstream405Provider, upstream405Model,
		"", upstream405RequestBody(), false, false, "/v1/chat/completions"); err != nil {
		t.Fatalf("the request failed although a healthy account was free: %v", err)
	}

	if got := fake.hits("key-a"); got != 1 {
		t.Fatalf("the account that answered 405 was dialled %d times in one request", got)
	}
	attempts := recorder.Snapshot()
	if got := upstream405Attempts(attempts, "conn-a"); got != 1 {
		t.Fatalf("the failing account was dialled %d times in one request: %+v", got, attempts)
	}
	if got := upstream405Status(attempts, "conn-c"); got != http.StatusOK {
		t.Fatalf("the healthy account was not reached: status=%d attempts=%+v", got, attempts)
	}
}

// (h) The production lane itself rotates.
//
// The incident happened on `minimax-code-global`, whose executor speaks the
// Claude Messages wire (`ForwardMinimaxCode`), not the OpenAI Chat
// Completions wire the cases above use. The 405 arrives through a different
// executor, a different body shape (Claude Messages instead of
// `choices[]`) and a different provider config, so the rotation has to be
// proven on that lane too — a case on the OpenAI wire does not speak for it.
//
// This case drives the same lane the incident did: the MiniMax Code global
// provider, the Claude Messages endpoint, and the Aliyun HTML 405 page as
// the upstream's answer.
func TestUpstream405MinimaxCodeLaneRotates(t *testing.T) {
	ResetProviderBreaker()
	repo := upstream405Repo(t)
	srv, fake := upstream405Server(t, "key-a")
	seedUpstream405ConnectionFor(t, repo, "minimax-code-global", "conn-a", "key-a", srv.URL+"/mavis/api/v1/llm/v1/messages", 1)
	seedUpstream405ConnectionFor(t, repo, "minimax-code-global", "conn-b", "key-b", srv.URL+"/mavis/api/v1/llm/v1/messages", 2)

	h := NewChatHandler(repo)
	recorder := NewFallbackAttemptRecorder()
	ctx := WithFallbackAttemptRecorder(context.Background(), recorder)
	rec := httptest.NewRecorder()

	err := h.handleAccountFallback(ctx, rec, "minimax-code-global", "MiniMax-M3.1-Flash",
		"", upstream405RequestBody(), false, false, "/v1/chat/completions")
	if err != nil {
		t.Fatalf("the 405 did not rotate to the next account on the MiniMax Code lane: %v", err)
	}

	if got := fake.hits("key-a"); got != 1 {
		t.Fatalf("the account that answered 405 was dialled %d times in one request", got)
	}
	if got := fake.path("key-b"); got != "/mavis/api/v1/llm/v1/messages" {
		t.Fatalf("the healthy account was dialled on route %q, want the MiniMax Code Messages route", got)
	}
	attempts := recorder.Snapshot()
	if got := upstream405Status(attempts, "conn-a"); got != http.StatusMethodNotAllowed {
		t.Fatalf("the failing account was not recorded as a 405: status=%d attempts=%+v", got, attempts)
	}
	if got := upstream405Status(attempts, "conn-b"); got != http.StatusOK {
		t.Fatalf("the healthy account was not reached: status=%d attempts=%+v", got, attempts)
	}
	failed := upstream405Connection(t, repo, "conn-a")
	if !failed.modelLocked("MiniMax-M3.1-Flash") {
		t.Fatalf("the 405 account carries no model lock: %s", failed.data)
	}
	if !failed.cooledDown() {
		t.Fatalf("the 405 account carries no account cooldown: %s", failed.data)
	}
}

// (e) A 400 JSON API error behaves exactly as it did before: it fails
// fast and it locks nothing.
//
// The 405 class must not widen into the other client errors — a 400 is a
// verdict on the request, and cooling the account down over it would park
// a healthy account.
func TestUpstream400JSONFailsFastWithoutLocking(t *testing.T) {
	ResetProviderBreaker()
	repo := upstream405Repo(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"bad request"}}`))
	}))
	t.Cleanup(srv.Close)
	seedUpstream405Connection(t, repo, "conn-a", "key-a", srv.URL, 1)

	h := NewChatHandler(repo)
	recorder := NewFallbackAttemptRecorder()
	ctx := WithFallbackAttemptRecorder(context.Background(), recorder)

	err := h.handleAccountFallback(ctx, httptest.NewRecorder(), upstream405Provider, upstream405Model,
		"", upstream405RequestBody(), false, false, "/v1/chat/completions")
	if err == nil {
		t.Fatalf("the request succeeded although the upstream refused it")
	}
	var ue *upstreamError
	if !errors.As(err, &ue) {
		t.Fatalf("the failure is not the upstream error shape: %T %v", err, err)
	}
	if ue.StatusCode != http.StatusBadRequest {
		t.Fatalf("the upstream error carries status %d, want 400", ue.StatusCode)
	}
	if got := len(recorder.Snapshot()); got != 1 {
		t.Fatalf("the 400 was dialled %d times, want 1", got)
	}
	conn := upstream405Connection(t, repo, "conn-a")
	if conn.modelLocked(upstream405Model) || conn.cooledDown() {
		t.Fatalf("a 400 JSON error locked the account: %s", conn.data)
	}
}

// (f) A 405 carrying a JSON API error stays request-scoped, exactly as
// before: it locks nothing.
//
// Only the HTML form is an account failure. The JSON form is the upstream
// refusing the request shape, and every account would answer the same
// way.
func TestUpstream405JSONStaysRequestScoped(t *testing.T) {
	ResetProviderBreaker()
	repo := upstream405Repo(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusMethodNotAllowed)
		_, _ = w.Write([]byte(`{"error":{"message":"method not allowed"}}`))
	}))
	t.Cleanup(srv.Close)
	seedUpstream405Connection(t, repo, "conn-a", "key-a", srv.URL, 1)

	h := NewChatHandler(repo)
	recorder := NewFallbackAttemptRecorder()
	ctx := WithFallbackAttemptRecorder(context.Background(), recorder)

	err := h.handleAccountFallback(ctx, httptest.NewRecorder(), upstream405Provider, upstream405Model,
		"", upstream405RequestBody(), false, false, "/v1/chat/completions")
	if err == nil {
		t.Fatalf("the request succeeded although the upstream refused it")
	}
	if got := len(recorder.Snapshot()); got != 1 {
		t.Fatalf("the 405 JSON was dialled %d times, want 1", got)
	}
	conn := upstream405Connection(t, repo, "conn-a")
	if conn.modelLocked(upstream405Model) || conn.cooledDown() {
		t.Fatalf("a 405 JSON error locked the account: %s", conn.data)
	}
}
