// Package lebrel is the native client for lebrel.ai.
//
// lebrel.ai has no free inference API: an inference key (`leb_live_…`) only
// spends prepaid credit, and a free account answers `402 insufficient_quota`.
// The free allowance — 20 chat turns per account per day, reset at 00:00 UTC —
// is reachable only through the session cookie on the encrypted web endpoint
// (`POST /api/chat/encrypted`, EHPB/HPKE transport).
//
// So the protocol this package speaks is three things:
//
//   - the Cap proof-of-work the signup path demands (pow.go). It is not part
//     of the chat path, but a proof is what a future signup needs, and the
//     solver is the part that is easy to get subtly wrong.
//   - the EHPB/HPKE encrypted transport (ehpb.go): X25519 ECDH, HKDF key
//     schedule, AES-256-GCM, a sealed request and a chunked sealed response.
//   - the account pool (pool.go) that owns the session cookies, rotates them
//     over the daily allowance and re-signs an expired session.
//
// The bridge this replaces was a Python process on the operator's machine
// holding the same pool and speaking plain OpenAI-compatible HTTP to whoever
// pointed at it. Nothing here changes the wire contract of that bridge: the
// model catalogue, the failure vocabulary and the system-message folding are
// the bridge's, and the gateway keeps them.
package lebrel

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"runtime"
	"sync"
)

// The upstream's proof-of-work parameters, as published by the challenge
// endpoint. The challenge itself states how many pairs to solve (the `c`
// field), how long the salts are (`s`) and how long the targets are (`d`);
// these are the values observed on 2026-12-10 and the ceilings this package
// refuses to exceed.
const (
	// PoWDefaultPairs is how many (salt, target) pairs a challenge carries
	// when it does not say otherwise.
	PoWDefaultPairs = 80
	// PoWMaxPairs bounds the work a single challenge can ask for. The
	// upstream published 80 pairs at a 16-bit target; a challenge asking
	// for far more is either a mistake or an attempt to pin the gateway's
	// CPU, and this package refuses it rather than spend minutes on it.
	PoWMaxPairs = 256
	// PoWMaxTargetHex bounds the target length in hex characters. The
	// upstream uses 4 hex digits (16 bits), so a longer target is a brute
	// force that grows exponentially.
	PoWMaxTargetHex = 8
	// PoWMaxSaltLen bounds the salt length. The upstream uses 32 hex
	// characters.
	PoWMaxSaltLen = 256
	// PoWMaxNonce bounds the brute-force search. At a 16-bit target the
	// expected work is ~65k hashes; this ceiling is three orders of
	// magnitude above that and only exists so a pathological target
	// terminates.
	PoWMaxNonce = 1 << 24
)

// ErrPoWTooHard is returned when a challenge asks for more work than this
// package is willing to do.
var ErrPoWTooHard = errors.New("lebrel: proof-of-work challenge is too hard")

// PoWChallenge is one pair of the upstream's proof-of-work: a salt that is
// expanded into a prefix, and a target the hash of that prefix must match.
type PoWChallenge struct {
	// Salt is the seed the upstream's PRNG expands into the prefix.
	Salt string
	// Target is the hex prefix the SHA-256 digest must start with.
	Target string
}

// PoWSolution is the nonce that satisfies one challenge pair.
type PoWSolution struct {
	// Index is the pair's position in the challenge list, 1-based — the
	// upstream numbers its pairs that way.
	Index int
	// Nonce is the value that made the digest match.
	Nonce uint64
}

// PRNG is the upstream's deterministic PRNG. It is reproduced here because
// the challenge's salt and target are not sent as-is: the server sends a
// token and a shape (how many pairs, how long the salt, how long the
// target), and the client has to derive the same strings the server will
// check them against.
//
// The state machine is the classic xorshift32, seeded by an FNV-ish fold of
// the seed string:
//
//	state = seed
//	state ^= state << 13
//	state ^= state >> 17
//	state ^= state << 5
//
// The output is the state rendered as 8 hex digits, zero-padded.
type PRNG struct {
	state uint32
}

