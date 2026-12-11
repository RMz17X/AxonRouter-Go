package lebrel

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"

	"golang.org/x/crypto/curve25519"
)

// The EHPB (OHTTP) encrypted transport lebrel.ai's web client speaks.
//
// The request path:
//
//	X25519 ECDH  ->  HKDF key schedule  ->  AES-256-GCM
//
// The client generates an ephemeral key pair, sends its public half in the
// `Ehbp-Encapsulated-Key` header, and derives the shared secret against the
// server's public key. The request body is the sealed plaintext prefixed
// with its 4-byte big-endian length:
//
//	len(ciphertext) || ciphertext
//
// The response path is different, and this is where the dialect matters: the
// server does NOT reuse the request key. It sends a nonce in the
// `Ehbp-Response-Nonce` header, and the response key and base nonce are
// derived from the client's encapsulation key concatenated with that nonce,
// seeded by the exporter the request key schedule produced. The body is a
// sequence of length-prefixed chunks, each sealed under a base nonce XORed
// with the chunk's sequence number.
//
// The suite constants below are the upstream's, not RFC 9180's: the label
// prefix is `HPKE-v1`, the suite id is a 6-byte constant, and the key
// schedule is the "base mode" one with an EHPB-specific info string.
var (
	// ehbpSuite is the cipher suite id the upstream pins.
	ehbpSuite = []byte("HPKE\x00\x20\x00\x01\x00\x02")
	// ehbpKEM is the KEM id the upstream pins.
	ehbpKEM = []byte("KEM\x00\x20")
	// ehbpRequestInfo is the info string bound into the request key
	// schedule.
	ehbpRequestInfo = []byte("ehbp request")
	// ehbpResponseInfo is the info string bound into the exporter.
	ehbpResponseInfo = []byte("ehbp response")
)

// EncHeader names the header carrying the client's encapsulation key.
const EncHeader = "Ehbp-Encapsulated-Key"

// NonceHeader names the header carrying the server's response nonce.
const NonceHeader = "Ehbp-Response-Nonce"

// hkdfExtract is the HKDF extract step (RFC 5869) with SHA-256.
func hkdfExtract(salt, ikm []byte) []byte {
	mac := hmac.New(sha256.New, salt)
	mac.Write(ikm)
	return mac.Sum(nil)
}

