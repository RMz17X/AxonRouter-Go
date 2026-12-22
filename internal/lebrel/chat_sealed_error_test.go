package lebrel

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	json "encoding/json/v2"
	"golang.org/x/crypto/curve25519"
)

// The upstream seals its REFUSALS with the same transport it seals its
// answers with.
//
// This is the whole reason the native lane used to burn the entire pool on a
// model the free endpoint does not carry: the refusal arrived as an
// encrypted chunk stream, the router read ciphertext, found no
// `model_not_allowed` marker, and kept asking the next account — until the
// first-byte deadline turned the turn into a 504.
//
// The fake below reproduces the upstream's shape: it serves the encryption
// metadata with its own X25519 key, and it seals the refusal under the
// RESPONSE key schedule (the client's encapsulation key plus the response
// nonce, seeded by the exporter the request key schedule produced).

// sealedErrorUpstream is a fake lebrel.ai that answers with a sealed error.
type sealedErrorUpstream struct {
	t *testing.T
	// status is the HTTP status the refusal carries.
	status int
	// plaintext is the refusal's JSON, in the clear.
	plaintext string
	// seal turns the refusal into the upstream's wire shape. When it is
	// false the body goes out in the clear, the way a non-encrypted
	// upstream would answer.
	seal bool
	// serverPriv is the fake upstream's X25519 private key.
	serverPriv []byte
	// serverPub is the fake upstream's X25519 public key.
	serverPub []byte
	// respNonce is the nonce the response key schedule is seeded with.
	respNonce []byte
	// gotEnc is the encapsulation key the client sent.
	gotEnc []byte
}

// newSealedErrorUpstream builds the fake upstream and the server serving it.
func newSealedErrorUpstream(t *testing.T, status int, plaintext string, seal bool) (*sealedErrorUpstream, *httptest.Server) {
	t.Helper()
	up := &sealedErrorUpstream{t: t, status: status, plaintext: plaintext, seal: seal}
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
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case EncryptionPath:
			up.serveEncryptionMeta(w)
		case ChatEncryptedPath:
			up.serveSealedError(w, r)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return up, srv
}

