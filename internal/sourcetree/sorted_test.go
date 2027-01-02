package sourcetree

import (
	"slices"
	"testing"
)

// A MISPLACED ENTRY IS NAMED, AND NO OTHER: each case is one mistake somebody
// makes as they add to a sorted list, and the answer names the entry to move
// and where to. Mutation: compare neighbours alone, and the entry put too
// early is no longer the one named.
func TestMisplacedNamesTheEntryToMove(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		entries, want []string
	}{
		"an empty list":    {nil, nil},
		"in order":         {[]string{"a", "b", "c"}, nil},
		"put too early":    {[]string{"a", "z", "b", "c", "d"}, []string{`"z" is out of order: it belongs after "d"`}},
		"put too late":     {[]string{"b", "c", "d", "a"}, []string{`"a" is out of order: it belongs first`}},
		"two in two spots": {[]string{"d", "b", "c", "e", "a"}, []string{`"d" is out of order: it belongs after "c"`, `"a" is out of order: it belongs first`}},
		"named twice":      {[]string{"a", "b", "b", "c"}, []string{`"b" is named twice`}},
		// The one that stays has its place said, or the list is wrong again
		// once the other is gone.
		"named twice, both too late": {[]string{"a", "c", "b", "b"}, []string{`"b" is out of order: it belongs after "a"`, `"b" is named twice`}},
		// Byte order, not a dictionary's: `-` and `/` stand before letters.
		"a name and what is beneath it": {[]string{"ab", "ab-c", "ab/c", "abc"}, nil},
	} {
		if got := Misplaced(tc.entries); !slices.Equal(got, tc.want) {
			t.Errorf("%s: Misplaced(%q) = %q, want %q", name, tc.entries, got, tc.want)
		}
	}
}
