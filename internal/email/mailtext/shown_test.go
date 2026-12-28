package mailtext_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailtext"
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

// A SIGN THAT NOBODY SEES IS KNOWN FOR ONE, and one that an alphabet or an emoji needs for that:
// without it a word of Persian is another word, and a family three people.
func TestASignThatNobodySeesIsKnownForOne(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{ // the unseen ones without a use
		"a\u200bb\u00adc\u2060d\ufeffe":                      "\u200b\u00ad\u2060\ufeff",
		"a\u200dc \u202eno\u202c \u200fx":                    "\u200d\u202e\u202c\u200f",
		"\U000e0068\U000e0069 a\ufe0f \u3164":                "\U000e0068\U000e0069\ufe0f\u3164",
		"می\u200cخواهم क्\u200dष":                            "",
		"👩\u200d👧 ❤\ufe0f\u200d🔥 1\ufe0f\u20e3 \u203c\ufe0f": "",
		"no. \u0600\u0661, \u06dd and a word, 1\u00a02\t3\n": "", // which do show
	} {
		var got strings.Builder
		var before rune
		for _, c := range text {
			if mailtext.IsUnseen(c) && !mailtext.IsNeeded(before, c) {
				got.WriteRune(c)
			}
			before = c
		}
		if got.String() != want {
			t.Errorf("of %+q the signs %+q are needless, want %+q", text, got.String(), want)
		}
	}
}

// WHAT THE ENGINE WRITES INTO A HEADER LINE IS ONE LINE OF WHAT A PERSON SEES, and that line is itself
// again: whoever has it can hand it on, and it leaves as it is.
func TestALineOfTheEnginesOwnIsWhatAPersonSees(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{
		" Plan\r\nB\u2028and\x07  C ":        "Plan B and C",
		"\u200b\u202e\x01\u00a0 \t":          "",
		"Pl\u200ban\U000e0054 \u202eB\ufeff": "Plan B",
		"a \xff b":                           "a \ufffd b",
		"می\u200cخواهم 👩\u200d👧 ❤\ufe0f":     "می\u200cخواهم 👩\u200d👧 ❤\ufe0f",
	} {
		if got := mailtext.OneLine(text); got != want || mailtext.OneLine(got) != got {
			t.Errorf("%+q is the line %+q, want %+q", text, got, want)
		}
	}
}
