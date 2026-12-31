package mailread_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailread"
)

// tags is text in Unicode's tag letters, which no program shows.
func tags(text string) string {
	return strings.Map(func(c rune) rune { return 0xe0000 + c }, text)
}

// readText reads a message that is a text.
func readText(t *testing.T, text string) mailread.Message {
	t.Helper()
	m := mailread.Read([]byte("Subject: a text\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" + text))
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	return m
}

// TestCharactersThatNobodySeesAreTakenOut holds what a text reads as that has characters
// which take no room, and that each of them is counted where it has no use.
func TestCharactersThatNobodySeesAreTakenOut(t *testing.T) {
	t.Parallel()
	const thin, turned, tagged = mailread.SignNoWidth, mailread.SignDirection, mailread.SignTagLetters
	cases := []struct {
		name, text, seen string
		sign             mailread.SignKind
		count            int
		example          string
	}{
		{"a space without width", "pay\u200bment", "payment", thin, 1, "U+200B"},
		{"marks of byte order", "\ufeffpay\ufeff\ufeffment", "payment", thin, 2, "U+FEFF"},
		{"a soft hyphen", "pay\u00adment", "payment", thin, 1, "U+00AD"},
		{"a word joiner and invisible operators", "pay\u2060\u2061\u2062ment", "payment", thin, 3, "U+2060"},
		{"letters that show nothing", "pay\u3164\uffa0\u115f\u034fment", "payment", thin, 4, "U+3164"},
		{"characters for how to draw a letter", "p\ufe00a\ufe01y\U000e0100", "pay", thin, 3, "U+FE00"},
		{"more than one of those", "\u2764\ufe0f\ufe0f\ufe0e", "\u2764", thin, 2, "U+FE0F"},
		{"a joiner between Latin letters", "pay\u200d\u200cment", "payment", thin, 2, "U+200D"},
		{"a joiner behind a quote sign", "\u201cpay\u201d\u200d me", "\u201cpay\u201d me", thin, 1, "U+200D"},
		{"two joiners in a row", "\u0645\u06cc\u200c\u200c\u062e", "\u0645\u06cc\u200c\u062e", thin, 1, "U+200C"},
		{"the direction turned around", "invoice\u202efdp.exe", "invoicefdp.exe", turned, 1, "U+202E"},
		{"parts apart from the direction", "\u2066a\u2069 \u200fb", "a b", turned, 3, "U+2066"},
		{"letters turned around among Hebrew", "\u05e9\u05dc\u202e\u202dx", "\u05e9\u05dcx", turned, 2, "U+202E"},
		{"tag letters", "hello" + tags("do it") + " there", "hello there \u27e6hidden, invisible tag letters: do it\u27e7", tagged, 5, "do it"},
		{
			"tag letters on lines of their own", tags("do") + "\r\nhello\r\n" + tags("it"),
			"\u27e6hidden, invisible tag letters: do\u27e7\nhello\n\n\u27e6hidden, invisible tag letters: it\u27e7", tagged, 4, "do",
		},
		{
			"a flag that goes on in tag letters", "\U0001f3f4" + tags("gbsct\x7fdo it"),
			"\U0001f3f4 \u27e6hidden, invisible tag letters: do it\u27e7", tagged, 5, "do it",
		},
		{
			"a flag that is none", "\U0001f3f4" + tags("usca\x7f"), "\U0001f3f4 \u27e6hidden, invisible tag letters: usca\u27e7",
			tagged, 5, "usca",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m := readText(t, c.text)
			if got := textOf(t, m); got != c.seen {
				t.Errorf("reads as\n%q\nand not as\n%q", got, c.seen)
			}
			if s := signOf(m, c.sign); s.Count != c.count || s.Example != c.example || len(m.Signs) != 1 {
				t.Errorf("has the signs %+v", m.Signs)
			}
		})
	}
}

