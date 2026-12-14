package redact_test

import (
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/redact"
)

// A VALUE IS WRITTEN APART AT ITS STRING'S BREAKS ALONE: a marker for each
// piece between the escaped breaks of the layer of the string's opening quote,
// one of its breaks' layer before a deeper one, else the break before the key
// ([redact.Secrets]), each break's spelling outside the markers; a deeper
// break is the value's text, and a key in no string has its value written
// whole. Whole, torn at every byte or at random, live, and twice alike.
//
// Mutation: write a value apart at the last backslash and `n` of any break,
// at one layer whatever the key's string or at layer 1 in no string, open a
// string only at a quote of its breaks' layer, or take the nearest quote's
// layer, and a row writes a backslash under a marker, a break as the wrong
// layer's, or a run's line as the key's.
func TestAValueIsWrittenApartAtItsStringsBreaksAlone(t *testing.T) {
	t.Parallel()
	m := "[REDACTED:password]"
	r := rand.New(rand.NewPCG(2546, 11))
	for _, c := range []struct{ name, text, want string }{
		{"logged once", `{"log":"password: abc1\nuser: bob\n"}` + "\n", `{"log":"password: ` + m + `\n` + m + ` bob\n"}` + "\n"},
		{"logged twice", `{"log":"{\"log\":\"password: abc1\\nuser: bob\\n\"}"}` + "\n", `{"log":"{\"log\":\"password: ` + m + `\\n` + m + ` bob\\n\"}"}` + "\n"},
		{"logged three times", `{"log":"{\"log\":\"{\\\"log\\\":\\\"password: abc1\\\\nuser: bob\\\\n\\\"}\"}"}` + "\n", `{"log":"{\"log\":\"{\\\"log\\\":\\\"password: ` + m + `\\\\n` + m + ` bob\\\\n\\\"}\"}"}` + "\n"},
		{"a break that ends the value, logged twice", `{"log":"{\"log\":\"password: abc1\\n\"}"}` + "\n", `{"log":"{\"log\":\"password: ` + m + `\\n\"}"}` + "\n"},
		{"a deeper quote between the key and its string's", `{"log": "x \"password:\n\"    abc1\n\"next: x y"}` + "\n", `{"log": "x \"password:\n\"    ` + m + `\n` + m + ` x y"}` + "\n"},
		{"a key's own quote before it", `{"log": "\"password\": abc1\ndef2 x"}` + "\n", `{"log": "\"password\": ` + m + `\n` + m + ` x"}` + "\n"},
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
		writesAlike(t, r, c.name, c.text, c.want)
	}
}

// writesAlike reports, by t, where text redacts to other than want: whole,
// on a second pass, as a stream torn at every byte or at random, as what
// settles, or live.
func writesAlike(t *testing.T, r *rand.Rand, name, text, want string) {
	t.Helper()
	got := redact.Secrets(text)
	if got != want {
		t.Errorf("%s:\n got %q\nwant %q", name, got, want)
		return
	}
	if again := redact.Secrets(got); again != got {
		t.Errorf("%s: a second pass changed %q to %q", name, got, again)
	}
	for _, most := range []int{1, 7} {
		if s := cut(r, text, most); s != got {
			t.Errorf("%s: a stream in pieces of up to %d wrote %q", name, most, s)
		}
	}
	for _, sizes := range [][]int{{1}, {5, 400}} {
		if shown, _ := settle(t, text, sizes); shown != got {
			t.Errorf("%s in pieces of %v: shown as it settled %q", name, sizes, shown)
		}
	}
	if live := readLive(t, text, redact.HoldBytes(), r, 3, func() bool { return r.IntN(2) == 0 }); live.out != got {
		t.Errorf("%s: a live stream wrote %q", name, live.out)
	}
}

