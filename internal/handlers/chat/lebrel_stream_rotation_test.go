package chat

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	json "encoding/json/v2"

	"golang.org/x/crypto/curve25519"

	"axonrouter/proxy/internal/db"
	"axonrouter/proxy/internal/db/dbtest"
	"axonrouter/proxy/internal/lebrel"
	"axonrouter/proxy/internal/proxy/executor"
)

// The streaming Lebrel turn must rotate to the next account.
//
// One native Lebrel row is ONE session account, so the rotation happens in
// the connection loops, not inside one executor call. The native lane writes
// an SSE comment before its upstream turn, so the status is gone by the time
// the account refuses — but only comment bytes went out: the client has read
// no answer, so the next account can still serve the request on the same
// stream.
//
// These cases drive handleAccountFallback against the real repository and a
// fake upstream, and read the recorder body to prove what the client got.

const lebrelStreamModel = "lebrel/deepseek-v4.1-flash-uncensored"

// lebrelStreamRepo provisions a scratch PostgreSQL schema for the cases.
func lebrelStreamRepo(t *testing.T) *db.Repo {
	t.Helper()
	handle, _, cleanup, err := dbtest.NewSchemaHandle("lebrelstream")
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

// lebrelStreamRow is one native Lebrel connection row: one session account,
// no top-level apiKey.
func lebrelStreamRow(email, token string) string {
	day := time.Now().UTC().Format("2006-01-02")
	return fmt.Sprintf(
		`{"providerSpecificData":{"lebrelAccounts":[{"email":%q,"turnsUsed":0,"day":%q,"cookies":{"__Secure-lebrel_identity.session_token":%q}}]}}`,
		email, day, token,
	)
}

// lebrelStreamSeed writes one lebrel connection row.
func lebrelStreamSeed(t *testing.T, repo *db.Repo, id, dataJSON string, priority int) {
	t.Helper()
	if err := repo.CreateProviderConnectionFull(id, "lebrel", "api_key", id, &priority, dataJSON); err != nil {
		t.Fatalf("seed connection %s: %v", id, err)
	}
}

// lebrelStreamBody is a minimal chat-completions request for the lane.
func lebrelStreamBody() []byte {
	return []byte(`{"model":"` + lebrelStreamModel + `","messages":[{"role":"user","content":"hi"}]}`)
}

// lebrelStreamUpstream is a fake lebrel.ai that refuses the accounts whose
// session token is in creditTokens and answers the others.
//
// The refusal is sealed the way the upstream seals its refusals, so the lane
// reads the upstream's own words rather than a bare status.
type lebrelStreamUpstream struct {
	mu sync.Mutex
	// refused counts the chat turns that were refused.
	refused int
	// served counts the chat turns that were answered.
	served int
	// answers are the assistant texts, one per served turn.
	answers []string
	// creditTokens are the session tokens whose account is out of credit.
	creditTokens []string
	// serverPriv is the fake upstream's X25519 private key.
	serverPriv []byte
	// serverPub is the fake upstream's X25519 public key.
	serverPub []byte
	// respNonce seeds the response key schedule.
	respNonce []byte
}

// newLebrelStreamUpstream builds the fake upstream.
func newLebrelStreamUpstream(t *testing.T, creditTokens []string, answers ...string) *lebrelStreamUpstream {
	t.Helper()
	up := &lebrelStreamUpstream{creditTokens: creditTokens, answers: answers}
	up.serverPriv = make([]byte, 32)
	if _, err := randRead(up.serverPriv); err != nil {
		t.Fatalf("read the fake upstream's entropy: %v", err)
	}
	up.serverPub = curve25519Public(up.serverPriv)
	up.respNonce = make([]byte, 32)
	if _, err := randRead(up.respNonce); err != nil {
		t.Fatalf("read the fake upstream's nonce: %v", err)
	}
	return up
}

// counts returns how many turns were refused and served.
func (u *lebrelStreamUpstream) counts() (refused, served int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.refused, u.served
}

// randRead fills a buffer with entropy.
func randRead(b []byte) (int, error) {
	return rand.Read(b)
}

// curve25519Public derives the public half of an X25519 private key.
func curve25519Public(priv []byte) []byte {
	var scalar [32]byte
	copy(scalar[:], priv)
	var pub [32]byte
	curve25519.ScalarBaseMult(&pub, &scalar)
	return pub[:]
}

// serve answers the upstream's two endpoints.
func (u *lebrelStreamUpstream) serve(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case lebrel.EncryptionPath:
		u.serveEncryptionMeta(w)
	case lebrel.ChatEncryptedPath:
		u.serveChat(w, r)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// serveEncryptionMeta answers the metadata request.
func (u *lebrelStreamUpstream) serveEncryptionMeta(w http.ResponseWriter) {
	blob := make([]byte, 0, 3+32+16)
	blob = append(blob, 0x00, 0x02, 0x01)
	blob = append(blob, u.serverPub...)
	blob = append(blob, make([]byte, 16)...)
	meta := map[string]any{
		"keyId":      "key-1",
		"modelId":    lebrel.ModelDeepSeek,
		"hpkeConfig": base64.StdEncoding.EncodeToString(blob),
	}
	encoded, err := json.Marshal(meta)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	envelope := map[string]any{"version": 1, "payload": base64.StdEncoding.EncodeToString(encoded)}
	body, err := json.Marshal(envelope)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

// serveChat answers one chat turn: a refusal for an account out of credit,
// the answer for everyone else.
func (u *lebrelStreamUpstream) serveChat(w http.ResponseWriter, r *http.Request) {
	_, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	clientEnc, err := hex.DecodeString(r.Header.Get(lebrel.EncHeader))
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	cookie := r.Header.Get("Cookie")
	refused := false
	for _, token := range u.creditTokens {
		if strings.Contains(cookie, token) {
			refused = true
			break
		}
	}

	var body []byte
	if refused {
		u.mu.Lock()
		u.refused++
		u.mu.Unlock()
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
		u.mu.Lock()
		u.served++
		answer := "the answer"
		if len(u.answers) > 0 {
			answer = u.answers[len(u.answers)-1]
		}
		u.mu.Unlock()
		body = []byte(lebrelStreamAnswer(answer))
	}

	sealed, err := u.sealResponse(clientEnc, body)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set(lebrel.NonceHeader, hex.EncodeToString(u.respNonce))
	w.Header().Set("Content-Type", "application/json")
	if refused {
		w.WriteHeader(http.StatusForbidden)
	} else {
		w.WriteHeader(http.StatusOK)
	}
	_, _ = w.Write(sealed)
}

// lebrelStreamAnswer renders an assistant text the way the upstream does.
func lebrelStreamAnswer(text string) string {
	frame, err := json.Marshal(map[string]any{"type": "text_delta", "delta": text})
	if err != nil {
		return ""
	}
	return "data: " + string(frame) + "\n"
}

// sealResponse seals a body under the RESPONSE key schedule.
//
// The server side of the exchange: the shared secret is computed against the
// CLIENT's ephemeral public key, and the response key schedule is seeded
// with the client's encapsulation key concatenated with the response nonce.
func (u *lebrelStreamUpstream) sealResponse(clientEnc, plaintext []byte) ([]byte, error) {
	shared, err := curve25519.X25519(u.serverPriv, clientEnc)
	if err != nil {
		return nil, fmt.Errorf("key agreement: %w", err)
	}
	sharedSecret := lebrelStreamLabeledExpand(
		lebrelStreamLabeledExtract(nil, []byte("eae_prk"), shared, lebrelStreamKEM),
		[]byte("shared_secret"),
		append(append([]byte{}, clientEnc...), u.serverPub...),
		32, lebrelStreamKEM)
	schedule := lebrelStreamSchedule()
	secret := lebrelStreamLabeledExtract(sharedSecret, []byte("secret"), nil, lebrelStreamSuite)
	exported := lebrelStreamLabeledExpand(
		lebrelStreamLabeledExpand(secret, []byte("exp"), schedule, 32, lebrelStreamSuite),
		[]byte("sec"), lebrelStreamResponseInfo, 32, lebrelStreamSuite)
	prk := lebrelStreamHKDFExtract(append(append([]byte{}, clientEnc...), u.respNonce...), exported)
	key := lebrelStreamHKDFExpand(prk, []byte("key"), 32)
	baseNonce := lebrelStreamHKDFExpand(prk, []byte("nonce"), 12)
	aead, err := lebrelStreamGCM(key)
	if err != nil {
		return nil, err
	}
	ciphertext := aead.Seal(nil, baseNonce, plaintext, nil)
	out := make([]byte, 4+len(ciphertext))
	binary.BigEndian.PutUint32(out[:4], uint32(len(ciphertext)))
	copy(out[4:], ciphertext)
	return out, nil
}

// The upstream's pinned cipher-suite ids.
var (
	lebrelStreamSuite        = []byte("HPKE\x00\x20\x00\x01\x00\x02")
	lebrelStreamKEM          = []byte("KEM\x00\x20")
	lebrelStreamRequestInfo  = []byte("ehbp request")
	lebrelStreamResponseInfo = []byte("ehbp response")
)

// lebrelStreamSchedule is the request key schedule.
func lebrelStreamSchedule() []byte {
	schedule := make([]byte, 0, 1+32+32)
	schedule = append(schedule, 0x00)
	schedule = append(schedule, lebrelStreamLabeledExtract(nil, []byte("psk_id_hash"), nil, lebrelStreamSuite)...)
	schedule = append(schedule, lebrelStreamLabeledExtract(nil, []byte("info_hash"), lebrelStreamRequestInfo, lebrelStreamSuite)...)
	return schedule
}

// lebrelStreamLabeledExtract is the HPKE labeled extract.
func lebrelStreamLabeledExtract(salt, label, ikm, suite []byte) []byte {
	info := make([]byte, 0, len("HPKE-v1")+len(suite)+len(label))
	info = append(info, "HPKE-v1"...)
	info = append(info, suite...)
	info = append(info, label...)
	return lebrelStreamHKDFExtract(salt, append(info, ikm...))
}

// lebrelStreamLabeledExpand is the HPKE labeled expand.
func lebrelStreamLabeledExpand(secret, label, info []byte, length int, suite []byte) []byte {
	full := make([]byte, 0, 2+len("HPKE-v1")+len(suite)+len(label)+len(info))
	var l [2]byte
	binary.BigEndian.PutUint16(l[:], uint16(length))
	full = append(full, l[:]...)
	full = append(full, "HPKE-v1"...)
	full = append(full, suite...)
	full = append(full, label...)
	full = append(full, info...)
	return lebrelStreamHKDFExpand(secret, full, length)
}

// lebrelStreamHKDFExtract is the HKDF extract step with SHA-256.
func lebrelStreamHKDFExtract(salt, ikm []byte) []byte {
	mac := hmac.New(sha256.New, salt)
	mac.Write(ikm)
	return mac.Sum(nil)
}

// lebrelStreamHKDFExpand is the HKDF expand step with SHA-256.
func lebrelStreamHKDFExpand(prk, info []byte, length int) []byte {
	if length <= 0 {
		return nil
	}
	out := make([]byte, 0, length)
	var block []byte
	for counter := byte(1); len(out) < length; counter++ {
		mac := hmac.New(sha256.New, prk)
		mac.Write(block)
		mac.Write(info)
		mac.Write([]byte{counter})
		block = mac.Sum(nil)
		out = append(out, block...)
	}
	return out[:length]
}

// lebrelStreamGCM builds the AES-256-GCM AEAD the transport uses.
func lebrelStreamGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("build the aes cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("build the gcm mode: %w", err)
	}
	return aead, nil
}

// lebrelStreamServer points the native lane at the fake upstream.
func lebrelStreamServer(t *testing.T, up *lebrelStreamUpstream) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(up.serve))
	t.Cleanup(srv.Close)
	executor.SetLebrelNativeBaseURLForTest(srv.URL)
	t.Cleanup(func() { executor.SetLebrelNativeBaseURLForTest("") })
	return srv
}

