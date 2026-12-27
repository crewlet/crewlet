package redact_test

import (
	"fmt"
	"math"
	"math/rand/v2"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/redact/redacttest"
)

// A VALUE IS FOUND AS ANY JSON ENCODER WRITES IT, alone and in up to three
// strings, each by any of them, and taken out whole: what is left is the text
// around it and nothing of the value.
//
// Mutations, each red: read one depth fewer ([knownDepth]); read hex in lower
// case alone; read no surrogate pair; take the shortest spelling, and a value
// ending in a backslash leaves one; stop at the head of a longer value.
func TestAKnownValueIsFoundAsAnyEncoderWritesIt(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"plain-value-0123", `p&ss<w>"rd\é/+x`, `/begins&with/one`, `"quoted"'value'`,
		`ends-in-one\`, "caf\u00e9-\U0001f511-\u2028-key", "tab\tand\x01control", strings.Repeat(`"`, 12),
		strings.Repeat("\U0001f511", 8)} {
		known := redact.NewKnown([]string{value}, math.MaxInt)
		for text, how := range redacttest.Spellings(value) {
			if got := known.Replace("before ["+text+"], after", "MARK"); got != "before [MARK], after" {
				t.Errorf("%q written by %s: %q left %q", value, how, text, got)
			}
			if len(text) > known.Longest() {
				t.Errorf("%q written by %s takes %d bytes, past the %d a reader waits for", value, how, len(text),
					known.Longest())
			}
			if !known.Within([]byte("before [" + text + "], after")) {
				t.Errorf("%q written by %s is not seen within a text", value, how)
			}
		}
	}
}

// EVERY CHARACTER BUT A LETTER AND A DIGIT IS FOUND ESCAPED, each the only one of
// its value, first in it and within it, in either case of hex: by a text's
// finder, by a file's, and by the pattern a box's grep reads.
//
// Mutation: take any one of them for a letter ([plain]), and it goes red.
func TestEveryCharacterAnEncoderMayEscapeIsFoundEscaped(t *testing.T) {
	t.Parallel()
	for _, r := range slices.Concat([]rune(" !\"#$%&'()*+,-./:;<=>?@[\\]^_`{|}~\x01\x1f\x7f\t\r\b\f"), []rune("é\u2028\uffff")) {
		for _, form := range []string{"abcd%sefgh1234", "%sabcdefgh"} {
			value := fmt.Sprintf(form, string(r))
			known := redact.NewKnown([]string{value}, math.MaxInt)
			for _, hex := range []string{`\u%04x`, `\u%04X`, `\\\\u%04x`} {
				text := "x " + fmt.Sprintf(form, fmt.Sprintf(hex, r)) + " x"
				if got := known.Replace(text, "MARK"); got != "x MARK x" {
					t.Errorf("%q in %q left %q", value, text, got)
				}
				if !known.Within([]byte(text)) {
					t.Errorf("%q is not seen within %q", value, text)
				}
				grep := exec.CommandContext(t.Context(), "grep", "-qE", redact.Pattern(value)) //nolint:gosec // the case's own pattern
				grep.Env, grep.Stdin = append(grep.Environ(), "LC_ALL=C"), strings.NewReader(text+"\n")
				if err := grep.Run(); err != nil {
					t.Errorf("grep does not find %q in %q by %q: %v", value, text, redact.Pattern(value), err)
				}
			}
		}
	}
}

// AN ORDINARY TOKEN COSTS A READER ITS OWN LENGTH, so what a stream holds for it
// is what it held for the value as it is.
//
// Mutation: count a letter or a digit as an escape may spell it.
func TestAnOrdinaryTokenIsReadAtItsOwnLength(t *testing.T) {
	t.Parallel()
	token := strings.Repeat("aZ09", 512)
	if got := redact.NewKnown([]string{token}, math.MaxInt).Longest(); got != len(token) {
		t.Errorf("a token of %d bytes is read for %d", len(token), got)
	}
}

