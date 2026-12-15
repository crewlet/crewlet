package executor

import (
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// QWEN CODE'S PROJECT MEMORY IS KEYED BY THE BOX'S PATH: 0.28.4 keeps it in
// `<base>/projects/<key>/memory/`, the key `sanitizeCwd` of its project root,
// each UTF-16 unit but an ASCII letter or digit made a hyphen, none dropped
// and no cut (read: paths.ts; measured: testdata/qwen/0.28.4/key/measured.txt,
// every line of which [qwenProjectKey] reproduces). The run pins the root to
// its working directory and the base to [Paths.QwenMemoryDir], so a `.git`
// above the workspace never moves the key and the memory holds nothing but
// memory ([QwenCode.Pins]). The set holds the directory as [memoryKeyToken].

// qwenKeyMax is the longest key Qwen 0.28.4 makes a directory of: a name of
// 256 bytes fails the session whole with ENAMETOOLONG once memory is on
// (measured, s0-qwen16), the filesystem's NAME_MAX. A box whose key passes it
// runs with its memory off ([qwenMemoryFits]).
const qwenKeyMax = 255

// qwenMemoryDir is the run's managed memory under the box's home
// ([Paths.QwenMemoryDir]).
const qwenMemoryDir = ".qwen-memory"

// qwenMemoryFits reports whether Qwen 0.28.4 can make a directory of the key
// of realpath, the box's workspace: one byte for each of its UTF-16 units,
// whatever their class, so no unmeasured character turns a box's memory off.
// A box it does not fit runs with memory off rather than failing whole
// (measured, s0-qwen16: memory off, the session ran); its project scope is
// left out of the take as unkeyed, as [qwenProjectKey] names it none.
func qwenMemoryFits(realpath string) bool {
	return len(utf16.Encode([]rune(realpath))) <= qwenKeyMax
}

// The classes of character the key's measurement covers, each with a measured
// example in testdata/qwen/0.28.4/key/measured.txt.
const (
	qwenKeyKept     = "kept"     // an ASCII letter or digit
	qwenKeyASCII    = "ascii"    // ASCII punctuation, the space and the tab: one hyphen
	qwenKeyTwoByte  = "two-byte" // one UTF-16 unit: one hyphen
	qwenKeyFourByte = "four-byte"
)

// qwenKeyClasses are the classes [qwenKeyClass] names.
var qwenKeyClasses = []string{qwenKeyKept, qwenKeyASCII, qwenKeyTwoByte, qwenKeyFourByte}

// qwenKeyClass is r's class, "" for one no measurement covers: an ASCII
// control character but the tab, and a character of three UTF-8 bytes.
func qwenKeyClass(r rune) string {
	switch {
	case 'a' <= r && r <= 'z', 'A' <= r && r <= 'Z', '0' <= r && r <= '9':
		return qwenKeyKept
	case r == '\t', ' ' <= r && r <= '~':
		return qwenKeyASCII
	case r < 0x80:
		return ""
	case r < 0x800:
		return qwenKeyTwoByte
	case r < 0x10000:
		return ""
	}
	return qwenKeyFourByte
}

// qwenProjectKey is the directory Qwen 0.28.4 keeps a working directory's
// project memory in, for its realpath, and false where the path is not
// absolute UTF-8, holds a character of no class [qwenKeyClass] names, or
// keys past [qwenKeyMax]: a guessed key restores the seat's memory where
// Qwen never reads it, and a long one ends the session.
func qwenProjectKey(realpath string) (string, bool) {
	if !strings.HasPrefix(realpath, "/") || !utf8.ValidString(realpath) {
		return "", false
	}
	var key strings.Builder
	for _, r := range realpath {
		switch qwenKeyClass(r) {
		case qwenKeyKept:
			key.WriteRune(r)
		case qwenKeyASCII, qwenKeyTwoByte:
			key.WriteByte('-')
		case qwenKeyFourByte:
			key.WriteString("--") // a surrogate pair, two UTF-16 units
		default:
			return "", false
		}
	}
	return key.String(), key.Len() <= qwenKeyMax
}
