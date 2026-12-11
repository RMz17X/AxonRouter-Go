package executor

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	json "encoding/json/v2"

	"axonrouter/proxy/internal/lebrel"
	"axonrouter/proxy/internal/models"
	"axonrouter/proxy/internal/proxy"
)

// imageFakeUpstream is a fake of the free picture endpoint.
//
// It records every call so a test can prove the rotation stopped where it
// should, and answers per session cookie so one account can be out of pictures
// while the next still serves.
type imageFakeUpstream struct {
	mu    sync.Mutex
	calls []string
	// answer maps a session token to the answer body.
	answer map[string]string
}

func (f *imageFakeUpstream) serve(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	cookie := r.Header.Get("Cookie")
	token := cookie
	if idx := strings.LastIndex(cookie, "tok-"); idx >= 0 {
		token = cookie[idx:]
	}
	f.mu.Lock()
	f.calls = append(f.calls, token)
	body, ok := f.answer[token]
	f.mu.Unlock()
	if !ok {
		body = `{"picture":{"status":"failed"}}`
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(body))
}

func (f *imageFakeUpstream) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// imageTestAccounts builds a native pool the executor can read.
func imageTestAccounts(tokens ...string) []any {
	accounts := make([]any, 0, len(tokens))
	for _, token := range tokens {
		accounts = append(accounts, map[string]any{
			"email": "acct-" + token + "@example.com",
			"cookies": map[string]any{
				lebrel.SessionCookieName: token,
			},
		})
	}
	return accounts
}

// rowUpdater is the connection row the counters are persisted to.
type rowUpdater struct {
	mu   sync.Mutex
	data string
}

func (r *rowUpdater) GetProviderConnectionByID(id string) (*models.ProviderConnection, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return &models.ProviderConnection{ID: id, Provider: "lebrel", Data: r.data}, nil
}

func (r *rowUpdater) UpdateConnectionData(id, data string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.data = data
	return nil
}

// imageRequest builds the executor request the media handler hands over.
func imageRequest(connectionID string, accounts []any, updater ConnectionUpdater) *Request {
	return &Request{
		Ctx:          context.Background(),
		Client:       http.DefaultClient,
		Provider:     "lebrel",
		ConnectionID: connectionID,
		ConnData:     map[string]any{LebrelAccountsKey: accounts},
		ConnUpdater:  updater,
	}
}

// newImageTestServer wires the fake upstream to the executor's base URL.
func newImageTestServer(t *testing.T, fake *imageFakeUpstream) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(fake.serve))
	t.Cleanup(srv.Close)
	previous := lebrelNativeBaseURL
	lebrelNativeBaseURL = srv.URL
	t.Cleanup(func() { lebrelNativeBaseURL = previous })
}

// A picture parks only the account that was out of pictures: the next
// candidate serves it, and the exhausted one stays in the chat rotation.
func TestGenerateLebrelImageRotatesPastExhaustedAccount(t *testing.T) {
	const connID = "conn-image-rotate"
	defer ForgetLebrelPool(connID)
	fake := &imageFakeUpstream{answer: map[string]string{
		"tok-a": `{"picture":{"status":"limit"},"wall":{"kind":"day","thing":"picture","ways":[{"way":"wait","until":1799999999000}]}}`,
		"tok-b": `{"picture":{"status":"ready","image":"data:image/webp;base64,QkJC","seed":9,"width":1024,"height":1024}}`,
	}}
	newImageTestServer(t, fake)

	req := imageRequest(connID, imageTestAccounts("tok-a", "tok-b"), nil)
	result, err := GenerateLebrelImage(req, "a cat", "1024x1024", 0)
	if err != nil {
		t.Fatalf("GenerateLebrelImage() error = %v", err)
	}
	if result.B64 != "QkJC" || result.Account != "acct-tok-b@example.com" {
		t.Fatalf("result = %+v, want the second account's picture", result)
	}
	if got := fake.callCount(); got != 2 {
		t.Fatalf("upstream calls = %d, want 2 (the exhausted account then the next one)", got)
	}
	// The exhausted account is parked for the picture lane only.
	pool := lebrelPoolFor(connID, mustAccounts(t, req.ConnData))
	if got := pool.ImageCandidates(time.Now()); len(got) != 1 || got[0].Email != "acct-tok-b@example.com" {
		t.Fatalf("ImageCandidates() = %v, want only the account that still has pictures", got)
	}
	if got := pool.Candidates(time.Now()); len(got) != 2 {
		t.Fatalf("Candidates() = %v, want both accounts still serving chat", got)
	}
}