// A VALUE AFTER A BACKSLASH OF THE TEXT'S OWN IS TAKEN FROM ITS OWN ESCAPE: the
// pairs before it stay whole, so the document it is in still reads as JSON.
//
// Mutation: begin a match at the first place one is found.
func TestAKnownValueLeavesTheEscapeBeforeItWhole(t *testing.T) {
	t.Parallel()
	known := redact.NewKnown([]string{"&abcdefgh"}, math.MaxInt)
	for text, want := range map[string]string{
		`C:\\\u0026abcdefgh`:         `C:\\MARK`,
		`C:\\\\\u0026abcdefgh`:       `C:\\\\MARK`,
		`C:\\u0026abcdefgh`:          `C:MARK`,
		`a&abcdefgh\\\u0026abcdefgh`: `aMARK\\MARK`,
	} {
		if got := known.Replace(text, "MARK"); got != want {
			t.Errorf("%q became %q, want %q", text, got, want)
		}
	}
}

// A PRIVATE KEY'S LINES ARE THE ONES THAT ARE ITS OWN: its body's, whatever
// stands before each, from a key alone, one after a certificate and one in a JSON
// document's string; never its armour, a header, a certificate's line, or the
// first line of several, which every key of its kind may share.
//
// Mutation: keep the first line, a header or the text outside the block.
func TestAPrivateKeysLinesAreItsOwn(t *testing.T) {
	t.Parallel()
	const begin, end = "-----BEGIN " + "RSA PRIVATE KEY-----", "-----END " + "RSA PRIVATE KEY-----"
	for value, want := range map[string][]string{
		begin + "\nfirstline0\nsecondline\nthirdline0==\n" + end + "\n":                                                                 {"secondline", "thirdline0=="},
		begin + "\r\nProc-Type: 4,ENCRYPTED\r\n\r\nfirstline0\r\nsecondline\r\n" + end + "\r\n":                                         {"secondline"},
		begin + "\nonlyline00\n" + end:                                                                                                  {"onlyline00"},
		`{"type": "account", "key": "` + begin + `\nfirstline0\nsecondline\n` + end + `\n", "id": "12345678"}`:                          {"secondline"},
		"-----BEGIN CERTIFICATE-----\ncertline00\ncertline01\n-----END CERTIFICATE-----\n" + begin + "\nfirstline0\nsecondline\n" + end: {"secondline"},
		"a value\nof two lines": nil,
	} {
		if got := redact.KeyLines(value); !slices.Equal(got, want) {
			t.Errorf("the lines of %q are %q, want %q", value, got, want)
		}
	}
}

// A KEY'S BLOCK STAYS IN ONE PIECE, whatever stands around it, and every other
// line stands alone, a key written on one among them: nothing of the value is lost.
//
// Mutation: end a block at the first line's end.
func TestAKeysBlockIsOnePieceOfItsValue(t *testing.T) {
	t.Parallel()
	const begin, end = "-----BEGIN " + "OPENSSH PRIVATE KEY-----", "-----END " + "OPENSSH PRIVATE KEY-----"
	for _, want := range [][]string{
		{"a value\n", "of two lines"},
		{"before\n", begin + "\nfirst\nsecond\n" + end + "\n", "after\n", begin + "\nfirst\n" + end},
		{`{"key": "` + begin + `\nfirst\n` + end + `\n",` + "\n", `"id": 1}` + "\n"},
		{"before\n", begin + "\nfirst\nnever ended\n"},
	} {
		if got := redact.KeysApart(strings.Join(want, "")); !slices.Equal(got, want) {
			t.Errorf("%q is read as %q", want, got)
		}
	}
}

// NOTHING ELSE IS TAKEN: a value cut short, one with another character, an
// escape no encoder writes, a letter's among them, and an ordinary text stay as they are; the longest
// of two values that begin alike goes; and a value that is not UTF-8 goes as
// it is and as an encoder writes it.
//
// Mutation, each red: count a spelling that ends before the value does; order
// the values shortest first; keep an invalid value as it is alone.
func TestAKnownValueTakesNothingElse(t *testing.T) {
	t.Parallel()
	known := redact.NewKnown([]string{"inner&secret", "inner&secret-tail", "bad\xffbytes\xfe"}, math.MaxInt)
	for text, want := range map[string]string{
		`inner\u0026secre`:              `inner\u0026secre`,
		`inner\u0027secret`:             `inner\u0027secret`,
		`inner\x26secret`:               `inner\x26secret`,
		`inner\u0026\u0073ecret`:        `inner\u0026\u0073ecret`,
		`inner\u002`:                    `inner\u002`,
		`a \n line, C:\dir & <b>`:       `a \n line, C:\dir & <b>`,
		`inner\u0026secret-tail`:        "MARK",
		`inner\u0026secret and so on\n`: `MARK and so on\n`,
		"bad\xffbytes\xfe":              "MARK",
		`bad\ufffdbytes\ufffd`:          "MARK",
		"bad\ufffdbytes\ufffd":          "MARK",
		"":                              "",
	} {
		if got := known.Replace(text, "MARK"); got != want {
			t.Errorf("%q became %q, want %q", text, got, want)
		}
		if got := known.Within([]byte(text)); got != (text != want) {
			t.Errorf("a value within %q: %v, want %v", text, got, !got)
		}
	}
	none := redact.NewKnown(nil, math.MaxInt)
	if got := none.Replace(`a \u0026 b`, "MARK"); got != `a \u0026 b` || none.Longest() != 0 || none.Within([]byte("a")) {
		t.Errorf("no values took something: %q", got)
	}
}