// NewPRNG seeds the PRNG with a string.
//
// The seeding is the upstream's, and it is not a plain FNV-1a. The upstream
// truncates the state to 32 bits, XORs the character in, and then ADDS a sum
// of five shifted copies of that result. The sum is not wrapped back into 32
// bits, so the state leaves the loop wider than 32 bits and is truncated
// again on the next character.
//
// The arithmetic is reproduced exactly, because a PRNG that merely looks
// similar derives salts the server does not accept:
//
//   - the XOR of a signed 32-bit value with a byte is the same as the XOR of
//     their unsigned forms, read back as signed (Python's XOR on negatives
//     uses infinite two's complement, so the low 32 bits are identical);
//   - the sum of five signed 32-bit terms is carried in 64 bits and truncated
//     on the next character, exactly like the upstream's unbounded int.
func NewPRNG(seed string) *PRNG {
	v := int64(2166136261)
	for _, ch := range []byte(seed) {
		// v = i32(v) ^ ord(ch)
		x := int64(int32(uint32(v) ^ uint32(ch)))
		// v += sum(i32(i32(v) << k) for k in (1, 4, 7, 8, 24))
		sum := int64(0)
		for _, shift := range []uint{1, 4, 7, 8, 24} {
			sum += int64(int32(uint32(x) << shift))
		}
		v = x + sum
	}
	return &PRNG{state: uint32(v)}
}

// Next returns the next 32-bit value.
func (p *PRNG) Next() uint32 {
	s := p.state
	s ^= s << 13
	s ^= s >> 17
	s ^= s << 5
	p.state = s
	return s
}

// Hex renders the next value as 8 zero-padded hex digits.
func (p *PRNG) Hex() string {
	var buf [4]byte
	binary.BigEndian.PutUint32(buf[:], p.Next())
	return hex.EncodeToString(buf[:])
}

// Expand renders length hex digits out of the PRNG.
func (p *PRNG) Expand(length int) string {
	out := make([]byte, 0, length)
	for len(out) < length {
		out = append(out, p.Hex()...)
	}
	return string(out[:length])
}

// DerivePoWChallenges expands the upstream's challenge shape into the
// (salt, target) pairs the client has to solve.
//
// The upstream sends a token and a shape — the number of pairs (`c`), the
// salt length (`s`) and the target length (`d`). The pairs are derived as
//
//	salt_j   = PRNG(token + j).Expand(s)
//	target_j = PRNG(token + j + "d").Expand(d)
//
// for j = 1..c, which is the order the upstream's own client uses.
func DerivePoWChallenges(token string, count, saltLen, targetLen int) ([]PoWChallenge, error) {
	if token == "" {
		return nil, fmt.Errorf("lebrel: proof-of-work challenge has no token")
	}
	if count <= 0 {
		count = PoWDefaultPairs
	}
	if count > PoWMaxPairs {
		return nil, fmt.Errorf("%w: %d pairs", ErrPoWTooHard, count)
	}
	if saltLen <= 0 || saltLen > PoWMaxSaltLen {
		return nil, fmt.Errorf("%w: salt length %d", ErrPoWTooHard, saltLen)
	}
	if targetLen <= 0 || targetLen > PoWMaxTargetHex {
		return nil, fmt.Errorf("%w: target length %d", ErrPoWTooHard, targetLen)
	}
	pairs := make([]PoWChallenge, 0, count)
	for j := 1; j <= count; j++ {
		suffix := fmt.Sprintf("%d", j)
		salt := NewPRNG(token + suffix).Expand(saltLen)
		target := NewPRNG(token + suffix + "d").Expand(targetLen)
		pairs = append(pairs, PoWChallenge{Salt: salt, Target: target})
	}
	return pairs, nil
}

