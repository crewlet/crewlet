package browser_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/browser"
)

// A HAND-BACK'S RESULT IS A WORD OF ITS LIST, EACH SAID ITS OWN WAY: a person
// did what they took the browser for, or could not, and every word the list
// the dashboard offers names is attributed to them in words of its own; a
// word off the wire the list leaves out, a later build's or a near miss, is
// no result this build reads or says.
//
// Mutations, each red: read every non-empty word as valid; say both results
// alike; say a word this build does not know; list a word with no words of
// its own; leave a result off the list.
func TestAHandBacksResultIsAWordOfItsListEachSaidItsOwnWay(t *testing.T) {
	t.Parallel()
	results := browser.HandBackResults()
	for _, r := range []browser.HandBackResult{browser.HandBackDone, browser.HandBackCouldnt} {
		if !slices.Contains(results, r) {
			t.Errorf("result %q is missing from the results a person may hand back with, %q", r, results)
		}
	}
	said := map[string]browser.HandBackResult{}
	for _, r := range results {
		if other, twice := said[r.Said()]; !r.Valid() || r.Said() == "" || twice {
			t.Errorf("result %q reads as valid %v and is said %q, as %q is", r, r.Valid(), r.Said(), other)
		}
		said[r.Said()] = r
	}
	for _, r := range []browser.HandBackResult{"", "Done", "could_not", "partly"} {
		if r.Valid() || r.Said() != "" {
			t.Errorf("result %q reads as valid %v and is said %q, want neither", r, r.Valid(), r.Said())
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