// THE END OF A TEXT THAT MAY BEGIN A VALUE IS SAID, the longest there is, so that a reader
// of a text still being written waits with that and with no more; a value that is whole
// begins none.
//
// Mutation: answer with the shortest, or for a value that has ended.
func TestTheBeginningOfAValueIsKnown(t *testing.T) {
	t.Parallel()
	known := redact.NewKnown([]string{"abcabd", "bcx"}, 1<<10)
	for text, want := range map[string]int{
		"": 0, "z": 0, "a": 1, "zab": 2, "abc": 3, "abcab": 5, "abcabd": 0, "zbc": 2, "abcabda": 1, "bcx": 0, "abcabcab": 5,
	} {
		if got := known.Begun(text); got != want {
			t.Errorf("%q begins %d bytes of one, want %d", text, got, want)
		}
	}
	if got := redact.NewKnown(nil, 0).Begun("abc"); got != 0 {
		t.Errorf("nothing known begins %d bytes", got)
	}
}

// A TEXT'S OPENING HOLDS NO PART OF A VALUE THE CUT RUNS THROUGH, and nothing from
// past the cut.
//
// Mutation: cut the text first.
func TestAnOpeningHoldsNoPartOfAValue(t *testing.T) {
	t.Parallel()
	known := redact.NewKnown([]string{"secret-0123"}, 100)
	for most, want := range map[int]string{0: "", 3: "at ", 4: "at MARK", 14: "at MARK", 15: "at MARK,", 16: "at MARK, "} {
		if got := known.Opening("at secret-0123, secret-0123", "MARK", most); got != want {
			t.Errorf("the first %d bytes read %q, want %q", most, got, want)
		}
	}
}

// A MATCH READS NO FURTHER THAN IT SAYS: whatever follows the longest text it
// reads, it answers the same, so a stream that waits for that many bytes
// decides as the whole text does; and a value longer than its bound is still
// found as it is. AND A FILE'S FINDER ANSWERS WHAT A TEXT'S DOES.
//
// Mutation: read a value's spelling to the text's end; look within for the value
// as it is alone.
func TestAMatchReadsNoFurtherThanItsLongest(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(26, 3))
	pieces := []string{"a", "&", `\`, `"`, `\u0026`, `\\`, `\"`, "/", `\/`, "é", `\u00e9`, `\u005c`, "u0026"}
	draw := func(n int) string {
		var b strings.Builder
		for range n {
			b.WriteString(pieces[r.IntN(len(pieces))])
		}
		return b.String()
	}
	for range 20000 {
		known := redact.NewKnown([]string{draw(1 + r.IntN(4)), draw(1 + r.IntN(4))}, 1+r.IntN(40))
		text := []byte(draw(40))
		for _, escaped := range []bool{false, true} {
			whole, cut := known.Match(text, escaped), known.Match(text[:min(len(text), known.Longest())], escaped)
			if whole != cut {
				t.Fatalf("%q: %d bytes of the whole text, %d of the %d it reads", text, whole, cut, known.Longest())
			}
		}
		if took := known.Replace(string(text), "MARK") != string(text); known.Within(text) != took {
			t.Fatalf("%q: taken out %v, seen within %v", text, took, !took)
		}
	}
	long := strings.Repeat("v&", 40)
	if got := redact.NewKnown([]string{long}, 10).Replace(long, "MARK"); got != "MARK" {
		t.Errorf("a value past its bound became %q", got)
	}
}