// lebrelStreamRun drives one streamed turn through the account-fallback loop.
func lebrelStreamRun(t *testing.T, h *ChatHandler, rec *httptest.ResponseRecorder) error {
	t.Helper()
	ctx := WithFallbackAttemptRecorder(context.Background(), NewFallbackAttemptRecorder())
	return h.handleAccountFallback(ctx, rec, "lebrel", lebrelStreamModel,
		"", lebrelStreamBody(), true, false, "/v1/chat/completions")
}

// Streaming rotation: the first account is out of credit, the second
// serves, and the client never sees the exhausted error.
func TestLebrelStreamingRotatesPastExhaustedAccount(t *testing.T) {
	repo := lebrelStreamRepo(t)
	lebrelStreamSeed(t, repo, "lebrel-empty", lebrelStreamRow("empty@example.com", "tok-empty"), 1)
	lebrelStreamSeed(t, repo, "lebrel-full", lebrelStreamRow("full@example.com", "tok-full"), 2)
	up := newLebrelStreamUpstream(t, []string{"tok-empty"}, "second answer")
	lebrelStreamServer(t, up)

	h := NewChatHandler(repo)
	rec := httptest.NewRecorder()
	if err := lebrelStreamRun(t, h, rec); err != nil {
		t.Fatalf("streamed turn failed: %v body=%q", err, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "second answer") {
		t.Errorf("body does not contain the second account's answer: %q", body)
	}
	if strings.Contains(body, "all_accounts_exhausted") {
		t.Errorf("client received the exhausted error despite rotation: %q", body)
	}
	if n := strings.Count(body, "[DONE]"); n != 1 {
		t.Errorf("[DONE] count = %d, want exactly 1: %q", n, body)
	}
	if refused, served := up.counts(); refused != 1 || served != 1 {
		t.Errorf("upstream refused=%d served=%d, want 1 and 1", refused, served)
	}
}

// All exhausted: exactly one in-band error frame plus [DONE].
func TestLebrelStreamingAllExhaustedEndsWithOneErrorFrame(t *testing.T) {
	repo := lebrelStreamRepo(t)
	lebrelStreamSeed(t, repo, "lebrel-empty-1", lebrelStreamRow("e1@example.com", "tok-e1"), 1)
	lebrelStreamSeed(t, repo, "lebrel-empty-2", lebrelStreamRow("e2@example.com", "tok-e2"), 2)
	up := newLebrelStreamUpstream(t, []string{"tok-e1", "tok-e2"})
	lebrelStreamServer(t, up)

	h := NewChatHandler(repo)
	rec := httptest.NewRecorder()
	_ = lebrelStreamRun(t, h, rec)
	body := rec.Body.String()
	if n := strings.Count(body, "all_accounts_exhausted"); n != 1 {
		t.Errorf("all_accounts_exhausted count = %d, want exactly 1: %q", n, body)
	}
	if n := strings.Count(body, "[DONE]"); n != 1 {
		t.Errorf("[DONE] count = %d, want exactly 1: %q", n, body)
	}
	if refused, _ := up.counts(); refused != 2 {
		t.Errorf("upstream refused=%d, want both accounts tried (2)", refused)
	}
}

// Parking: the refused account is locked until the next 00:00 UTC and
// stays active (never deactivated).
func TestLebrelStreamingRefusalParksAccountUntilDailyReset(t *testing.T) {
	repo := lebrelStreamRepo(t)
	lebrelStreamSeed(t, repo, "lebrel-empty", lebrelStreamRow("empty@example.com", "tok-empty"), 1)
	lebrelStreamSeed(t, repo, "lebrel-full", lebrelStreamRow("full@example.com", "tok-full"), 2)
	up := newLebrelStreamUpstream(t, []string{"tok-empty"}, "second answer")
	lebrelStreamServer(t, up)

	h := NewChatHandler(repo)
	rec := httptest.NewRecorder()
	if err := lebrelStreamRun(t, h, rec); err != nil {
		t.Fatalf("streamed turn failed: %v body=%q", err, rec.Body.String())
	}
	conn, err := repo.GetProviderConnectionByID("lebrel-empty")
	if err != nil {
		t.Fatalf("read parked connection: %v", err)
	}
	if conn.IsActive != 1 {
		t.Errorf("parked connection IsActive = %d, want 1 (never deactivated)", conn.IsActive)
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(conn.Data), &data); err != nil {
		t.Fatalf("parse connection data: %v", err)
	}
	now := time.Now().UTC()
	nextMidnight := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, time.UTC)
	found := false
	for key, raw := range data {
		if key != "rateLimitedUntil" && !strings.HasPrefix(key, "modelLock_") {
			continue
		}
		text, _ := raw.(string)
		until, perr := time.Parse(time.RFC3339, text)
		if perr != nil {
			continue
		}
		if until.After(now) && !until.After(nextMidnight.Add(2*time.Minute)) {
			found = true
		}
	}
	if !found {
		t.Errorf("no lock expiring at next 00:00 UTC (%s) in data %s", nextMidnight, conn.Data)
	}
}

