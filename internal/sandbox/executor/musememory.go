package executor

import (
	"fmt"
	"hash/fnv"
	"strings"
	"unicode/utf8"
)

// MUSE CODE'S PROJECT MEMORY IS KEYED BY THE BOX'S PATH: 1.4.25 keeps its
// personal_project scope in `~/.local/share/muse/memory/projects/<key>/`, the
// key the realpath of its working directory with each character but an ASCII
// letter, digit or hyphen made a hyphen, the leading one dropped, cut to its
// first [museKeySlugMax], then a hyphen and the FNV-1a 64 of the whole
// realpath's UTF-8 bytes in 16 hex digits
// (measured: testdata/muse/1.4.25/key/measured.txt, every line of which
// [museProjectKey] reproduces). The set holds that directory as
// [memoryKeyToken], so a seat's memory follows it into a box of another home.

// museKeySlugMax is where Muse 1.4.25 cuts a key's slug, a hyphen it ends on
// kept (measured: slugs of 95 to 1,499 characters).
const museKeySlugMax = 96

// museMemoryDir is Muse's memory under the box's home.
const museMemoryDir = ".local/share/muse/memory"

// museProjectKey is the directory Muse 1.4.25 keeps a working directory's
// personal_project memory in, for its realpath, and false where the path holds
// a character of no class [museKeyClass] names, is not UTF-8, or does not
// start as every measured one did, a letter or digit after the `/` (whether
// Muse drops one leading hyphen or a run is not measured): the rule is
// measured for those alone, and a guessed key would restore the seat's memory
// where Muse never reads it.
func museProjectKey(realpath string) (string, bool) {
	if len(realpath) < 2 || realpath[0] != '/' || !museKeyLeads(realpath[1]) || !utf8.ValidString(realpath) {
		return "", false
	}
	var slug strings.Builder
	for _, r := range realpath[1:] {
		switch museKeyClass(r) {
		case museKeyKept:
			slug.WriteRune(r)
		case "":
			return "", false
		default:
			slug.WriteByte('-')
		}
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(realpath))
	return fmt.Sprintf("%.*s-%016x", museKeySlugMax, slug.String(), h.Sum64()), true
}

// The classes of character the key's measurement covers, each with a measured
// example in testdata/muse/1.4.25/key/measured.txt
// (TestMusesProjectKeyIsTheMeasuredOne holds each to one).
const (
	museKeyKept     = "kept"     // an ASCII letter, digit or hyphen
	museKeyASCII    = "ascii"    // ASCII punctuation, the space and the tab
	museKeyTwoByte  = "two-byte" // a character of two UTF-8 bytes, three, four
	museKeyThree    = "three-byte"
	museKeyFourByte = "four-byte"
)

// museKeyClasses are the classes [museKeyClass] names.
var museKeyClasses = []string{museKeyKept, museKeyASCII, museKeyTwoByte, museKeyThree, museKeyFourByte}

// museKeyClass is r's class, "" for one no measurement covers: an ASCII
// control character but the tab. A path that is not UTF-8 is refused whole.
func museKeyClass(r rune) string {
	switch {
	case 'a' <= r && r <= 'z', 'A' <= r && r <= 'Z', '0' <= r && r <= '9', r == '-':
		return museKeyKept
	case r == '\t', ' ' <= r && r <= '~':
		return museKeyASCII
	case r < 0x80:
		return ""
	case r < 0x800:
		return museKeyTwoByte
	case r < 0x10000:
		return museKeyThree
	}
	return museKeyFourByte
}

// museKeyLeads reports a byte every measured path held after its leading `/`.
func museKeyLeads(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9'
}
