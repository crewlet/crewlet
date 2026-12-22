package sandbox

import (
	"strings"
	"testing"
)

// WHAT A FAILED SCAN SAID IS LOGGED WITHOUT WHAT THE BOX WAS HANDED, at any
// place in it: a value of several lines by each, one that opens with another
// whole, one as a JSON encoder writes it, and one the cut would have gone through leaves no opening.
//
// Mutations, each red: cut before replacing; replace the shortest first; replace
// a value as a whole alone.
func TestAFailedScansWordsHoldNoHandedValue(t *testing.T) {
	t.Parallel()
	const short, long = "a-handed-value", "a-handed-value-and-more"
	values := []string{short, long, "a/slashed&value", "the first line\nthe second line"}
	for name, tc := range map[string]struct{ said, want string }{
		"one that opens with another": {"home/" + long + "/x", "home/[REDACTED:handed value]/x"},
		"a line of one":               {"home/the second line/x", "home/[REDACTED:handed value]/x"},
		"one in a JSON document":      {`{"at":"a\/slashed\u0026value"}`, `{"at":"[REDACTED:handed value]"}`},
		"none":                        {"home/x could not be removed", "home/x could not be removed"},
	} {
		if got := withoutValues(tc.said, values); got != tc.want {
			t.Errorf("%s: %q reads %q, want %q", name, tc.said, got, tc.want)
		}
	}
	for at := keepSaidBytes - len(long); at <= keepSaidBytes; at++ {
		got := withoutValues(strings.Repeat("x", at)+long+strings.Repeat("y", keepSaidBytes), values)
		if len(got) > keepSaidBytes || strings.Contains(got, "a-") {
			t.Errorf("a value at byte %d leaves %q", at, got[max(0, len(got)-40):])
		}
	}
}
