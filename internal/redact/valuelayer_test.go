package redact_test

import (
	"math/rand/v2"
	"testing"

	"github.com/crewlet/crewlet/internal/redact"
)

// A VALUE IS WRITTEN APART AT ITS STRING'S BREAKS ALONE: a marker for each
// piece between the escaped breaks of the layer of the nearer of the quote and
// the break before the key ([redact.Secrets]), each break's spelling outside
// the markers; a deeper break is the value's text, and a key in no string has
// its value written whole. The whole text, a stream torn at every byte or at
// random, a live view and a second pass all write the same.
//
// Mutation: write a value apart at the last backslash and `n` of any break,
// at one layer whatever the key's string or at layer 1 in no string, or open a
// string only at a quote of its breaks' layer ([stringOpening]), and a row
// writes a backslash under a marker, a deeper break as a line's, or a run's
// line as the key's.
func TestAValueIsWrittenApartAtItsStringsBreaksAlone(t *testing.T) {
	t.Parallel()
	m := "[REDACTED:password]"
	r := rand.New(rand.NewPCG(2546, 11))
	for _, c := range []struct{ name, text, want string }{
		{"logged once", `{"log":"password: abc1\nuser: bob\n"}` + "\n", `{"log":"password: ` + m + `\n` + m + ` bob\n"}` + "\n"},
		{"logged twice", `{"log":"{\"log\":\"password: abc1\\nuser: bob\\n\"}"}` + "\n", `{"log":"{\"log\":\"password: ` + m + `\\n` + m + ` bob\\n\"}"}` + "\n"},
		{"logged three times", `{"log":"{\"log\":\"{\\\"log\\\":\\\"password: abc1\\\\nuser: bob\\\\n\\\"}\"}"}` + "\n", `{"log":"{\"log\":\"{\\\"log\\\":\\\"password: ` + m + `\\\\n` + m + ` bob\\\\n\\\"}\"}"}` + "\n"},
		{"a break that ends the value, logged twice", `{"log":"{\"log\":\"password: abc1\\n\"}"}` + "\n", `{"log":"{\"log\":\"password: ` + m + `\\n\"}"}` + "\n"},
		{"a carriage return's break, logged twice", `{"log":"{\"log\":\"password: abc1\\r\\nuser: bob\\r\\n\"}"}` + "\n", `{"log":"{\"log\":\"password: ` + m + `\\r\\n` + m + ` bob\\r\\n\"}"}` + "\n"},
		{"a deeper break in the value", `{"log":"x\npassword: abc1\\ndef2\nuser: bob\n"}` + "\n", `{"log":"x\npassword: ` + m + `\n` + m + ` bob\n"}` + "\n"},
		{"a deeper break in the value, logged twice", `{"log":"{\"log\":\"x\\npassword: abc1\\\\ndef2\\nuser: bob\\n\"}"}` + "\n", `{"log":"{\"log\":\"x\\npassword: ` + m + `\\n` + m + ` bob\\n\"}"}` + "\n"},
		{"a deeper break ending the value", `{"log":"password: abc1\\ndef2\n"}` + "\n", `{"log":"password: ` + m + `\n"}` + "\n"},
		{"a deeper break ending the value, logged twice", `{"log":"{\"log\":\"password: abc1\\\\ndef2\\n\"}"}` + "\n", `{"log":"{\"log\":\"password: ` + m + `\\n\"}"}` + "\n"},
		{"a key after a break a layer deeper than its string", `{"log":"x\\npassword: abc1\\nuser: bob"}` + "\n", `{"log":"x\\npassword: ` + m + `\\n` + m + ` bob"}` + "\n"},
		{"a run whose breaks are a layer deeper than its string", `"12:00:01 password: |\\n12:00:01   abc1\\n12:00:01   def2\\n12:00:01 "` + "\n", `"12:00:01 password: |\\n12:00:01   ` + m + `\\n12:00:01   ` + m + `\\n12:00:01 "` + "\n"},
		{"a break in no string", `export PASSWORD=Xk9\nQ2#vL8` + "\n", `export PASSWORD=` + m + "\n"},
		{"a word read across a break in no string", "x\n" + `password: abc1\nuser: bob` + "\n", "x\npassword: " + m + " bob\n"},
	} {
		got := redact.Secrets(c.text)
		if got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
			continue
		}
		if again := redact.Secrets(got); again != got {
			t.Errorf("%s: a second pass changed %q to %q", c.name, got, again)
		}
		for _, most := range []int{1, 7} {
			if s := cut(r, c.text, most); s != got {
				t.Errorf("%s: a stream in pieces of up to %d wrote %q", c.name, most, s)
			}
		}
		for _, sizes := range [][]int{{1}, {5, 400}} {
			if shown, _ := settle(t, c.text, sizes); shown != got {
				t.Errorf("%s in pieces of %v: shown as it settled %q", c.name, sizes, shown)
			}
		}
		if live := readLive(t, c.text, redact.HoldBytes(), r, 3, func() bool { return r.IntN(2) == 0 }); live.out != got {
			t.Errorf("%s: a live stream wrote %q", c.name, live.out)
		}
	}
}
