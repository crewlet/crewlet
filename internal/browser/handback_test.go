package browser_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/browser"
)

// A HAND-BACK'S RESULT IS ONE OF TWO WORDS: a person did what they took the
// browser for, or could not, and a word off the wire that is neither, a later
// build's or a near miss, is no result this build tells the model.
//
// Mutation: read every non-empty word as valid, and a later build's result
// reaches the model in words this build never wrote.
func TestAHandBacksResultIsOneOfTwoWords(t *testing.T) {
	t.Parallel()
	for _, r := range []browser.HandBackResult{browser.HandBackDone, browser.HandBackCouldnt} {
		if !r.Valid() {
			t.Errorf("result %q reads as unknown", r)
		}
	}
	for _, r := range []browser.HandBackResult{"", "Done", "could_not", "partly"} {
		if r.Valid() {
			t.Errorf("result %q reads as valid", r)
		}
	}
}

// A NOTE KEEPS ITS LINES AND IS BOUNDED IN CHARACTERS: every control but the
// line feed is stripped, a CRLF line end kept as LF, and the bound counts the
// characters left, not their bytes or the controls stripped, so the longest
// note a person may write in any script is taken whole and one past it is
// refused.
//
// Mutations, each red: strip the line feed too; count bytes; count before
// stripping.
func TestANoteKeepsItsLinesAndIsBoundedInCharacters(t *testing.T) {
	t.Parallel()
	widest := strings.Repeat("\U0001F600", browser.MaxNoteChars)
	for _, c := range []struct {
		name, raw, want string
		ok              bool
	}{
		{"lines kept, CRLF as LF", "done\r\nnext: the form\n", "done\nnext: the form\n", true},
		{"a tab, a C1 control and a NUL stripped", "a\tb\u0085c\x00d", "abcd", true},
		{"the widest note whole", widest, widest, true},
		{"one past the bound refused", widest + "x", widest + "x", false},
		{"controls past the bound do not count", widest + "\x07\x07", widest, true},
	} {
		note, ok := browser.NoteOf(c.raw)
		if note != c.want || ok != c.ok {
			t.Errorf("%s: NoteOf answered %q (%d bytes), %v; want %q, %v", c.name, note, len(note), ok, c.want,
				c.ok)
		}
	}
}
