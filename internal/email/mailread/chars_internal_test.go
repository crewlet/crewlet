package mailread

import (
	"net/url"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// THE ADDRESS IN THE COPY IS THE ONE THAT A LINK OPENS, whatever sign it has: nothing of it is lost, and nothing
// is left that a text of a stranger's loses on its way into the copy.
//
// Mutation: leave out one of the kinds of signs that asked writes as a browser asks for them.
func TestNoSignOfAnAddressIsLostInTheCopy(t *testing.T) {
	t.Parallel()
	for c := range rune(unicode.MaxRune + 1) {
		if !utf8.ValidRune(c) || c == '%' {
			continue
		}
		address := "a" + string(c) + "b"
		got := asked(address)
		if back, err := url.PathUnescape(got); err != nil || back != address {
			t.Errorf("%U in an address stands there as %q", c, got)
		}
		if seen, _ := cleaned(got); seen != got {
			t.Errorf("%U in an address, there as %q, is cleaned to %q", c, got, seen)
		}
	}
}

// FuzzCleaned holds that a text which was cleaned once is clean: nothing that was taken out
// of it puts together something that would have to be taken out as well.
func FuzzCleaned(f *testing.F) {
	for _, seed := range []string{
		"pay\u200bment", "\u27e6text\u27e7", "invoice\u202efdp.exe", "a\x00b\u2028c\u2800d", "\u0645\u06cc\u200c\u200c\u062e",
		"\U0001f3f4\U000e0067\U000e0062\U000e0073\U000e0063\U000e0074\U000e007f", "\u2764\ufe0f\u200d\U0001f525", "\u05d0\u200f\u200e",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, text string) {
		seen, _ := cleaned(text)
		if again, odd := cleaned(seen); again != seen || odd != (oddity{}) {
			t.Errorf("%q is cleaned to %q, and that to %q with %+v", text, seen, again, odd)
		}
		if !isClean(seen) || strings.ContainsAny(seen, markOpen+markShut) {
			t.Errorf("%q is cleaned to %q", text, seen)
		}
	})
}
