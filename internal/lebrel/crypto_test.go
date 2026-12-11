package lebrel

import (
	"encoding/hex"
	"testing"

	"golang.org/x/crypto/curve25519"
)

// The upstream's PRNG and the challenge pairs it derives. The vectors come
// from the reference client, so a drift in the seeding or in the expansion
// shows up here rather than as an upstream refusal hours later.
func TestDerivePoWChallengesMatchesUpstream(t *testing.T) {
	tests := []struct {
		name      string
		token     string
		count     int
		saltLen   int
		targetLen int
		want      [][2]string
		wantErr   bool
	}{
		{
			name:      "the reference client's five pairs",
			token:     "abc123",
			count:     5,
			saltLen:   32,
			targetLen: 4,
			want: [][2]string{
				{"38b2d81515b9706d4d2d7b57aabaa4f4", "40e0"},
				{"77f0cdc8a776a76c00f8ca812cb42cf5", "e183"},
				{"865e2066080ae8aff6fb6620ddda4cdf", "8b2a"},
				{"ccd1d9250955593fec2fe8c637d32bfd", "c7ca"},
				{"a54bd93d13eed76be979aeaa493c9f7c", "8f90"},
			},
		},
		{
			// The upstream derives the pair from the token plus the pair
			// index, so the first pair's seed is "tok11".
			name:      "a short salt and a short target",
			token:     "tok1",
			count:     1,
			saltLen:   8,
			targetLen: 2,
			want:      [][2]string{{"69b79c44", "ef"}},
		},
		{
			name:      "a zero count falls back to the default pair count",
			token:     "tok1",
			count:     0,
			saltLen:   8,
			targetLen: 2,
			wantErr:   false,
		},
		{
			name:      "an empty token is refused",
			token:     "",
			count:     1,
			saltLen:   8,
			targetLen: 2,
			wantErr:   true,
		},
		{
			name:      "a pair count beyond the ceiling is refused",
			token:     "tok1",
			count:     PoWMaxPairs + 1,
			saltLen:   8,
			targetLen: 2,
			wantErr:   true,
		},
		{
			name:      "a target longer than the ceiling is refused",
			token:     "tok1",
			count:     1,
			saltLen:   8,
			targetLen: PoWMaxTargetHex + 1,
			wantErr:   true,
		},
		{
			name:      "a salt longer than the ceiling is refused",
			token:     "tok1",
			count:     1,
			saltLen:   PoWMaxSaltLen + 1,
			targetLen: 2,
			wantErr:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := DerivePoWChallenges(tt.token, tt.count, tt.saltLen, tt.targetLen)
			if (err != nil) != tt.wantErr {
				t.Fatalf("DerivePoWChallenges() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if len(tt.want) == 0 {
				if len(got) == 0 {
					t.Fatalf("DerivePoWChallenges() returned no pairs")
				}
				return
			}
			if len(got) != len(tt.want) {
				t.Fatalf("DerivePoWChallenges() returned %d pairs, want %d", len(got), len(tt.want))
			}
			for i, pair := range got {
				if pair.Salt != tt.want[i][0] || pair.Target != tt.want[i][1] {
					t.Errorf("pair %d = %v, want %v", i, pair, tt.want[i])
				}
			}
		})
	}
}

// The nonce the reference client finds for a known pair.
func TestSolvePairMatchesUpstream(t *testing.T) {
	tests := []struct {
		name    string
		salt    string
		target  string
		want    uint64
		wantErr bool
	}{
		{name: "the reference client's first pair", salt: "38b2d81515b9706d4d2d7b57aabaa4f4", target: "40e0", want: 42207},
		{name: "the reference client's second pair", salt: "77f0cdc8a776a76c00f8ca812cb42cf5", target: "e183", want: 40682},
		{name: "the reference client's third pair", salt: "865e2066080ae8aff6fb6620ddda4cdf", target: "8b2a", want: 120170},
		{name: "a target that is not hex is refused", salt: "abc", target: "zzzz", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := SolvePair(PoWChallenge{Salt: tt.salt, Target: tt.target})
			if (err != nil) != tt.wantErr {
				t.Fatalf("SolvePair() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if got != tt.want {
				t.Errorf("SolvePair() = %d, want %d", got, tt.want)
			}
		})
	}
}