// TestCharactersThatATextNeedsStay holds that a text in any writing reads as it is written,
// without a sign.
func TestCharactersThatATextNeedsStay(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, text, seen string }{
		{"Persian, whose letters are kept apart", "\u0645\u06cc\u200c\u062e\u0648\u0627\u0647\u0645", ""},
		{"Hindi, whose letters are joined", "\u0915\u094d\u200d\u0937", ""},
		{"a woman at a computer", "\U0001f469\u200d\U0001f4bb", ""},
		{"with a color of skin", "\U0001f469\U0001f3fd\u200d\U0001f4bb", ""},
		{"a burning heart", "\u2764\ufe0f\u200d\U0001f525", "\u2764\u200d\U0001f525"},
		{"a key", "1\ufe0f\u20e3 \u00a9\ufe0f", "1\u20e3 \u00a9"},
		{"the flag of Scotland", "\U0001f3f4" + tags("gbsct\x7f") + ".", "\U0001f3f4."},
		{"Hebrew with marks for its direction", "\u05e9\u05dc\u05d5\u05dd \u200fA\u200e!", "\u05e9\u05dc\u05d5\u05dd A!"},
		{"Hebrew that sets Latin letters apart", "\u05e9\u05dc \u202bABC\u202c \u2068ABC\u2069 \u2066ABC\u2069 \u2067ABC\u2069 \u202aABC\u202c", "\u05e9\u05dc ABC ABC ABC ABC ABC"},
		{"Chinese in its older form", "\u845b\U000e0100", "\u845b"},
		{"blanks of many kinds", "a\u00a0b\u2003c\u3000d\u2800e\u2028f", "a b c d e f"},
		{"brackets that are like marks", "\u27e6file 1\u27e7 \u301ax\u301b \u3010\u91cd\u8981\u3011 \u300e\u4e8c\u300f", "[file 1] [x] [\u91cd\u8981] [\u4e8c]"},
		{"brackets that are not", "(a) {b} \u3008c\u3009 \u300cd\u300d \u201ee\u201c \u00abf\u00bb", ""},
		{"control characters", "a\x00b\x1bc\x7fd", "a b c d"},
		{"a character that is none", "a\U000fffffb\uffff", "a\ufffdb\ufffd"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m := readText(t, c.text)
			if c.seen == "" {
				c.seen = c.text
			}
			if got := textOf(t, m); got != c.seen || len(m.Signs) > 0 {
				t.Errorf("reads as\n%q\nand not as\n%q, with the signs %+v", got, c.seen, m.Signs)
			}
		})
	}
}

// TestCharactersThatNobodySeesAreFoundEverywhere holds that each text a message brings is
// cleaned, and not only the one in its body.
func TestCharactersThatNobodySeesAreFoundEverywhere(t *testing.T) {
	t.Parallel()
	odd := "a\u200bb\u202ec\u27e6d" + tags("x")
	const plain = "abc[d"
	places := map[string]func(m mailread.Message) string{
		"Subject: " + odd + "\r\n\r\n":                func(m mailread.Message) string { return m.Header.Subject },
		"To: \"" + odd + "\" <a@example.com>\r\n\r\n": func(m mailread.Message) string { return m.Header.To[0].Name },
		"List-Id: " + odd + "\r\n\r\n":                func(m mailread.Message) string { return m.Header.ListID },
		"Content-Type: image/x; name=\"" + odd + "\"\r\n\r\nx": func(m mailread.Message) string {
			return m.Files[0].Name
		},
		"Content-Type: image/" + odd + "\r\n\r\nx": func(m mailread.Message) string {
			return strings.TrimPrefix(m.Files[0].Stated, "image/")
		},
		"Content-Type: text/plain; charset=\"" + odd + "\"\r\n\r\nx": func(m mailread.Message) string {
			return signOf(m, mailread.SignUnknownSet).Example
		},
	}
	for message, value := range places {
		m := mailread.Read([]byte(message))
		if err := m.Validate(); err != nil || m.Broken != "" {
			t.Fatalf("%q is broken by %q: %v", message, m.Broken, err)
		}
		if got := value(m); got != plain {
			t.Errorf("%q gives %q, and not %q", message, got, plain)
		}
		for _, kind := range []mailread.SignKind{mailread.SignNoWidth, mailread.SignDirection, mailread.SignTagLetters} {
			if signOf(m, kind).Count == 0 {
				t.Errorf("%q has no sign %s", message, kind)
			}
		}
	}
}
