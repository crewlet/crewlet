package redact

import (
	"strings"
	"testing"
)

// THE GROWTH BOUND IS THE MOST ANY RULE MAKES OF THE TEXT IT READS: over the
// rule and marker tables, the shortest text each rule's pattern reads (a
// keyed rule's with the shortest value it takes, a key's block its two armour
// lines) is no longer than [shortestMatch] says, and what [Secrets] makes of
// it grows by at most [GrowthBound]'s num/den; and the bound is reached, by
// the rule whose marker is longest over its shortest match, so it is no
// looser than the tables make it.
//
// Mutation: count a keyed rule's value as its marker's length, or leave out
// of the bound the rule that reaches it, and a case goes red. A key's block
// is below the bound today, so its case, not the bound's reach, holds it.
func TestTheGrowthBoundIsTheMostAnyRuleMakesOfWhatItReads(t *testing.T) {
	t.Parallel()
	num, den := GrowthBound()
	if num < den || den < 1 {
		t.Fatalf("the growth bound %d/%d is below one", num, den)
	}
	reached, read := false, 0
	check := func(what, text string) {
		t.Helper()
		got := Secrets(text)
		if got == text {
			return
		}
		read++
		if len(got)*den > num*len(text) {
			t.Errorf("%s: %q becomes %q, %d bytes of %d, past %d/%d", what, text, got, len(got), len(text),
				num, den)
		}
		if len(got)*den == num*len(text) {
			reached = true
		}
	}
	for _, r := range rules() {
		short := shortestOfRule(t, r.pattern)
		if len(short) != shortestMatch(r.pattern) {
			t.Errorf("%s: its shortest text %q is %d bytes, and shortestMatch says %d", r.with, short, len(short),
				shortestMatch(r.pattern))
		}
		switch {
		case r.value == nil:
			check(r.with, short)
		case r.valueIn != nil:
			check(r.with, short+strings.Repeat("aB3/", awsSecretMin/4))
		default:
			check(r.with, short+"x")
		}
	}
	check(keyMarker, shortestOfRule(t, keyBegin())+"\n"+shortestOfRule(t, keyEnd()))
	if read < len(rules())/2 {
		t.Errorf("the premise: only %d of %d rules' shortest texts are redacted", read, len(rules()))
	}
	if !reached {
		t.Errorf("no rule's shortest text grows by %d/%d, so the bound is looser than the tables make it", num, den)
	}
}