// Non-streaming regression: rotation still returns HTTP 200 JSON.
func TestLebrelNonStreamingRotatesPastExhaustedAccount(t *testing.T) {
	repo := lebrelStreamRepo(t)
	lebrelStreamSeed(t, repo, "lebrel-empty", lebrelStreamRow("empty@example.com", "tok-empty"), 1)
	lebrelStreamSeed(t, repo, "lebrel-full", lebrelStreamRow("full@example.com", "tok-full"), 2)
	up := newLebrelStreamUpstream(t, []string{"tok-empty"}, "second answer")
	lebrelStreamServer(t, up)

	h := NewChatHandler(repo)
	rec := httptest.NewRecorder()
	ctx := WithFallbackAttemptRecorder(context.Background(), NewFallbackAttemptRecorder())
	err := h.handleAccountFallback(ctx, rec, "lebrel", lebrelStreamModel,
		"", lebrelStreamBody(), false, false, "/v1/chat/completions")
	if err != nil {
		t.Fatalf("non-streamed turn failed: %v body=%q", err, rec.Body.String())
	}
	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200: %q", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "second answer") {
		t.Errorf("body does not contain the second account's answer: %q", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "all_accounts_exhausted") {
		t.Errorf("client received the exhausted error despite rotation: %q", rec.Body.String())
	}
}