// targetBytes decodes a hex target into the bytes a digest is compared
// against, plus the mask of the last, partially-specified byte.
//
// The upstream's target is a hex prefix of a SHA-256 digest, and it counts
// BITS, not bytes: 4 hex digits mean 16 bits, so the first two bytes of the
// digest must match exactly. An odd number of hex digits leaves a half byte
// over, and only the top bits of that byte are compared.
//
// The upstream's own arithmetic, transcribed:
//
//	full_bytes = (4 * len(target)) / 8      (integer division)
//	rem_bits   = (4 * len(target)) % 8
//	mask       = (0xFF << (8 - rem_bits)) & 0xFF   (0 when rem_bits is 0)
//
// The decoded target is zero-padded to an even number of hex digits before
// decoding, so the masked byte always exists.
func targetBytes(target string) (full []byte, last byte, mask byte, err error) {
	if target == "" {
		return nil, 0, 0, fmt.Errorf("lebrel: proof-of-work target is empty")
	}
	bits := 4 * len(target)
	fullBytes := bits / 8
	remBits := bits % 8
	padded := target
	if len(padded)%2 == 1 {
		padded += "0"
	}
	raw, err := hex.DecodeString(padded)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("lebrel: proof-of-work target is not hex: %w", err)
	}
	need := fullBytes
	if remBits != 0 {
		need++
	}
	if len(raw) < need {
		return nil, 0, 0, fmt.Errorf("lebrel: proof-of-work target is too short: %q", target)
	}
	if remBits == 0 {
		return raw[:fullBytes], 0, 0, nil
	}
	return raw[:fullBytes], raw[fullBytes], byte((0xFF << (8 - uint(remBits))) & 0xFF), nil
}

// SolvePair brute-forces one challenge pair and returns the nonce whose
// SHA-256(salt + decimal nonce) starts with the target.
//
// The upstream hashes the salt and the nonce as ASCII, separated by nothing:
// sha256(salt + str(nonce)).
func SolvePair(pair PoWChallenge) (uint64, error) {
	full, last, mask, err := targetBytes(pair.Target)
	if err != nil {
		return 0, err
	}
	prefix := []byte(pair.Salt)
	digest := make([]byte, 0, sha256.Size)
	nonceBytes := make([]byte, 0, 20)
	h := sha256.New()
	for nonce := uint64(0); nonce < PoWMaxNonce; nonce++ {
		nonceBytes = strconvAppendUint(nonceBytes[:0], nonce)
		h.Reset()
		h.Write(prefix)
		h.Write(nonceBytes)
		digest = h.Sum(digest[:0])
		if matchesTarget(digest, full, last, mask) {
			return nonce, nil
		}
	}
	return 0, fmt.Errorf("%w: no nonce matched the target", ErrPoWTooHard)
}

// matchesTarget reports whether the digest starts with the target bytes and,
// when the target ends mid-byte, whether the masked bits of that byte match.
//
// The upstream compares the masked byte on BOTH sides: the digest's byte and
// the target's byte are each masked before they are compared.
func matchesTarget(digest, full []byte, last, mask byte) bool {
	if len(digest) < len(full)+1 {
		return false
	}
	for i := range full {
		if digest[i] != full[i] {
			return false
		}
	}
	if mask == 0 {
		return true
	}
	return digest[len(full)]&mask == last&mask
}

// strconvAppendUint appends the decimal form of v to dst without pulling in
// the strconv allocation on the hot path of the brute force.
func strconvAppendUint(dst []byte, v uint64) []byte {
	if v == 0 {
		return append(dst, '0')
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return append(dst, buf[i:]...)
}

// SolvePoW solves every pair of a challenge in parallel and returns the
// solutions in the challenge's order.
//
// The work is CPU-bound and embarrassingly parallel, so it is spread over the
// available cores — but bounded, because the gateway also has to serve LLM
// traffic on the same box (§4.G: bound everything that grows).
func SolvePoW(pairs []PoWChallenge) ([]PoWSolution, error) {
	if len(pairs) == 0 {
		return nil, fmt.Errorf("lebrel: proof-of-work challenge is empty")
	}
	workers := runtime.NumCPU()
	if workers > len(pairs) {
		workers = len(pairs)
	}
	if workers < 1 {
		workers = 1
	}
	if workers > 8 {
		workers = 8
	}
	solutions := make([]PoWSolution, len(pairs))
	errs := make([]error, len(pairs))
	var wg sync.WaitGroup
	next := make(chan int)
	go func() {
		defer close(next)
		for i := range pairs {
			next <- i
		}
	}()
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				nonce, err := SolvePair(pairs[i])
				if err != nil {
					errs[i] = err
					continue
				}
				solutions[i] = PoWSolution{Index: i + 1, Nonce: nonce}
			}
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return solutions, nil
}
