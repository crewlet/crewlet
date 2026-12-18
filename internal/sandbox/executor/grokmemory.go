package executor

import (
	"encoding/binary"
	"encoding/hex"
	"math/bits"
	"path"
	"strings"
)

// GROK BUILD'S WORKSPACE MEMORY IS KEYED BY THE BOX'S PATH: 2.0.15 keeps the
// memory of a working directory outside any repository, as the box home is,
// in `~/.grok/memory-v2/workspaces/<name>-<hash>/`: the name its realpath's
// last element, each ASCII letter lowercased and each run of anything but an
// ASCII letter or digit one hyphen, none leading or trailing, `workspace`
// where nothing is left, cut to [grokKeyNameMax]; the hash the first 8 hex
// digits of the realpath's BLAKE3 (measured:
// testdata/grok/2.0.15/key/measured.txt, every line of which
// [grokWorkspaceKey] reproduces). The set holds the directory as
// [memoryKeyToken], so a seat's memory follows it into a box of another home.

// grokKeyNameMax is where Grok 2.0.15 cuts a key's name (measured: names of
// 100 and 200 ASCII letters kept 40).
const grokKeyNameMax = 40

// grokKeyPathMax is the longest realpath whose key is computed: one BLAKE3
// chunk. Grok 2.0.15 started in no home of 1,028 or 2,034 bytes (measured:
// exit 1), so no box it runs in is past it.
const grokKeyPathMax = 1024

// grokMemoryDir is memory-v2 under the box's home, every scope of the Grok
// row lying under it.
func (p Paths) grokMemoryDir() string { return p.GrokHome() + "/memory-v2" }

// grokWorkspaceKey is the directory Grok 2.0.15 keeps the memory of its
// working directory in, for that directory's realpath, and false where the
// rule is not measured for it, the take then naming the scope unkeyed: a path
// past [grokKeyPathMax], since Grok refused to start in a home of 1,028 bytes
// or more (measured: exit 1, no key made), and a last element past
// [grokKeyNameMax] holding anything but ASCII letters and digits (whether the
// cut falls before or after the hyphens is not measured).
func grokWorkspaceKey(realpath string) (string, bool) {
	if !strings.HasPrefix(realpath, "/") || len(realpath) > grokKeyPathMax {
		return "", false
	}
	base := path.Base(realpath)
	var name strings.Builder
	plain, gap := true, false
	for i := range len(base) {
		c := base[i]
		switch {
		case 'A' <= c && c <= 'Z':
			c += 'a' - 'A'
		case 'a' <= c && c <= 'z', '0' <= c && c <= '9':
		default:
			plain, gap = false, true
			continue
		}
		if gap && name.Len() > 0 {
			name.WriteByte('-')
		}
		gap = false
		name.WriteByte(c)
	}
	if len(base) > grokKeyNameMax && !plain {
		return "", false
	}
	key := name.String()
	if key == "" {
		key = "workspace"
	}
	if len(key) > grokKeyNameMax {
		key = key[:grokKeyNameMax]
	}
	sum := blake3Chunk([]byte(realpath))
	return key + "-" + hex.EncodeToString(sum[:4]), true
}

// blake3IV is BLAKE3's initial chaining value, SHA-256's.
var blake3IV = [8]uint32{0x6A09E667, 0xBB67AE85, 0x3C6EF372, 0xA54FF53A, 0x510E527F, 0x9B05688C, 0x1F83D9AB,
	0x5BE0CD19}

// blake3Perm is the message word permutation between rounds.
var blake3Perm = [16]int{2, 6, 3, 10, 7, 0, 4, 13, 1, 11, 12, 5, 9, 14, 15, 8}

// BLAKE3's domain flags for a chunk's first and last block and the root.
const (
	blake3ChunkStart = 1
	blake3ChunkEnd   = 2
	blake3Root       = 8
)

// blake3Chunk is the 32-byte BLAKE3 hash of in, at most one chunk
// ([grokKeyPathMax] bytes), as the specification's reference computes it:
// the chunk's blocks compressed in turn, the last as the root. Grok's key is
// the only reader, so the tree a longer input takes is not built.
func blake3Chunk(in []byte) [32]byte {
	cv := blake3IV
	blocks := max((len(in)+63)/64, 1)
	for i := range blocks {
		var block [64]byte
		n := copy(block[:], in[min(i*64, len(in)):])
		flags := uint32(0)
		if i == 0 {
			flags |= blake3ChunkStart
		}
		if i == blocks-1 {
			flags |= blake3ChunkEnd | blake3Root
		}
		cv = blake3Compress(cv, block, uint32(min(n, 64)), flags)
	}
	var out [32]byte
	for i, w := range cv {
		binary.LittleEndian.PutUint32(out[i*4:], w)
	}
	return out
}

// blake3Compress is BLAKE3's compression of one block under chaining value
// cv, at chunk counter 0, giving the next chaining value.
func blake3Compress(cv [8]uint32, block [64]byte, blockLen, flags uint32) [8]uint32 {
	var m [16]uint32
	for i := range m {
		m[i] = binary.LittleEndian.Uint32(block[i*4:])
	}
	s := [16]uint32{cv[0], cv[1], cv[2], cv[3], cv[4], cv[5], cv[6], cv[7],
		blake3IV[0], blake3IV[1], blake3IV[2], blake3IV[3], 0, 0, blockLen, flags}
	g := func(a, b, c, d int, x, y uint32) {
		s[a] += s[b] + x
		s[d] = bits.RotateLeft32(s[d]^s[a], -16)
		s[c] += s[d]
		s[b] = bits.RotateLeft32(s[b]^s[c], -12)
		s[a] += s[b] + y
		s[d] = bits.RotateLeft32(s[d]^s[a], -8)
		s[c] += s[d]
		s[b] = bits.RotateLeft32(s[b]^s[c], -7)
	}
	for range 7 {
		g(0, 4, 8, 12, m[0], m[1])
		g(1, 5, 9, 13, m[2], m[3])
		g(2, 6, 10, 14, m[4], m[5])
		g(3, 7, 11, 15, m[6], m[7])
		g(0, 5, 10, 15, m[8], m[9])
		g(1, 6, 11, 12, m[10], m[11])
		g(2, 7, 8, 13, m[12], m[13])
		g(3, 4, 9, 14, m[14], m[15])
		var p [16]uint32
		for i := range p {
			p[i] = m[blake3Perm[i]]
		}
		m = p
	}
	var next [8]uint32
	for i := range next {
		next[i] = s[i] ^ s[i+8]
	}
	return next
}
