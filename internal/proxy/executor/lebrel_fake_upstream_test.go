package executor

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	json "encoding/json/v2"
	"golang.org/x/crypto/curve25519"

	"axonrouter/proxy/internal/lebrel"
)

// A fake lebrel.ai that speaks the encrypted chat protocol.
//
// The narration retry is only worth anything if it happens ON THE WIRE: the
// first answer has to reach the upstream, the upstream has to answer with
// prose, and the lane has to come back for a second turn — all through the
// encrypted protocol, because that is the only way the lane talks.
//
// So this fake is not a stub that returns a canned body. It holds the
// upstream's private key, so it can OPEN the sealed request (and record what
// the lane asked), and it seals its answer back under the response key
// schedule. A fake that answered in plain text would not prove that the
// retry reaches the upstream at all.

// The upstream's suite constants.
//
// The label prefix is `HPKE-v1`, the suite id is a 6-byte constant, the KEM
// id is another, and the info strings are the upstream's own.
var (
	lebrelFakeSuite        = []byte("HPKE\x00\x20\x00\x01\x00\x02")
	lebrelFakeKEM          = []byte("KEM\x00\x20")
	lebrelFakeRequestInfo  = []byte("ehbp request")
	lebrelFakeResponseInfo = []byte("ehbp response")
)

// lebrelFakeUpstream is a fake lebrel.ai.
//
// It answers each chat turn with the next entry in `replies` and records the
// decrypted request of every turn, so a test can prove both how many turns
// went out and what the lane asked.
type lebrelFakeUpstream struct {
	mu sync.Mutex
	// serverPriv is the fake upstream's X25519 private key.
	serverPriv []byte
	// serverPub is the fake upstream's X25519 public key.
	serverPub []byte
	// respNonce seeds the response key schedule.
	respNonce []byte
	// replies are the assistant texts, one per chat turn, in order. The
	// last one is repeated when the turns run past the list.
	replies []string
	// requests are the decrypted request payloads, one per chat turn.
	requests []string
	// turns counts the chat turns that reached the wire.
	turns int
	// refuseWith is the upstream's refusal code. When it is set, the fake
	// refuses every turn with that code instead of answering — the shape
	// the upstream's agent route uses for a request it will not accept.
	refuseWith string
}

// newLebrelFakeUpstream builds the fake upstream.
func newLebrelFakeUpstream(t *testing.T, replies ...string) *lebrelFakeUpstream {
	t.Helper()
	up := &lebrelFakeUpstream{replies: replies}
	up.serverPriv = make([]byte, 32)
	if _, err := rand.Read(up.serverPriv); err != nil {
		t.Fatalf("read the fake upstream's entropy: %v", err)
	}
	var scalar [32]byte
	copy(scalar[:], up.serverPriv)
	var serverPub [32]byte
	curve25519.ScalarBaseMult(&serverPub, &scalar)
	up.serverPub = serverPub[:]
	up.respNonce = make([]byte, 32)
	if _, err := rand.Read(up.respNonce); err != nil {
		t.Fatalf("read the fake upstream's nonce: %v", err)
	}
	return up
}

