package types

import "testing"

// A SUB-AGENT GAP IS ONE OF ITS SET OR NONE: each kind this build writes is
// valid and marks a gap, the zero value is neither, and a kind a newer build
// writes still marks its run's answer short.
//
// Mutation: count the zero value valid or gapped, or a newer kind as no gap.
func TestASubagentGapIsOneOfItsSetOrNone(t *testing.T) {
	t.Parallel()
	for _, g := range SubagentGaps {
		if !g.Valid() || !g.Gapped() {
			t.Errorf("%q: valid %v, gapped %v", g, g.Valid(), g.Gapped())
		}
	}
	if none := SubagentGap(""); none.Valid() || none.Gapped() {
		t.Error("the zero value reads as a gap")
	}
	if newer := SubagentGap("lost"); newer.Valid() || !newer.Gapped() {
		t.Error("a newer build's kind reads as no gap")
	}
}
