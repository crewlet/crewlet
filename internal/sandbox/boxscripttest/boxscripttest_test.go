package boxscripttest

import (
	"slices"
	"testing"
)

// A NUMBER OFF A COMMAND IS UNHELD UNTIL A TEST OF ITS DIGITS HOLDS IT, and a
// number the engine wrote, a length or the engine's own count is held.
//
// Mutation: hold every variable, or none, and a case goes the other way.
func TestANumberIsHeldOnlyWhereItsDigitsAreTested(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		script string
		held   bool
	}{
		{`n=$(wc -l < f); [ "$n" -gt 5 ]`, false},
		{`n=$(wc -l < f); [ ${#n} -le 9 ] && [ "$n" -gt 5 ]`, true},
		{`i=0; while [ "$i" -lt 20 ]; do i=$((i+1)); done`, true},
		{`[ 3000000000 -gt 5 ]`, false},
		{`echo $((a * 2))`, false},
		{`f() { [ "$1" -lt 7 ]; }; f "$(date +%s)"`, false},
		{`f() { [ ${#1} -le 9 ] && [ "$1" -lt 7 ]; }; f "$(date +%s)"`, true},
	} {
		if got := Unheld(tc.script); (len(got) == 0) != tc.held {
			t.Errorf("%s: unheld %q, want held %v", tc.script, got, tc.held)
		}
	}
	if got := InShell(`sh -c 'echo '\''a'\'''`); got != `echo 'a'` {
		t.Errorf("InShell = %q", got)
	}
	if got := Unheld(`[ "$x" -gt 1 ]`); !slices.ContainsFunc(got, func(s string) bool { return len(s) > 0 }) {
		t.Error("an unset variable compared is held")
	}
}