// A QUOTED KEY'S OWN QUOTE IS NO GUTTER: a key quoted at any layer
// (`\"password\": |`) heads its own word ([redact.Secrets]), so the block
// under it is read past the gutter its line opens with, whatever string the
// key stands in and whatever layer its lines break at.
//
// Mutation: read the key's own quote as the gutter's, or as the opening of
// the string it stands in at any layer or none, and a row shows the block
// under it; or let the decoded reading widen the run, and a row writes a
// gutter's bytes twice.
func TestAQuotedKeysOwnQuoteIsNoGutter(t *testing.T) {
	t.Parallel()
	m := "[REDACTED:password]"
	r := rand.New(rand.NewPCG(2546, 14))
	for _, c := range []struct{ name, text, want string }{
		{"a string", `"\"password\": |\n  abc1\n  def2\n"` + "\n", `"\"password\": |\n  ` + m + `\n  ` + m + `\n"` + "\n"},
		{"a field's string", `msg="\"password\": |\n  abc1\n  def2\n"` + "\n", `msg="\"password\": |\n  ` + m + `\n  ` + m + `\n"` + "\n"},
		{"a logged string", `{"log": "\"password\": |\n  abc1\n  def2\n"}` + "\n", `{"log": "\"password\": |\n  ` + m + `\n  ` + m + `\n"}` + "\n"},
		{"under a timestamp", `"12:00:01 \"password\": |\n12:00:01   abc1\n12:00:01   def2\n"` + "\n", `"12:00:01 \"password\": |\n12:00:01   ` + m + `\n12:00:01   ` + m + `\n"` + "\n"},
		{"breaks a layer down", `{"log": "12:00:01 \"password\": |\\n12:00:01     abc1\\n12:00:01 "}` + "\n", `{"log": "12:00:01 \"password\": |\\n12:00:01     ` + m + `\\n12:00:01 "}` + "\n"},
		{"a key quoted as written under a timestamp", `12:00:01 "password": |\n12:00:01   abc1\n12:00:01   def2\n12:00:01 ` + "\n", `12:00:01 "password": |\n12:00:01   ` + m + `\n12:00:01   ` + m + `\n12:00:01 ` + "\n"},
		{"that line logged", `{"log": "12:00:01 \"password\": |\\n12:00:01   abc1\\n12:00:01   def2\\n12:00:01 "}` + "\n", `{"log": "12:00:01 \"password\": |\\n12:00:01   ` + m + `\\n12:00:01   ` + m + `\\n12:00:01 "}` + "\n"},
		{"a bare quote under breaks a layer down", `{"log": "12:00:01 "password": |\\n12:00:01   abc1\\n12:00:01   def2\\n12:00:01 "}` + "\n", `{"log": "12:00:01 "password": |\\n12:00:01   ` + m + `\\n12:00:01   ` + m + `\\n12:00:01 "}` + "\n"},
		{"a key quoted as written", "\"password\": |\n  abc1\n  def2\n", "\"password\": |\n  " + m + "\n  " + m + "\n"},
	} {
		writesAlike(t, r, c.name, c.text, c.want)
	}
}

// A RUN READS AN ESCAPED `\r\n` AS IT READS `\n`: in a string, a carriage
// return escaped at the layer of the run's breaks is its break's, so a run
// broken with `\r\n` is read and written as its twin broken with `\n`, the
// `\r` kept beside each break, at every layer; a `\r` escaped at another
// layer is the value's own text, hidden with it.
//
// Mutation: read a line's break as its `\n` alone, where its content ends or
// where its form is read, and a twin differs; read a `\r` of any layer as the
// break's, and the last row keeps a byte of the value.
func TestARunReadsAnEscapedCarriageReturnsBreakAsItsTwin(t *testing.T) {
	t.Parallel()
	m := "[REDACTED:password]"
	r := rand.New(rand.NewPCG(2546, 16))
	for _, c := range []struct{ name, text, brk string }{
		{"a block", `{"log": "password: |\n  abc1\n  def2\n"}` + "\n", `\n`},
		{"a sequence", `{"log": "- password:\n  - abc1\n  - def2\n"}` + "\n", `\n`},
		{"a plain value", `{"log": "password:\n  abc1\n  def2\nuser: bob"}` + "\n", `\n`},
		{"a map under the key", `{"log": "password:\n  nested:\n    abc1\n"}` + "\n", `\n`},
		{"an empty item", `{"log": "- password:\n  -\n  - abc1\n"}` + "\n", `\n`},
		{"logged twice", `{"log":"{\"log\":\"password: |\\n  abc1\\n  def2\\n\"}"}` + "\n", `\\n`},
	} {
		cr := strings.Replace(c.brk, "n", "r", 1) + c.brk
		want := strings.ReplaceAll(redact.Secrets(c.text), c.brk, cr)
		writesAlike(t, r, c.name, strings.ReplaceAll(c.text, c.brk, cr), want)
	}
	writesAlike(t, r, "a return a layer deeper", `{"log": "password: |\n  abc1\\r\n  def2\\r\n"}`+"\n", `{"log": "password: |\n  `+m+`\n  `+m+`\n"}`+"\n")
}