// serveEncryptionMeta answers the metadata request.
//
// The hpkeConfig blob is the upstream's shape: three bytes of prefix, the
// 32-byte public key, then the cipher suites.
func (u *sealedErrorUpstream) serveEncryptionMeta(w http.ResponseWriter) {
	blob := make([]byte, 0, 3+32+16)
	blob = append(blob, 0x00, 0x02, 0x01)
	blob = append(blob, u.serverPub...)
	blob = append(blob, bytesRepeat(0x00, 16)...)
	meta := encryptionMeta{KeyID: "key-1", ModelID: "lebrel/deepseek-v4.1-flash-uncensored",
		HPKEConfig: base64.StdEncoding.EncodeToString(blob)}
	encoded, err := json.Marshal(meta)
	if err != nil {
		u.t.Errorf("encode the encryption metadata: %v", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	envelope := encryptionEnvelope{Version: 1, Payload: base64.StdEncoding.EncodeToString(encoded)}
	body, err := json.Marshal(envelope)
	if err != nil {
		u.t.Errorf("encode the encryption envelope: %v", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

// serveSealedError answers the chat request with the refusal.
func (u *sealedErrorUpstream) serveSealedError(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	encHex := r.Header.Get(EncHeader)
	enc, err := hex.DecodeString(encHex)
	if err != nil {
		u.t.Errorf("the client sent no encapsulation key: %q", encHex)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	u.gotEnc = enc
	body := []byte(u.plaintext)
	if u.seal {
		sealed, err := u.sealResponse(enc, body)
		if err != nil {
			u.t.Errorf("seal the refusal: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		body = sealed
		w.Header().Set(NonceHeader, hex.EncodeToString(u.respNonce))
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(u.status)
	_, _ = w.Write(body)
}

// sealResponse seals a body under the RESPONSE key schedule.
//
// The server side of the exchange: the shared secret is computed against
// the CLIENT's ephemeral public key, and the response key schedule is
// seeded with the client's encapsulation key concatenated with the response
// nonce.
func (u *sealedErrorUpstream) sealResponse(clientEnc, plaintext []byte) ([]byte, error) {
	shared, err := curve25519.X25519(u.serverPriv, clientEnc)
	if err != nil {
		return nil, fmt.Errorf("lebrel: key agreement: %w", err)
	}
	// The shared secret's info is the client's encapsulation key
	// concatenated with the peer's public key — the same pair the client
	// used, in the same order.
	sharedSecret := labeledExpand(
		labeledExtract(nil, []byte("eae_prk"), shared, ehbpKEM),
		[]byte("shared_secret"),
		append(append([]byte{}, clientEnc...), u.serverPub...),
		32,
		ehbpKEM,
	)
	keySchedule := make([]byte, 0, 1+32+32)
	keySchedule = append(keySchedule, 0x00)
	keySchedule = append(keySchedule, labeledExtract(nil, []byte("psk_id_hash"), nil, ehbpSuite)...)
	keySchedule = append(keySchedule, labeledExtract(nil, []byte("info_hash"), ehbpRequestInfo, ehbpSuite)...)
	secret := labeledExtract(sharedSecret, []byte("secret"), nil, ehbpSuite)
	exported := labeledExpand(
		labeledExpand(secret, []byte("exp"), keySchedule, 32, ehbpSuite),
		[]byte("sec"),
		ehbpResponseInfo,
		32,
		ehbpSuite,
	)
	prk := hkdfExtract(append(append([]byte{}, clientEnc...), u.respNonce...), exported)
	key := hkdfExpand(prk, []byte("key"), 32)
	baseNonce := hkdfExpand(prk, []byte("nonce"), 12)
	aead, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	ciphertext := aead.Seal(nil, baseNonce, plaintext, nil)
	out := make([]byte, 4+len(ciphertext))
	binary.BigEndian.PutUint32(out[:4], uint32(len(ciphertext)))
	copy(out[4:], ciphertext)
	return out, nil
}

// bytesRepeat is a tiny helper so the test does not pull in bytes for one
// call.
func bytesRepeat(value byte, count int) []byte {
	out := make([]byte, count)
	for i := range out {
		out[i] = value
	}
	return out
}

// A refusal the upstream sealed must be read as the upstream's own words.
//
// This is the guard for the 504s: the native lane used to read the
// ciphertext, find no `model_not_allowed` marker, treat the refusal as an
// ordinary account failure and ask the next account — burning all 133
// accounts of the production pool before the first-byte deadline.
func TestSealedRefusalIsReadAsTheModelRefusalItIs(t *testing.T) {
	refusal := `{"error":{"code":"model_not_allowed","message":"Requested model is not available on this encrypted endpoint"}}`
	_, srv := newSealedErrorUpstream(t, http.StatusBadRequest, refusal, true)
	client := NewClient(WithBaseURL(srv.URL))
	_, err := client.Chat(t.Context(), map[string]string{SessionCookieName: "the-session-value"},
		[]Message{{Role: "user", Content: "hi"}}, "lebrel/glm-5.3-flash-uncensored", 16)
	if err == nil {
		t.Fatal("the refusal was not reported as an error")
	}
	var upstreamErr *UpstreamError
	if !asUpstreamError(err, &upstreamErr) {
		t.Fatalf("the error is not an *UpstreamError: %v", err)
	}
	if upstreamErr.Code != "model_not_allowed" {
		t.Errorf("code = %q, want %q", upstreamErr.Code, "model_not_allowed")
	}
	if !strings.Contains(upstreamErr.Message, "not available on this encrypted endpoint") {
		t.Errorf("message = %q, want the upstream's own text", upstreamErr.Message)
	}
	if !isModelRefusal(upstreamErr.Code, upstreamErr.Message, string(upstreamErr.Body)) {
		t.Errorf("the sealed refusal was not recognized as a model refusal: body = %q", string(upstreamErr.Body))
	}
	if !errorsIs(err, ErrModelNotAllowed) {
		t.Errorf("the sealed refusal does not match ErrModelNotAllowed: %v", err)
	}
	if upstreamErr.StatusCode != http.StatusBadRequest {
		t.Errorf("status = %d, want %d", upstreamErr.StatusCode, http.StatusBadRequest)
	}
}

// The body the error carries must be the PLAINTEXT, because every consumer
// that looks for the refusal's markers reads the body, not the code.
//
// The router's error classifier and the bridge's own model-refusal check
// both look at the body. A body that stayed ciphertext would keep them
// blind even though the code was right.
func TestSealedRefusalCarriesThePlaintextBody(t *testing.T) {
	refusal := `{"error":{"code":"model_not_allowed","message":"Requested model is not available on this encrypted endpoint"}}`
	_, srv := newSealedErrorUpstream(t, http.StatusBadRequest, refusal, true)
	client := NewClient(WithBaseURL(srv.URL))
	_, err := client.Chat(t.Context(), map[string]string{SessionCookieName: "the-session-value"},
		[]Message{{Role: "user", Content: "hi"}}, "lebrel/glm-5.3-flash-uncensored", 16)
	var upstreamErr *UpstreamError
	if !asUpstreamError(err, &upstreamErr) {
		t.Fatalf("the error is not an *UpstreamError: %v", err)
	}
	body := string(upstreamErr.Body)
	if !strings.Contains(body, "model_not_allowed") {
		t.Errorf("the body is not the upstream's plaintext: %q", body)
	}
	if strings.Contains(body, "\x00") {
		t.Errorf("the body still carries ciphertext: %q", body)
	}
}

// A refusal that arrives in the clear must still be read.
//
// Not every upstream answer is sealed, and the client must not depend on
// the body being sealed: the plain path is the fallback, not the special
// case.
func TestPlainRefusalIsStillRead(t *testing.T) {
	refusal := `{"error":{"code":"model_not_allowed","message":"model not allowed"}}`
	_, srv := newSealedErrorUpstream(t, http.StatusBadRequest, refusal, false)
	client := NewClient(WithBaseURL(srv.URL))
	_, err := client.Chat(t.Context(), map[string]string{SessionCookieName: "the-session-value"},
		[]Message{{Role: "user", Content: "hi"}}, "lebrel/glm-5.3-flash-uncensored", 16)
	var upstreamErr *UpstreamError
	if !asUpstreamError(err, &upstreamErr) {
		t.Fatalf("the error is not an *UpstreamError: %v", err)
	}
	if upstreamErr.Code != "model_not_allowed" {
		t.Errorf("code = %q, want %q", upstreamErr.Code, "model_not_allowed")
	}
	if !errorsIs(err, ErrModelNotAllowed) {
		t.Errorf("the refusal does not match ErrModelNotAllowed: %v", err)
	}
}

// A sealed body that cannot be opened must not lose the refusal.
//
// The plaintext is unreadable when the nonce is missing or the ciphertext is
// damaged. The error then carries the raw body: an unreadable refusal is
// still a refusal, and the code must not be silently blank.
func TestUnopenableSealedBodyKeepsTheRawRefusal(t *testing.T) {
	refusal := `{"error":{"code":"model_not_allowed","message":"Requested model is not available on this encrypted endpoint"}}`
	upstream, srv := newSealedErrorUpstream(t, http.StatusBadRequest, refusal, true)
	// Break the nonce, so the body cannot be opened.
	upstream.respNonce = make([]byte, 32)
	client := NewClient(WithBaseURL(srv.URL))
	_, err := client.Chat(t.Context(), map[string]string{SessionCookieName: "the-session-value"},
		[]Message{{Role: "user", Content: "hi"}}, "lebrel/glm-5.3-flash-uncensored", 16)
	var upstreamErr *UpstreamError
	if !asUpstreamError(err, &upstreamErr) {
		t.Fatalf("the error is not an *UpstreamError: %v", err)
	}
	if upstreamErr.StatusCode != http.StatusBadRequest {
		t.Errorf("status = %d, want %d", upstreamErr.StatusCode, http.StatusBadRequest)
	}
	if len(upstreamErr.Body) == 0 {
		t.Error("the error carries no body at all")
	}
}

// A credit refusal is NOT a session refusal.
//
// The upstream answers an empty balance with 403 as often as with 402. Read
// as a dead session, the lane signs in again, the account still has no
// credit, and the second refusal marks the account dead — a permanent loss
// for a balance that comes back at the daily reset.
func TestLebrelCreditRefusalIsNotASessionRefusal(t *testing.T) {
	refusal := `{"error":{"code":"insufficient_credit","message":"Insufficient credit balance to reserve this request"}}`
	_, srv := newSealedErrorUpstream(t, http.StatusForbidden, refusal, false)
	client := NewClient(WithBaseURL(srv.URL))
	_, err := client.Chat(t.Context(), map[string]string{SessionCookieName: "the-session-value"},
		[]Message{{Role: "user", Content: "hi"}}, "lebrel/glm-5.3-flash-uncensored", 16)
	if err == nil {
		t.Fatal("the refusal was not reported as an error")
	}
	if !errorsIs(err, ErrInsufficientCredit) {
		t.Errorf("the refusal does not match ErrInsufficientCredit: %v", err)
	}
	if errorsIs(err, ErrSessionExpired) {
		t.Errorf("a credit refusal was read as a session refusal: %v", err)
	}
}

// A genuine session refusal is still a session refusal.
//
// The credit marker only wins where it is present: a refusal that says
// nothing about the balance keeps the old reading, so the re-login path is
// untouched.
func TestLebrelGenuineSessionRefusalIsStillASessionRefusal(t *testing.T) {
	refusal := `{"error":{"code":"session_expired","message":"session expired"}}`
	_, srv := newSealedErrorUpstream(t, http.StatusForbidden, refusal, false)
	client := NewClient(WithBaseURL(srv.URL))
	_, err := client.Chat(t.Context(), map[string]string{SessionCookieName: "the-session-value"},
		[]Message{{Role: "user", Content: "hi"}}, "lebrel/glm-5.3-flash-uncensored", 16)
	if err == nil {
		t.Fatal("the refusal was not reported as an error")
	}
	if !errorsIs(err, ErrSessionExpired) {
		t.Errorf("the refusal does not match ErrSessionExpired: %v", err)
	}
	if errorsIs(err, ErrInsufficientCredit) {
		t.Errorf("a session refusal was read as a credit refusal: %v", err)
	}
}

// Every wording the upstream uses for an empty balance is a credit refusal.
//
// The status is not dependable, so the marker is the text — and all four
// wordings have to be recognised.
func TestLebrelCreditRefusalMarkersAreRecognised(t *testing.T) {
	for _, marker := range []string{
		"insufficient credit",
		"insufficient balance",
		"insufficient_quota",
		"insufficient quota",
	} {
		t.Run(marker, func(t *testing.T) {
			err := &UpstreamError{StatusCode: http.StatusPaymentRequired,
				Message: "Insufficient " + marker}
			if !errorsIs(err, ErrInsufficientCredit) {
				t.Errorf("%q was not read as a credit refusal", marker)
			}
			if errorsIs(err, ErrSessionExpired) {
				t.Errorf("%q was read as a session refusal", marker)
			}
		})
	}
}

// asUpstreamError is errors.As, spelled out so the test file does not need
// the errors import twice over.
func asUpstreamError(err error, target **UpstreamError) bool {
	for err != nil {
		if typed, ok := err.(*UpstreamError); ok {
			*target = typed
			return true
		}
		unwrapped, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = unwrapped.Unwrap()
	}
	return false
}

// errorsIs is errors.Is, spelled out.
func errorsIs(err, target error) bool {
	for err != nil {
		if err == target {
			return true
		}
		if matcher, ok := err.(interface{ Is(error) bool }); ok && matcher.Is(target) {
			return true
		}
		unwrapped, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = unwrapped.Unwrap()
	}
	return false
}
