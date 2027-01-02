package pagecharset_test

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/pagecharset"
)

// A TEXT IS READ AS BROWSERS READ IT (Encoding Standard). What is no letter shows as one that is
// unknown, and takes no more signs with it than it does there: a quote that is lost ends no
// attribute, and the words behind it change their meaning.
//
// Mutation: read any set here as the library does by itself.
func TestATextIsReadAsBrowsersReadIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ set, text, want string }{
		{"utf-8", "gr\u00fcn\xff \xe2\x82", "gr\u00fcn\ufffd \ufffd"},
		{"utf-16le", "a\x00\xe5\x65\x00\xd8", "a\u65e5\ufffd"},
		{"utf-16be", "\x00a\x65\xe5", "a\u65e5"},
		{"koi8-r", "\xd0\xf2\xc9", "\u043f\u0420\u0438"},
		{"windows-1252", "\x80\x81\xe9", "\u20ac\u0081\u00e9"},
		{"windows-1253", "\x81\xaa", "\u0081\ufffd"}, // of which one is a control character, and one nothing
		{"euc-jp", "\xc6\xfc\xc6<", "\u65e5\ufffd<"},
		{"euc-kr", "\xc7\xd1\xc7<", "\ud55c\ufffd<"},

		{"shift_jis", "\x93\xfa\xb1\x80", "\u65e5\uff71\u0080"},
		{"shift_jis", "\x95\\\x81\"\xfd<\x81", "\u8868\ufffd\"\ufffd<\ufffd"},
		{"shift_jis", "\x81\xff\"", "\ufffd\""},
		{"big5", "\xa4\xa4\x81\"\x80\xff<", "\u4e2d\ufffd\"\ufffd\ufffd<"},
		{"gbk", "\xd6\xd0\x80\x81\"", "\u4e2d\u20ac\ufffd\""},
		{"gb18030", "\x81\x30\x81\x30<", "\u0080<"},
		{"gb18030", "\x81\x30<\x81\x30\x81<", "\ufffd0<\ufffd0\ufffd<"},
		{"gb18030", "\xff\x81\x30\x81", "\ufffd\ufffd"},

		{"iso-2022-jp", "a\x1b$BF|K\\\x1b(Bb", "a\u65e5\u672cb"},
		{"iso-2022-jp", "\x1b(J\\~a\x1b(B\\~\x1b(I1\x1b(B1", "\u00a5\u203ea\\~\uff711"},
		{"iso-2022-jp", "\x1b$(D<!--\x1b(B-->", "\ufffd$(D<!---->"},               // whose first escape browsers don't know
		{"iso-2022-jp", "\x1b$B\n!<\x1b(B-->", "\ufffd\u30fc-->"},                 // where a line end goes back to nothing
		{"iso-2022-jp", "\x1b$B!\x1b(B<!--", "\ufffd<!--"},                        // where half a letter takes no escape with it
		{"iso-2022-jp", "\x1b$B\x1b(B\xe9\x0e\x1b(", "\ufffd\ufffd\ufffd\ufffd("}, // and nothing between two escapes shows
	} {
		if got := pagecharset.Decode(c.set, []byte(c.text)); got != c.want {
			t.Errorf("%q in %s is read as %q, want %q", c.text, c.set, got, c.want)
		}
	}
}

// NO BYTE TAKES A SIGN OF THE MARKUP WITH IT, in any set but the two kinds in which one is half of a
// letter by what stands before it: iso-2022-jp behind an escape, and UTF-16.
//
// Mutation: take a pair that is no letter whole, as the library does in three sets.
func TestNoByteTakesASignOfTheMarkupWithIt(t *testing.T) {
	t.Parallel()
	for _, set := range []string{"utf-8", "windows-1252", "koi8-r", "x-user-defined", "big5", "euc-jp", "euc-kr", "gb18030", "gbk", "shift_jis", "iso-2022-jp"} {
		for first := utf8.RuneSelf; first <= 0xff; first++ {
			for _, sign := range "<>\"'&=;!-/ \n" {
				for _, text := range []string{string([]byte{byte(first)}), string([]byte{byte(first), 'A'}), string([]byte{byte(first), 0x81}), string([]byte{byte(first), '0'})} {
					got := pagecharset.Decode(set, []byte(text+string(sign)))
					if !utf8.ValidString(got) || !strings.HasSuffix(got, string(sign)) {
						t.Errorf("%q in %s is read as %q, without its last sign", text+string(sign), set, got)
					}
				}
			}
		}
	}
}