// SolvePoW solves every pair of a challenge and keeps the challenge's order.
func TestSolvePoWKeepsOrder(t *testing.T) {
	pairs, err := DerivePoWChallenges("abc123", 3, 32, 4)
	if err != nil {
		t.Fatalf("DerivePoWChallenges: %v", err)
	}
	solutions, err := SolvePoW(pairs)
	if err != nil {
		t.Fatalf("SolvePoW: %v", err)
	}
	if len(solutions) != len(pairs) {
		t.Fatalf("SolvePoW returned %d solutions, want %d", len(solutions), len(pairs))
	}
	want := []uint64{42207, 40682, 120170}
	for i, solution := range solutions {
		if solution.Index != i+1 {
			t.Errorf("solution %d has index %d, want %d", i, solution.Index, i+1)
		}
		if solution.Nonce != want[i] {
			t.Errorf("solution %d nonce = %d, want %d", i, solution.Nonce, want[i])
		}
	}
}

// The EHPB key schedule, against the reference client's own output.
//
// The reference client used a FIXED private key, and the derived key
// depends on the client's own public half, so the vectors only pin the key
// schedule — which is the part that has to be exact.
func TestEhpbKeyScheduleMatchesUpstream(t *testing.T) {
	priv := make([]byte, 32)
	for i := range priv {
		priv[i] = byte(i)
	}
	peer := make([]byte, 32)
	for i := range peer {
		peer[i] = byte(32 + i)
	}
	var scalar [32]byte
	copy(scalar[:], priv)
	var pub [32]byte
	curve25519.ScalarBaseMult(&pub, &scalar)

	ctx, err := newContextWithKey(priv[:], pub[:], peer)
	if err != nil {
		t.Fatalf("newContextWithKey: %v", err)
	}
	tests := []struct {
		name string
		got  string
		want string
	}{
		{name: "the encapsulation key", got: hex.EncodeToString(ctx.enc), want: "8f40c5adb68f25624ae5b214ea767a6ec94d829d3d7b5e1ad1ba6f3e2138285f"},
		{name: "the request key", got: hex.EncodeToString(ctx.key), want: "d28bac7b615ebe9a7161c0183903028980a810b03137dfe70a7659d83782f0e1"},
		{name: "the request nonce", got: hex.EncodeToString(ctx.nonce), want: "ed02d995e07e729f62cc3b09"},
		{name: "the exporter", got: hex.EncodeToString(ctx.exported), want: "a6082ef62b8e88bb71cc268618032879ab516f5712bff4d0b6908e48e67d0b89"},
	}
	for _, tt := range tests {
		if tt.got != tt.want {
			t.Errorf("%s = %s, want %s", tt.name, tt.got, tt.want)
		}
	}
}

// The sealed request and the opened response, against the reference client's
// own bytes.
func TestEhpbSealAndOpenMatchUpstream(t *testing.T) {
	priv := make([]byte, 32)
	for i := range priv {
		priv[i] = byte(i)
	}
	peer := make([]byte, 32)
	for i := range peer {
		peer[i] = byte(32 + i)
	}
	var scalar [32]byte
	copy(scalar[:], priv)
	var pub [32]byte
	curve25519.ScalarBaseMult(&pub, &scalar)

	ctx, err := newContextWithKey(priv[:], pub[:], peer)
	if err != nil {
		t.Fatalf("newContextWithKey: %v", err)
	}
	sealed, err := ctx.Seal([]byte("hello lebrel"))
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if got, want := hex.EncodeToString(sealed), "0000001cfa396eac62ce20c3868b75ee30a61c67fd01bf8fcc309998f0bc4c53"; got != want {
		t.Errorf("sealed = %s, want %s", got, want)
	}

	body, err := hex.DecodeString("00000019f0ca2e1b1ec189f66d1dfad7da0de0a424e3656f5111211817000000198fe2d441e9dd5ac76cabe53d4d0df2b128fb111eb9e77eecbe")
	if err != nil {
		t.Fatalf("decode the response body: %v", err)
	}
	plain, err := ctx.Open(body, "404142434445464748494a4b4c4d4e4f505152535455565758595a5b5c5d5e5f")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if got, want := string(plain), "chunk-onechunk-two"; got != want {
		t.Errorf("opened = %q, want %q", got, want)
	}
}

// A context opened with a wrong nonce must not yield plaintext.
func TestEhbpOpenRejectsAWrongNonce(t *testing.T) {
	// A peer key that is not a low-order point: the all-zero key makes
	// the key agreement itself fail, which is a different refusal.
	peer := make([]byte, 32)
	for i := range peer {
		peer[i] = byte(i + 1)
	}
	ctx, err := NewContext(peer)
	if err != nil {
		t.Fatalf("NewContext: %v", err)
	}
	sealed, err := ctx.Seal([]byte("hello"))
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if _, err := ctx.Open(sealed, "00"); err == nil {
		t.Fatalf("Open with a wrong nonce returned no error")
	}
}
