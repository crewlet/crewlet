package types

import (
	"encoding/json"
	"testing"
)

// A GAP NO BUILD NAMES IS A VALUE, NOT A KIND, and still marks its figure
// short; no gap is neither valid nor gapped.
func TestOnlyTheGapsABuildNamesAreValid(t *testing.T) {
	t.Parallel()
	for _, g := range SpendGaps {
		if !g.Valid() || !g.Gapped() {
			t.Errorf("%q: Valid %v, Gapped %v; want both", g, g.Valid(), g.Gapped())
		}
	}
	if SpendGap("partial").Valid() || SpendGap("").Valid() {
		t.Error("a gap no build names, or none, is Valid")
	}
	if !SpendGap("partial").Gapped() || SpendGap("").Gapped() {
		t.Error("a newer build's gap reads whole, or no gap reads short")
	}
}

// A GAP'S REASON IS ONE OF CREWLET'S OWN PHRASES: every reason this build
// writes is in the closed set, once, and a reason off the wire it does not name
// is a value, never valid.
//
// Mutation: add a reason to the constants but not the set, and this goes red.
func TestEveryReasonABuildWritesIsItsOwnPhrase(t *testing.T) {
	t.Parallel()
	seen := map[SpendGapWhy]bool{}
	for _, w := range SpendGapWhys {
		if !w.Valid() || w == "" || seen[w] {
			t.Errorf("reason %q is empty, invalid or listed twice", w)
		}
		seen[w] = true
	}
	if SpendGapWhy("the harness said so").Valid() {
		t.Error("a reason no build names is valid")
	}
}

// A REASON OFF THE WIRE THAT NO BUILD NAMES IS A VALUE: a newer build's launch
// record decodes with its reason and gap kept as written, neither valid here,
// the figure still read as short, never an error or a panic.
//
// Mutation: refuse an unnamed reason in decoding, or drop it, and this goes red.
func TestAReasonOffTheWireOutsideTheSetIsAValue(t *testing.T) {
	t.Parallel()
	var got ExecutorCollected
	raw := `{"spend_gap":"partial","spend_gap_why":"a newer build's phrase"}`
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("a newer build's record does not decode: %v", err)
	}
	if got.SpendGapWhy != "a newer build's phrase" || got.SpendGapWhy.Valid() || !got.SpendGap.Gapped() {
		t.Errorf("decoded %q (valid %v), gap %q (gapped %v): want the phrase kept, not valid, and short",
			got.SpendGapWhy, got.SpendGapWhy.Valid(), got.SpendGap, got.SpendGap.Gapped())
	}
}
