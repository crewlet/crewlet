package boxscripttest

import (
	"slices"
	"testing"
)

// A NUMBER OFF A COMMAND IS UNHELD UNTIL A TEST OF ITS DIGITS HOLDS IT, and a
// number the engine wrote, a length or the engine's own count is held.
//
// Mutations, each red: hold every variable, or none; read a variable's first
// value, or a function's first call, alone.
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
		// The value no digit test holds is not the first one the script names.
		{`n=1; n=$(wc -l < f); m=$n; [ "$m" -gt 5 ]`, false},
		{`a=1; b=$a; c=$a; c=$b; b=$(wc -l < f); [ $((a + c)) -gt 5 ]`, false},
		{`for n in 1 2 $(wc -l < f); do [ "$n" -gt 5 ]; done`, false},
		{`n=1; read -r m n < f; [ 1 -gt 0 ] && [ "$n" -gt 5 ]`, false},
		{`n=1; read n < f; [ "$n" -gt 5 ]`, false},
		{`n=1; echo "it is read-only at n of them"; [ "$n" -gt 5 ]`, true},
		{`f() { [ "$1" -lt 7 ]; }; f 1; f 2; f "$(date +%s)"`, false},
	} {
		if got := Unheld(tc.script); (len(got) == 0) != tc.held {
			t.Errorf("%s: unheld %q, want held %v", tc.script, got, tc.held)
		}
	}
	if got := Unheld(`[ "$x" -gt 1 ]`); !slices.ContainsFunc(got, func(s string) bool { return len(s) > 0 }) {
		t.Error("an unset variable compared is held")
	}
}
