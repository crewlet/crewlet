package artifacts

import (
	"strings"
	"testing"
)

// EACH WAY A RUNTIME IS MISSING IS ANSWERED WITH ITS OWN REMEDY. An engine built
// without its runtime is told so whatever contract the page names, since a
// release carries them all; only one that holds its own is an older node, and
// telling it to install a release would tell an operator to do what they did.
func TestAMissingRuntimeNamesTheRemedyThatHelps(t *testing.T) {
	t.Parallel()
	const build, upgrade, gone, unreadable = "built without the page runtime",
		"upgrades this node", "does not carry it", "is no page runtime contract"
	for _, tc := range []struct {
		contract string
		holdsOwn bool
		want     string
	}{
		{RuntimeContract, false, build},
		{"0.9.0", false, build},
		{"999.0.0", false, build},
		{"999.0.0", true, upgrade},
		{"999.10.0", true, upgrade},
		{"0.9.0", true, gone},
		{"", true, unreadable},
		{"latest", false, unreadable},
		{`1.0.0"><script>`, true, unreadable},
	} {
		said := RuntimeMissing(tc.contract, tc.holdsOwn)
		for _, answer := range []string{build, upgrade, gone, unreadable} {
			if strings.Contains(said, answer) != (answer == tc.want) {
				t.Errorf("contract %q, own held %v: %q, want the answer that says %q",
					tc.contract, tc.holdsOwn, said, tc.want)
			}
		}
	}
}

// AN EXACT VERSION IS THREE NUMBERS, each spelled one way, and compares by them:
// 1.10.0 is newer than 1.9.0.
func TestAReleaseIsThreeNumbers(t *testing.T) {
	t.Parallel()
	if got, ok := ParseRelease("1.10.0"); !ok || got != [3]int{1, 10, 0} {
		t.Errorf("1.10.0 read as %v, %v", got, ok)
	}
	for _, bad := range []string{"", "1", "1.0", "1.0.0.0", "01.0.0", "1.-1.0", "+1.0.0", "1.0.x", " 1.0.0",
		"v1.0.0", "1.0.99999999999999999999"} {
		if got, ok := ParseRelease(bad); ok || got != [3]int{} {
			t.Errorf("%q read as the release %v", bad, got)
		}
	}
}