// serve answers the upstream's two endpoints.
func (u *lebrelFakeUpstream) serve(w http.ResponseWriter, r *http.Request) {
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
//
// The hpkeConfig blob is the upstream's shape: three bytes of prefix, the
// 32-byte public key, then the cipher suites.
func (u *lebrelFakeUpstream) serveEncryptionMeta(w http.ResponseWriter) {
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

// serveChat answers one chat turn.
func (u *lebrelFakeUpstream) serveChat(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	clientEnc, err := hex.DecodeString(r.Header.Get(lebrel.EncHeader))
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	request, err := u.openRequest(clientEnc, raw)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	u.mu.Lock()
	u.requests = append(u.requests, request)
	u.turns++
	reply := ""
	if len(u.replies) > 0 {
		reply = u.replies[len(u.replies)-1]
		if len(u.requests) <= len(u.replies) {
			reply = u.replies[len(u.requests)-1]
		}
	}
	refusal := u.refuseWith
	u.mu.Unlock()

	// A refusal, when the fake is asked for one. The upstream seals its
	// refusals with the same transport it seals its answers with, so the
	// fake seals this one too — a refusal in the clear would not exercise
	// the path the lane actually reads.
	if refusal != "" {
		body, err := json.Marshal(map[string]any{
			"error": map[string]any{
				"code":    refusal,
				"message": "Agent request could not be completed",
			},
		})
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		sealed, err := u.sealResponse(clientEnc, body)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set(lebrel.NonceHeader, hex.EncodeToString(u.respNonce))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write(sealed)
		return
	}

	sealed, err := u.sealResponse(clientEnc, []byte(lebrelFakeAnswer(reply)))
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set(lebrel.NonceHeader, hex.EncodeToString(u.respNonce))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(sealed)
}

// turnCount returns how many chat turns reached the wire.
func (u *lebrelFakeUpstream) turnCount() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.turns
}

// requestAt returns the decrypted request of the nth turn.
func (u *lebrelFakeUpstream) requestAt(t *testing.T, index int) string {
	t.Helper()
	u.mu.Lock()
	defer u.mu.Unlock()
	if index >= len(u.requests) {
		t.Fatalf("the upstream saw %d turns, want at least %d", len(u.requests), index+1)
	}
	return u.requests[index]
}

// lebrelFakeAnswer renders an assistant text the way the upstream does.
//
// The upstream answers a stream of `data:` lines, and the text turns arrive
// in the frames carrying a `text_delta` event.
func lebrelFakeAnswer(text string) string {
	frame, err := json.Marshal(map[string]any{"type": "text_delta", "delta": text})
	if err != nil {
		return ""
	}
	return "data: " + string(frame) + "\n"
}

// openRequest opens a sealed request.
//
// The server side of the exchange: the shared secret is computed against the
// CLIENT's ephemeral public key, and the request key schedule is the base-mode
// one with the upstream's info string bound in.
func (u *lebrelFakeUpstream) openRequest(clientEnc, body []byte) (string, error) {
	if len(body) < 4 {
		return "", fmt.Errorf("the sealed request is too short")
	}
	size := int(binary.BigEndian.Uint32(body[:4]))
	if 4+size > len(body) {
		return "", fmt.Errorf("the sealed request is truncated")
	}
	shared, err := curve25519.X25519(u.serverPriv, clientEnc)
	if err != nil {
		return "", fmt.Errorf("key agreement: %w", err)
	}
	sharedSecret := lebrelFakeLabeledExpand(
		lebrelFakeLabeledExtract(nil, []byte("eae_prk"), shared, lebrelFakeKEM),
		[]byte("shared_secret"),
		append(append([]byte{}, clientEnc...), u.serverPub...),
		32, lebrelFakeKEM)
	schedule := lebrelFakeSchedule()
	secret := lebrelFakeLabeledExtract(sharedSecret, []byte("secret"), nil, lebrelFakeSuite)
	key := lebrelFakeLabeledExpand(secret, []byte("key"), schedule, 32, lebrelFakeSuite)
	nonce := lebrelFakeLabeledExpand(secret, []byte("base_nonce"), schedule, 12, lebrelFakeSuite)
	aead, err := lebrelFakeGCM(key)
	if err != nil {
		return "", err
	}
	plain, err := aead.Open(nil, nonce, body[4:4+size], nil)
	if err != nil {
		return "", fmt.Errorf("open the sealed request: %w", err)
	}
	return string(plain), nil
}

// sealResponse seals a body under the RESPONSE key schedule.
//
// The response key is seeded by the exporter the request key schedule
// produced, and the PRK is salted with the client's encapsulation key
// concatenated with the response nonce.
func (u *lebrelFakeUpstream) sealResponse(clientEnc, plaintext []byte) ([]byte, error) {
	shared, err := curve25519.X25519(u.serverPriv, clientEnc)
	if err != nil {
		return nil, fmt.Errorf("key agreement: %w", err)
	}
	sharedSecret := lebrelFakeLabeledExpand(
		lebrelFakeLabeledExtract(nil, []byte("eae_prk"), shared, lebrelFakeKEM),
		[]byte("shared_secret"),
		append(append([]byte{}, clientEnc...), u.serverPub...),
		32, lebrelFakeKEM)
	schedule := lebrelFakeSchedule()
	secret := lebrelFakeLabeledExtract(sharedSecret, []byte("secret"), nil, lebrelFakeSuite)
	exported := lebrelFakeLabeledExpand(
		lebrelFakeLabeledExpand(secret, []byte("exp"), schedule, 32, lebrelFakeSuite),
		[]byte("sec"), lebrelFakeResponseInfo, 32, lebrelFakeSuite)
	prk := lebrelFakeHKDFExtract(append(append([]byte{}, clientEnc...), u.respNonce...), exported)
	key := lebrelFakeHKDFExpand(prk, []byte("key"), 32)
	baseNonce := lebrelFakeHKDFExpand(prk, []byte("nonce"), 12)
	aead, err := lebrelFakeGCM(key)
	if err != nil {
		return nil, err
	}
	ciphertext := aead.Seal(nil, baseNonce, plaintext, nil)
	out := make([]byte, 4+len(ciphertext))
	binary.BigEndian.PutUint32(out[:4], uint32(len(ciphertext)))
	copy(out[4:], ciphertext)
	return out, nil
}

// lebrelFakeSchedule is the request key schedule: the base-mode one with the
// upstream's info string bound in as the info hash.
func lebrelFakeSchedule() []byte {
	schedule := make([]byte, 0, 1+32+32)
	schedule = append(schedule, 0x00)
	schedule = append(schedule, lebrelFakeLabeledExtract(nil, []byte("psk_id_hash"), nil, lebrelFakeSuite)...)
	schedule = append(schedule, lebrelFakeLabeledExtract(nil, []byte("info_hash"), lebrelFakeRequestInfo, lebrelFakeSuite)...)
	return schedule
}

// lebrelFakeLabeledExtract is the HPKE labeled extract.
func lebrelFakeLabeledExtract(salt, label, ikm, suite []byte) []byte {
	info := make([]byte, 0, len("HPKE-v1")+len(suite)+len(label))
	info = append(info, "HPKE-v1"...)
	info = append(info, suite...)
	info = append(info, label...)
	return lebrelFakeHKDFExtract(salt, append(info, ikm...))
}

// lebrelFakeLabeledExpand is the HPKE labeled expand.
func lebrelFakeLabeledExpand(secret, label, info []byte, length int, suite []byte) []byte {
	full := make([]byte, 0, 2+len("HPKE-v1")+len(suite)+len(label)+len(info))
	var l [2]byte
	binary.BigEndian.PutUint16(l[:], uint16(length))
	full = append(full, l[:]...)
	full = append(full, "HPKE-v1"...)
	full = append(full, suite...)
	full = append(full, label...)
	full = append(full, info...)
	return lebrelFakeHKDFExpand(secret, full, length)
}

// lebrelFakeHKDFExtract is the HKDF extract step with SHA-256.
func lebrelFakeHKDFExtract(salt, ikm []byte) []byte {
	mac := hmac.New(sha256.New, salt)
	mac.Write(ikm)
	return mac.Sum(nil)
}

// lebrelFakeHKDFExpand is the HKDF expand step with SHA-256.
func lebrelFakeHKDFExpand(prk, info []byte, length int) []byte {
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

// lebrelFakeGCM builds the AES-256-GCM AEAD the transport uses.
func lebrelFakeGCM(key []byte) (cipher.AEAD, error) {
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

// lebrelFakeServer points the native lane at the fake upstream.
func lebrelFakeServer(t *testing.T, up *lebrelFakeUpstream) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(up.serve))
	t.Cleanup(srv.Close)
	previous := lebrelNativeBaseURL
	lebrelNativeBaseURL = srv.URL
	t.Cleanup(func() { lebrelNativeBaseURL = previous })
}