// hkdfExpand is the HKDF expand step (RFC 5869) with SHA-256.
func hkdfExpand(prk, info []byte, length int) []byte {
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

// labeledExtract is the HPKE labeled extract: the salt, the label and the
// suite id are folded into the HKDF info.
func labeledExtract(salt, label, ikm []byte, suite []byte) []byte {
	info := make([]byte, 0, len("HPKE-v1")+len(suite)+len(label))
	info = append(info, "HPKE-v1"...)
	info = append(info, suite...)
	info = append(info, label...)
	return hkdfExtract(salt, append(info, ikm...))
}

// labeledExpand is the HPKE labeled expand: the length is prefixed to the
// info so a shorter key schedule cannot be confused with a longer one.
func labeledExpand(secret, label, info []byte, length int, suite []byte) []byte {
	full := make([]byte, 0, 2+len("HPKE-v1")+len(suite)+len(label)+len(info))
	var l [2]byte
	binary.BigEndian.PutUint16(l[:], uint16(length))
	full = append(full, l[:]...)
	full = append(full, "HPKE-v1"...)
	full = append(full, suite...)
	full = append(full, label...)
	full = append(full, info...)
	return hkdfExpand(secret, full, length)
}

// Context is one EHPB session: the client's encapsulation key and the keys
// derived from it.
//
// A Context is used for exactly one request and its response. Reusing it
// would reuse the same key and nonce pair for two plaintexts, which is what
// the AEAD is there to prevent.
type Context struct {
	// enc is the client's ephemeral public key — the `enc` half of the
	// X25519 exchange, sent in the EncHeader.
	enc []byte
	// key is the request sealing key.
	key []byte
	// nonce is the request sealing nonce.
	nonce []byte
	// exported is the exporter the response key schedule is seeded with.
	exported []byte
}

// NewContext derives the session keys against the server's public key.
//
// The server's key comes from the `hpkeConfig` blob in the encryption
// metadata: three bytes of prefix, then the 32-byte X25519 public key.
func NewContext(peerPublicKey []byte) (*Context, error) {
	priv, enc, err := generateX25519()
	if err != nil {
		return nil, err
	}
	return newContextWithKey(priv, enc, peerPublicKey)
}

// newContextWithKey derives the session keys from a known private key.
//
// It exists so the key schedule can be pinned against the reference client's
// vectors: the derived key depends on the client's own public half (it is
// folded into the shared-secret info), so a test needs a fixed ephemeral
// key to compare against a fixed reference output.
func newContextWithKey(priv, enc, peerPublicKey []byte) (*Context, error) {
	if len(peerPublicKey) != 32 {
		return nil, fmt.Errorf("lebrel: hpke public key must be 32 bytes, got %d", len(peerPublicKey))
	}
	if len(priv) != 32 || len(enc) != 32 {
		return nil, fmt.Errorf("lebrel: hpke key pair must be 32 bytes each")
	}
	shared, err := curve25519.X25519(priv, peerPublicKey)
	if err != nil {
		return nil, fmt.Errorf("lebrel: hpke key agreement: %w", err)
	}
	sharedSecret := labeledExpand(
		labeledExtract(nil, []byte("eae_prk"), shared, ehbpKEM),
		[]byte("shared_secret"),
		append(append([]byte{}, enc...), peerPublicKey...),
		32,
		ehbpKEM,
	)
	// The key schedule is the HPKE base-mode one, with the EHPB request
	// info string bound in as the info_hash.
	keySchedule := make([]byte, 0, 1+32+32)
	keySchedule = append(keySchedule, 0x00)
	keySchedule = append(keySchedule, labeledExtract(nil, []byte("psk_id_hash"), nil, ehbpSuite)...)
	keySchedule = append(keySchedule, labeledExtract(nil, []byte("info_hash"), ehbpRequestInfo, ehbpSuite)...)

	secret := labeledExtract(sharedSecret, []byte("secret"), nil, ehbpSuite)
	key := labeledExpand(secret, []byte("key"), keySchedule, 32, ehbpSuite)
	nonce := labeledExpand(secret, []byte("base_nonce"), keySchedule, 12, ehbpSuite)
	exported := labeledExpand(
		labeledExpand(secret, []byte("exp"), keySchedule, 32, ehbpSuite),
		[]byte("sec"),
		ehbpResponseInfo,
		32,
		ehbpSuite,
	)
	return &Context{enc: enc, key: key, nonce: nonce, exported: exported}, nil
}

// Enc returns the client's encapsulation key — the value the EncHeader
// carries.
func (c *Context) Enc() []byte { return c.enc }

// Seal encrypts the plaintext and frames it as the upstream expects:
// the 4-byte big-endian ciphertext length followed by the ciphertext.
func (c *Context) Seal(plaintext []byte) ([]byte, error) {
	aead, err := newGCM(c.key)
	if err != nil {
		return nil, err
	}
	ciphertext := aead.Seal(nil, c.nonce, plaintext, nil)
	out := make([]byte, 4+len(ciphertext))
	binary.BigEndian.PutUint32(out[:4], uint32(len(ciphertext)))
	copy(out[4:], ciphertext)
	return out, nil
}

// Open decrypts a chunked response body.
//
// The body is a sequence of length-prefixed chunks. Each chunk is sealed
// under the base nonce XORed with the chunk's sequence number, and the
// sequence number is written into the LAST four bytes of the nonce, least
// significant byte first.
func (c *Context) Open(body []byte, nonceHex string) ([]byte, error) {
	respNonce, err := hex.DecodeString(nonceHex)
	if err != nil {
		return nil, fmt.Errorf("lebrel: response nonce is not hex: %w", err)
	}
	prk := hkdfExtract(append(append([]byte{}, c.enc...), respNonce...), c.exported)
	key := hkdfExpand(prk, []byte("key"), 32)
	baseNonce := hkdfExpand(prk, []byte("nonce"), 12)
	aead, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, len(body))
	pos := 0
	var seq uint32
	for pos+4 <= len(body) {
		size := int(binary.BigEndian.Uint32(body[pos : pos+4]))
		pos += 4
		if size == 0 {
			continue
		}
		if pos+size > len(body) {
			return nil, fmt.Errorf("lebrel: encrypted response is truncated")
		}
		chunk := body[pos : pos+size]
		pos += size
		nonce := make([]byte, len(baseNonce))
		copy(nonce, baseNonce)
		for shift := 0; shift < 4; shift++ {
			nonce[len(nonce)-1-shift] ^= byte(seq >> (shift * 8))
		}
		plain, err := aead.Open(nil, nonce, chunk, nil)
		if err != nil {
			return nil, fmt.Errorf("lebrel: decrypt the encrypted response: %w", err)
		}
		out = append(out, plain...)
		seq++
	}
	return out, nil
}

// generateX25519 draws an ephemeral key pair.
//
// The private scalar is clamped exactly as RFC 7748 requires, and the public
// half is the base-point multiplication of the clamped scalar.
func generateX25519() (priv, pub []byte, err error) {
	priv = make([]byte, 32)
	if _, err = rand.Read(priv); err != nil {
		return nil, nil, fmt.Errorf("lebrel: read the hpke entropy: %w", err)
	}
	priv[0] &= 248
	priv[31] &= 127
	priv[31] |= 64
	var scalar, base, out [32]byte
	copy(scalar[:], priv)
	copy(base[:], curve25519.Basepoint)
	curve25519.ScalarBaseMult(&out, &scalar)
	return scalar[:], out[:], nil
}

// newGCM builds the AES-256-GCM AEAD the transport uses.
func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("lebrel: build the aes cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("lebrel: build the gcm mode: %w", err)
	}
	return aead, nil
}
