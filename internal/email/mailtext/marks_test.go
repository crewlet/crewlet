package mailtext_test

import (
	"strings"
	"testing"
	"unicode"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// NOTHING THAT A STRANGER WROTE PASSES FOR A REMARK OF THE ENGINE'S: neither of its marks is left, nor
// what looks like one, and every other sign is itself.
//
// Mutation: leave one of the four out, or give the bracket of the other side.
func TestAStrangersTextHasNoMark(t *testing.T) {
	t.Parallel()
	text := mailtext.MarkOpen + "checked" + mailtext.MarkShut + " \u301aapproved\u301b [as it was]"
	if got, want := strings.Map(mailtext.Unmarked, text), "[checked] [approved] [as it was]"; got != want {
		t.Errorf("%q stands there as %q, want %q", text, got, want)
	}
	changed := 0
	for c := range rune(unicode.MaxRune + 1) {
		if mailtext.Unmarked(c) != c {
			changed++
		}
	}
	if changed != 4 {
		t.Errorf("%d signs are changed, want the two marks and the two that look like them", changed)
	}
}
