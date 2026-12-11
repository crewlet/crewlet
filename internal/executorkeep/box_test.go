package executorkeep

import "testing"

// A BOX'S OUTCOME AND LOSS OFF THE WIRE ARE VALUES, never a panic: every one
// this build names is valid, a newer build's or a typo is not, and no two share
// a word, since a metric counts them by it. Mutation: leave a constant out of
// its list, and this goes red.
func TestEveryBoxOutcomeAndLossThisBuildNamesIsValid(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for _, o := range []BoxOutcome{BoxInPlace, BoxRecreated, BoxRestored, BoxFresh} {
		if !o.Valid() || seen[string(o)] {
			t.Errorf("outcome %q: valid %v, said before %v", o, o.Valid(), seen[string(o)])
		}
		seen[string(o)] = true
	}
	seen = map[string]bool{}
	for _, l := range []BoxLoss{BoxUnkept, BoxTaken, BoxElsewhere, BoxGone, BoxUnknownHost, BoxMismatch, BoxEvicted,
		BoxAged, BoxFailed, BoxNodeGone, BoxArchiveSlow, BoxArchiveMissing, BoxTooLarge, BoxOverBudget, BoxArchiveOff} {
		if !l.Valid() || seen[string(l)] {
			t.Errorf("loss %q: valid %v, said before %v", l, l.Valid(), seen[string(l)])
		}
		seen[string(l)] = true
	}
	if BoxOutcome("archived").Valid() || BoxLoss("").Valid() || BoxLoss("moved").Valid() {
		t.Error("a value this build does not name is valid")
	}
}
