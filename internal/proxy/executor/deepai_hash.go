package executor

import (
	"crypto/rand"
	"fmt"
	"math/big"
)

// The free lane's island-key algorithm, split out of deepai.go to keep the
// request path readable. Nothing here is generic: the page hashes the user
// agent, a random decimal string and a fixed salt through three rounds of a
// custom MD5-shaped compression, and only that constant produces a key the
// endpoint accepts.
const deepaiSalt = "hackers_become_a_little_stinkier_every_time_they_hack"

var deepaiTable = [64]int32{
	-680876936, -389564586, 606105819, -1044525330, -176418897, 1200080426, -1473231341, -45705983,
	1770035416, -1958414417, -42063, -1990404162, 1804603682, -40341101, -1502002290, 1236535329,
	-165796510, -1069501632, 643717713, -373897302, -701558691, 38016083, -660478335, -405537848,
	568446438, -1019803690, -187363961, 1163531501, -1444681467, -51403784, 1735328473, -1926607734,
	-378558, -2022574463, 1839030562, -35309556, -1530992060, 1272893353, -155497632, -1094730640,
	681279174, -358537222, -722521979, 76029189, -640364487, -421815835, 530742520, -995338651,
	-198630844, 1126891415, -1416354905, -57434055, 1700485571, -1894986606, -1051523, -2054922799,
	1873313359, -30611744, -1560198380, 1309151649, -145523070, -1120210379, 718787259, -343485551,
}

var deepaiShifts = [16]uint{7, 12, 17, 22, 5, 9, 14, 20, 4, 11, 16, 23, 6, 10, 15, 21}

func deepaiIslandHash(text string) string {
	data := append([]byte(text), 0x80)
	n := len(data) - 1
	c := ((n/4 + 2) | 15) - 1
	hSize := c + 16
	if hSize < 64 {
		hSize = 64
	}
	h := make([]uint32, hSize)
	h[c] = uint32(8 * n)
	for k := n; k >= 0; k-- {
		h[k>>2] |= uint32(data[k]) << (8 * (k & 3))
	}

	g := [4]uint32{1732584193, 4023233417, ^uint32(1732584193), ^uint32(4023233417)}
	for b := 0; b < c; b += 16 {
		state := g
		l := 0
		for l < 64 {
			d := int32(state[1])
			e := int32(state[2])
			f := int32(state[3])
			q := l >> 4
			var fn int32
			switch q {
			case 0:
				fn = (d & e) | (^d & f)
			case 1:
				fn = (f & d) | (^f & e)
			case 2:
				fn = d ^ e ^ f
			default:
				fn = e ^ (d | ^f)
			}
			midx := [4]int{l, 5*l + 1, 3*l + 5, 7 * l}[q]
			wi := b | (midx & 15)
			var hval int32
			if wi < len(h) {
				hval = int32(h[wi])
			}
			temp := state[0] + uint32(fn) + uint32(deepaiTable[l]) + uint32(hval)
			sh := deepaiShifts[4*q+(l&3)]
			l++
			rot := (temp << sh) | (temp >> (32 - sh))
			state = [4]uint32{uint32(f), uint32(d) + rot, uint32(d), uint32(e)}
		}
		for idx := 3; idx >= 0; idx-- {
			g[idx] += state[idx]
		}
	}

	var out [32]byte
	for l := 0; l < 32; l++ {
		word := int32(g[l>>3])
		nibble := (word >> uint((4*(1^l))&31)) & 15
		out[l] = "0123456789abcdef"[nibble]
	}
	for i, j := 0, 31; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return string(out[:])
}

func deepaiGenerateKey(ua, randStr string) string {
	inner := deepaiIslandHash(ua + randStr + deepaiSalt)
	mid := deepaiIslandHash(ua + inner)
	outer := deepaiIslandHash(ua + mid)
	return fmt.Sprintf("tryit-%s-%s", randStr, outer)
}

func deepaiRandomStr() string {
	n, _ := rand.Int(rand.Reader, big.NewInt(100000000000))
	return n.String()
}
