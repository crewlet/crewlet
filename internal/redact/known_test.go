package redact_test

import (
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/crewlet/crewlet/internal/plainjson"
	"github.com/crewlet/crewlet/internal/redact"
)

// unquoted is a JSON string's text without its quotes.
func unquoted(raw []byte, err error) string {
	if err != nil {
		panic(err)
	}
	return strings.TrimSuffix(strings.TrimPrefix(string(raw), `"`), `"`)
}

// byRune is s as an encoder that escapes `"` and `\` in two bytes, and each
// character more says in the hex of format, writes it.
func byRune(s, format string, more func(rune) bool) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case more(r):
			for _, u := range utf16.Encode([]rune{r}) {
				fmt.Fprintf(&b, format, u)
			}
		case r == '"', r == '\\':
			b.WriteByte('\\')
			fallthrough
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// encoders is how the common JSON encoders write a string.
var encoders = map[string]func(string) string{
	"go":        func(s string) string { return unquoted(json.Marshal(s)) },
	"plainjson": func(s string) string { return unquoted(plainjson.Marshal(s, "")) },
	"python": func(s string) string {
		return byRune(s, `\u%04x`, func(r rune) bool { return r < ' ' || r > '~' })
	},
	"php": func(s string) string {
		return strings.ReplaceAll(byRune(s, `\u%04x`, func(r rune) bool { return r < ' ' || r > '~' }), "/", `\/`)
	},
	"dotnet": func(s string) string {
		return byRune(s, `\u%04X`, func(r rune) bool { return r < ' ' || r > '~' || strings.ContainsRune("\"&'+<>`", r) })
	},
}

// A VALUE IS FOUND AS ANY JSON ENCODER WRITES IT, alone and in up to three
// strings, each by any of them, and taken out whole: what is left is the text
// around it and nothing of the value.
//
// Mutations, each red: read one depth fewer ([knownDepth]); read hex in lower
// case alone; read no surrogate pair; take the shortest spelling, and a value
// ending in a backslash leaves one.
func TestAKnownValueIsFoundAsAnyEncoderWritesIt(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"plain-value-0123", `p&ss<w>"rd\é/+x`, `/begins&with/one`, `"quoted"'value'`,
		`ends-in-one\`, "caf\u00e9-\U0001f511-\u2028-key", "tab\tand\x01control", strings.Repeat(`"`, 12),
		strings.Repeat("\U0001f511", 8)} {
		known := redact.NewKnown([]string{value}, math.MaxInt)
		spelled := map[string]string{"as it is": value}
		for one, write := range encoders {
			spelled[one] = write(value)
			for two, again := range encoders {
				spelled[one+" in "+two] = again(write(value))
				for three, more := range encoders {
					spelled[one+" in "+two+" in "+three] = more(again(write(value)))
				}
			}
		}
		for how, text := range spelled {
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

// NOTHING ELSE IS TAKEN: a value cut short, one with another character, an
// escape no encoder writes and an ordinary text stay as they are; the longest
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

// A MATCH READS NO FURTHER THAN IT SAYS: whatever follows the longest text it
// reads, it answers the same, so a stream that waits for that many bytes
// decides as the whole text does; and a value longer than its bound is still
// found as it is.
//
// Mutation: read a value's spelling to the text's end.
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
		if whole, cut := known.Match(text), known.Match(text[:min(len(text), known.Longest())]); whole != cut {
			t.Fatalf("%q: %d bytes of the whole text, %d of the %d it reads", text, whole, cut, known.Longest())
		}
	}
	long := strings.Repeat("v&", 40)
	if got := redact.NewKnown([]string{long}, 10).Replace(long, "MARK"); got != "MARK" {
		t.Errorf("a value past its bound became %q", got)
	}
}
