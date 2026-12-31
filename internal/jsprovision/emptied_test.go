package jsprovision

import (
	"math"
	"testing"
)

// A STREAM SAYS THE FURTHEST THAT IT WAS EMPTIED TO, whichever request arrives last, and one that says nothing readable wasn't emptied: who goes by
// it throws away what it has of those messages.
//
// Mutation: write what is asked last; or take what can't be read for a message.
func TestAStreamSaysHowFarItWasEmptied(t *testing.T) {
	t.Parallel()
	metadata := map[string]string{RefillCopies: "3"}
	if got := Emptied(metadata); got != 0 {
		t.Errorf("a stream that nobody emptied says %d", got)
	}
	for _, step := range []struct{ through, want uint64 }{{7, 7}, {5, 7}, {9, 9}, {math.MaxUint64, math.MaxUint64}} {
		if MarkEmptied(metadata, step.through); Emptied(metadata) != step.want {
			t.Errorf("emptied through %d it says %d, want %d", step.through, Emptied(metadata), step.want)
		}
	}
	if metadata[RefillCopies] != "3" {
		t.Errorf("what else it says is %v", metadata)
	}
	for _, said := range []string{"", "-1", "seven", "18446744073709551616"} {
		if got := Emptied(map[string]string{EmptiedThrough: said}); got != 0 {
			t.Errorf("%q is read as %d, want 0", said, got)
		}
	}
}
