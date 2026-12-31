package mailtext_test

import (
	"strings"
	"testing"
	"unicode"

	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/unseen"
)

// WHAT A PROGRAM ANSWERED IS READ AS A PERSON READS IT, however deep in JSON or in a page it
// stands. Otherwise an agent that writes down what it read is told that it never did.
func TestAnAnswerIsReadAsAPersonReadsIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ answer, text, links string }{
		{`plain, C:\Users and 5 < 6 > 4`, `plain, C:\Users and 5 < 6 > 4`, ""},
		{`{"url":"https:\/\/example.com\/a?b=1\u0026c=\u20ac"}`, `{"url":"https://example.com/a?b=1&c=€"}`, ""},
		{`{"text":"{\"text\":\"one\\ntwo \\\"three\\\" \\ud83d\\ude00\"}"}`, "{\"text\":\"{\"text\":\"one\ntwo \"three\" 😀\"}\"}", ""},
		{`<p>See <a href="https://example.com/a?b=1&amp;c=2">our prices</a>&nbsp;&#8364;49</p>`, "\u0020See  our prices \u00a0€49 ", "example.com/a?b=1&c=2"},
		{`{"html":"\u003ca href=\"https://example.net/x\"\u003ex\u003c/a\u003e"}`, `{"html":" x "}`, "example.net/x"},
		{"Tom <tom@example.com> and <https://example.org/y>", "Tom <tom@example.com> and <https://example.org/y>", ""},
	} {
		text, linked := mailtext.Shown(c.answer)
		var keys []string
		for _, l := range linked {
			keys = append(keys, l.Key)
		}
		if text != c.text || strings.Join(keys, " ") != c.links {
			t.Errorf("%q is read as\n%q with the links %q, want\n%q with %q", c.answer, text, keys, c.text, c.links)
		}
	}
}

// WHAT THE ENGINE WRITES INTO A HEADER LINE IS ONE LINE OF WHAT A PERSON SEES, and that line is itself
// again: whoever has it can hand it on, and it leaves as it is.
func TestALineOfTheEnginesOwnIsWhatAPersonSees(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{
		" Plan\r\nB\u2028and\x07  C ":        "Plan B and C",
		"\u200b\u202e\x01\u00a0 \t\u2800":    "",
		"Pl\u200ban\U000e0054 \u202eB\ufeff": "Plan B",
		"a \xff b":                           "a \ufffd b",
		"می\u200cخواهم 👩\u200d👧 ❤\ufe0f":     "می\u200cخواهم 👩\u200d👧 ❤\ufe0f",
	} {
		if got := mailtext.OneLine(text); got != want || mailtext.OneLine(got) != got {
			t.Errorf("%+q is the line %+q, want %+q", text, got, want)
		}
	}
}

// THE CHECK READS THE EMAIL THAT ARRIVES, so a text has one form: with line ends that every program
// reads alike, with blanks that nobody can write anything in, and without a sign that a program may
// leave out or may show as something else.
//
// Mutation: leave a line end, a blank or a control character as it is, or cut no line.
func TestAnAgentsTextHasOneForm(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{
		"Hello Tom,\n\nPlan B costs €49.\n\tMaya": "Hello Tom,\n\nPlan B costs €49.\n\tMaya",
		"a\r\nb\rc\u2028d\u2029e\n\rf":            "a\nb\nc\nd\ne\n\nf",
		"5\x010 EUR\x7f\u0085\v\f":                "50 EUR",
		"a\u00a0b\u2009c\u3000d\u202fe\u2800f":    "a b c d e f",
		"a \nb\t \n\u00a0\n\u2003c \t":            "a\nb\n\n c",
		" \n\r\n  Hello \n\n":                     "Hello",
		"-- \nMaya":                               "--\nMaya",
		"pass\u200bword \U000e0068\U000e0069.":    "password .",
		"می\u200cخواهم ❤\ufe0f":                   "می\u200cخواهم ❤\ufe0f",
		"a \xff b":                                "a \ufffd b",
		"\u200b\x00 \u2028":                       "",
	} {
		if got := mailtext.PlainText(text); got != want || mailtext.PlainText(got) != got {
			t.Errorf("%+q has the form %+q, want %+q", text, got, want)
		}
	}
}

// Whatever somebody writes, a text has one form, and everything in it that nobody sees is told. Nothing
// that shows is lost.
func FuzzPlainText(f *testing.F) {
	f.Add("Hello Tom,\r\n\r\nPlan B costs\u00a0€49. \t\r\n")
	f.Add("می\u200cخواهم क्\u200dष ❤\ufe0f\u200d🔥 1\ufe0f\u20e3")
	f.Add("\x01\u200b\ufe0e\u200c\u200d\ufe0f\ufe0f\xff\u2028 \n\u034f")
	f.Add("ന്\u200d\x00क\u200d्\u200cّ\u200cب")
	f.Fuzz(func(t *testing.T, text string) {
		shows := func(text string) string {
			return strings.Map(func(c rune) rune {
				if unicode.IsSpace(c) || unicode.IsControl(c) || unseen.Is(c) || c == '\u2800' {
					return -1
				}
				return c
			}, strings.ToValidUTF8(text, "\ufffd"))
		}
		plain := mailtext.PlainText(text)
		if again := mailtext.PlainText(plain); again != plain {
			t.Errorf("%+q becomes %+q the second time", plain, again)
		}
		if shows(plain) != shows(text) {
			t.Errorf("%+q shows something else as %+q", text, plain)
		}
		signs, told := unseen.In(plain), 0
		for _, n := range signs.Needed {
			told += n
		}
		if there := strings.Count(strings.Map(func(c rune) rune {
			if unseen.Is(c) {
				return 'x'
			}
			return -1
		}, plain), "x"); signs.Needless != "" || told != there {
			t.Errorf("of %d unseen signs in %+q %d are told, and %+q is needless", there, plain, told, signs.Needless)
		}
		for line := range strings.SplitSeq(plain, "\n") {
			if strings.TrimRight(line, " \t") != line {
				t.Errorf("a line of %+q ends in a blank", plain)
			}
		}
		if one := mailtext.OneLine(text); mailtext.OneLine(one) != one || mailtext.PlainText(one) != one {
			t.Errorf("%+q as a line is %+q, which has another form", text, one)
		}
	})
}