// A refusal is about the request, so the rotation stops instead of spending
// the next account's allowance on the same answer.
func TestGenerateLebrelImageRefusalStopsRotation(t *testing.T) {
	const connID = "conn-image-refused"
	defer ForgetLebrelPool(connID)
	fake := &imageFakeUpstream{answer: map[string]string{}}
	newImageTestServer(t, fake)
	// Every account answers a refusal.
	fake.answer["tok-a"] = `{"picture":{"status":"refused"}}`
	fake.answer["tok-b"] = `{"picture":{"status":"refused"}}`

	req := imageRequest(connID, imageTestAccounts("tok-a", "tok-b"), nil)
	_, err := GenerateLebrelImage(req, "a cat", "square", 0)
	if !errors.Is(err, lebrel.ErrImageRefused) {
		t.Fatalf("GenerateLebrelImage() error = %v, want ErrImageRefused", err)
	}
	if got := fake.callCount(); got != 1 {
		t.Fatalf("upstream calls = %d, want 1 — a refusal is not retried on another account", got)
	}
}

// When every account is out of pictures the failure maps to the same 502 the
// chat lane uses for an exhausted pool, with the picture code.
func TestGenerateLebrelImageAllExhausted(t *testing.T) {
	const connID = "conn-image-exhausted"
	defer ForgetLebrelPool(connID)
	fake := &imageFakeUpstream{answer: map[string]string{
		"tok-a": `{"picture":{"status":"limit"}}`,
	}}
	newImageTestServer(t, fake)

	req := imageRequest(connID, imageTestAccounts("tok-a"), nil)
	_, err := GenerateLebrelImage(req, "a cat", "square", 0)
	if !errors.Is(err, lebrel.ErrImagesExhausted) {
		t.Fatalf("GenerateLebrelImage() error = %v, want ErrImagesExhausted", err)
	}
	mapped := LebrelImageUpstreamError(err)
	var upstreamErr *proxy.UpstreamError
	if !errors.As(mapped, &upstreamErr) {
		t.Fatalf("LebrelImageUpstreamError() = %T, want *proxy.UpstreamError", mapped)
	}
	if upstreamErr.StatusCode != http.StatusBadGateway {
		t.Errorf("status = %d, want 502", upstreamErr.StatusCode)
	}
	if !strings.Contains(string(upstreamErr.Body), "pictures_day_used") {
		t.Errorf("body = %s, want the pictures_day_used code", upstreamErr.Body)
	}
}

// A served picture moves the picture counter on the connection row and leaves
// the chat counter alone: the two allowances are metered separately.
func TestGenerateLebrelImagePersistsCounters(t *testing.T) {
	const connID = "conn-image-persist"
	defer ForgetLebrelPool(connID)
	fake := &imageFakeUpstream{answer: map[string]string{
		"tok-a": `{"picture":{"status":"ready","image":"data:image/webp;base64,QkJC"}}`,
	}}
	newImageTestServer(t, fake)

	accounts := imageTestAccounts("tok-a")
	updater := &rowUpdater{data: mustRowJSON(t, accounts)}
	req := imageRequest(connID, accounts, updater)

	if _, err := GenerateLebrelImage(req, "a cat", "square", 0); err != nil {
		t.Fatalf("GenerateLebrelImage() error = %v", err)
	}

	var row map[string]any
	if err := json.Unmarshal([]byte(updater.data), &row); err != nil {
		t.Fatalf("the persisted row is not JSON: %v", err)
	}
	psd, _ := row["providerSpecificData"].(map[string]any)
	entries, _ := psd[LebrelAccountsKey].([]any)
	if len(entries) != 1 {
		t.Fatalf("the row holds %d accounts, want 1", len(entries))
	}
	entry, _ := entries[0].(map[string]any)
	if used, _ := entry["imagesUsed"].(float64); int(used) != 1 {
		t.Errorf("imagesUsed = %v, want 1", entry["imagesUsed"])
	}
	if day, _ := entry["imageDay"].(string); day != time.Now().UTC().Format("2006-01-02") {
		t.Errorf("imageDay = %q, want today's UTC day", entry["imageDay"])
	}
	if used, _ := entry["turnsUsed"].(float64); int(used) != 0 {
		t.Errorf("turnsUsed = %v, want 0 — a picture is not a chat turn", entry["turnsUsed"])
	}
}

// mustAccounts reads the pool the same way the executor does.
func mustAccounts(t *testing.T, connData map[string]any) []lebrel.Account {
	t.Helper()
	accounts, err := LebrelAccountsFromConnData(connData)
	if err != nil {
		t.Fatalf("LebrelAccountsFromConnData() error = %v", err)
	}
	return accounts
}

// mustRowJSON renders the connection row the persistence writes to.
func mustRowJSON(t *testing.T, accounts []any) string {
	t.Helper()
	encoded, err := json.Marshal(map[string]any{
		"providerSpecificData": map[string]any{LebrelAccountsKey: accounts},
	})
	if err != nil {
		t.Fatalf("marshal the row: %v", err)
	}
	return string(encoded)
}
