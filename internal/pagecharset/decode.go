package pagecharset

import (
	"bytes"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/htmlindex"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/traditionalchinese"
)

// unknown is what stands for a letter that could not be read.
const unknown = string(utf8.RuneError)

// Decode is text in a character set that [Known] gives, in UTF-8, as browsers read it (Encoding
// Standard). It is always valid, and holds a replacement character for whatever stands for no
// letter. The library has the letters of every set, but not in every one does it agree on how many
// bytes are a letter, and those are taken apart here.
func Decode(set string, text []byte) string {
	switch set {
	case "iso-2022-jp":
		return iso2022JP(text)
	case "shift_jis":
		return inPairs(text, japanese.ShiftJIS, sizeInShiftJIS)
	case "big5":
		return inPairs(text, traditionalchinese.Big5, sizeInBig5)
	case "gbk", "gb18030": // which browsers read alike
		return inPairs(text, simplifiedchinese.GB18030, sizeInGB18030)
	}
	known, err := htmlindex.Get(set)
	if err != nil || set == "utf-8" {
		return strings.ToValidUTF8(string(text), unknown)
	}
	bytes, err := known.NewDecoder().Bytes(text)
	read := strings.ToValidUTF8(string(bytes), unknown)
	switch {
	case err != nil, set == "euc-jp", set == "euc-kr", set == "utf-16be", set == "utf-16le":
		return read
	}
	// In the sets of one byte a letter, one below 0xA0 that is none is the control character of its
	// number, which nobody sees. The library calls it unknown, and that would stand in the word.
	at := -1
	return strings.Map(func(c rune) rune {
		if at++; c == utf8.RuneError && text[at] < 0xa0 {
			return rune(text[at])
		}
		return c
	}, read)
}

// inPairs reads a set in which a letter beyond ASCII takes one byte, two or four. size says how many
// belong together at the start of a text that begins with no sign of ASCII, and whether they do even
// where they are no letter. The library takes a pair that is none whole, and so do browsers only
// where its second byte is not ASCII: a quote, a backslash or a } there stands for itself.
func inPairs(text []byte, set encoding.Encoding, size func(text []byte) (bytes int, whole bool)) string {
	library := set.NewDecoder()
	letter := make([]byte, 4*utf8.UTFMax)
	var out strings.Builder
	out.Grow(len(text))
	for len(text) > 0 {
		if text[0] < utf8.RuneSelf {
			out.WriteByte(text[0])
			text = text[1:]
			continue
		}
		taken, whole := size(text)
		written, _, _ := library.Transform(letter, text[:taken], true)
		if bytes.HasPrefix(letter[:written], []byte(unknown)) {
			if written = len(unknown); !whole {
				taken = 1
			}
		}
		out.Write(letter[:written])
		text = text[taken:]
	}
	return out.String()
}

func sizeInShiftJIS(text []byte) (bytes int, whole bool) {
	lead := text[0]
	if len(text) == 1 || lead == 0x80 || 0xa0 <= lead && lead <= 0xdf || lead > 0xfc {
		return 1, true
	}
	isPrivate := 0xf0 <= lead && lead <= 0xf9 && text[1] >= 0x40 && text[1] != 0x7f
	return 2, isPrivate || text[1] >= utf8.RuneSelf
}

func sizeInBig5(text []byte) (bytes int, whole bool) {
	if len(text) == 1 || text[0] == 0x80 || text[0] == 0xff {
		return 1, true
	}
	return 2, text[1] >= utf8.RuneSelf
}

// sizeInGB18030 is that of the one set with letters of four bytes: every second one of those is a
// digit. Each of its pairs is a letter, be it one of private use.
func sizeInGB18030(text []byte) (bytes int, whole bool) {
	isLead := func(at int) bool { return at < len(text) && 0x81 <= text[at] && text[at] <= 0xfe }
	isDigit := func(at int) bool { return at < len(text) && '0' <= text[at] && text[at] <= '9' }
	switch {
	case !isLead(0) || len(text) == 1:
		return 1, true
	case !isDigit(1):
		return 2, text[1] >= 0x40 && text[1] != 0x7f
	case isLead(2) && isDigit(3):
		return 4, true
	case len(text) == 2, len(text) == 3 && isLead(2): // cut off in the letter
		return len(text), true
	}
	return 1, true
}

// alphabet is one that iso-2022-jp goes over to.
type alphabet int

const (
	ascii alphabet = iota
	roman
	katakana
	kanji
)

// escapes are the signs by which it does, each behind an ESC.
var escapes = map[string]alphabet{"(B": ascii, "(J": roman, "(I": katakana, "$@": kanji, "$B": kanji}

// iso2022JP reads the one set in which the signs of ASCII can be letters of another alphabet
// (Encoding Standard, section 12.2.1). The library knows more escapes than browsers do, and lets
// some of them pass where a browser shows that it could not read them.
func iso2022JP(text []byte) string {
	library := japanese.EUCJP.NewDecoder() // which has the same letters, in the upper half of each byte
	letter := make([]byte, utf8.UTFMax)
	var out strings.Builder
	in := ascii
	for escaped := false; len(text) > 0; { // whether nothing stands behind the last escape yet
		c := text[0]
		if c == 0x1b {
			next, ok := escapes[string(text[1:min(3, len(text))])]
			if !ok || escaped {
				out.WriteString(unknown)
			}
			if escaped = ok; ok {
				in, text = next, text[3:]
			} else {
				text = text[1:]
			}
			continue
		}
		escaped = false
		text = text[1:]
		switch {
		case in == kanji && 0x21 <= c && c <= 0x7e:
			if len(text) == 0 || text[0] == 0x1b {
				out.WriteString(unknown)
				continue
			}
			written := 0
			if 0x21 <= text[0] && text[0] <= 0x7e {
				written, _, _ = library.Transform(letter, []byte{c | 0x80, text[0] | 0x80}, true)
			}
			if text = text[1:]; written == 0 {
				written = copy(letter, unknown)
			}
			out.Write(letter[:written])
		case in == katakana && 0x21 <= c && c <= 0x5f:
			out.WriteRune('\uff61' + rune(c-0x21))
		case in >= katakana, c >= utf8.RuneSelf, c == 0x0e, c == 0x0f:
			out.WriteString(unknown)
		case in == roman && c == '\\':
			out.WriteRune('\u00a5')
		case in == roman && c == '~':
			out.WriteRune('\u203e')
		default:
			out.WriteByte(c)
		}
	}
	return out.String()
}
