package mailtext_test

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

const (
	parts = "\u200c" // the joiner that keeps two letters apart
	joins = "\u200d"
	drawn = "\ufe0f" // has a sign drawn as a picture
)

// AN UNSEEN SIGN STAYS ONLY WHERE IT CHANGES WHAT IS SHOWN. Without the joiner a word of Persian is
// another word, and a family three people. Anywhere else a sign is there or not and nobody can tell,
// so whoever writes them writes past everybody's eyes.
//
// Mutation: look at one side of a sign alone, take a letter of any script for one that joins, or
// leave out one of the rules.
func TestAnUnseenSignStaysOnlyWhereItChangesWhatIsShown(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		what, text string
		needless   string
		needed     string // by what they change
	}{
		{"a word parted", "a\u200bb\u00adc\u2060d\ufeffe", "\u200b\u00ad\u2060\ufeff", ""},
		{"the direction of a text", "\u202eno\u202c \u200fx\u2067y\u2069\u061c", "\u202e\u202c\u200f\u2067\u2069\u061c", ""},
		{"letters of tags", "a\U000e0068\U000e0069 \U0001f3f4\U000e0067\U000e007f", "\U000e0068\U000e0069\U000e0067\U000e007f", ""},
		{"fillers", "a\u3164b\u115f\uffa0\u034f\u180e", "\u3164\u115f\uffa0\u034f\u180e", ""},
		{"other ways to draw a sign", "葛\U000e0100 ᠠ\u180b x\ufe00", "\U000e0100\u180b\ufe00", ""},
		{"what shows", "no. \u0600\u0661, \u06dd and a word, 1\u00a02\t3\n", "", ""},

		{"a sign drawn as a letter", "❤\ufe0e 1\ufe0e =\ufe0e", "\ufe0e\ufe0e\ufe0e", ""},
		{"a sign drawn as a picture", "❤" + drawn + " ©" + drawn + " \u203c" + drawn, "", "emoji emoji emoji"},
		{"a key of a telephone", "1" + drawn + "\u20e3 #" + drawn + "\u20e3", "", "emoji emoji"},
		{"a picture out of nothing", "1" + drawn + "2 =" + drawn + " a" + drawn + " 👩" + drawn + " €" + drawn + drawn, strings.Repeat(drawn, 6), ""},
		{"a picture drawn twice", "❤" + drawn + drawn, drawn, "emoji"},

		{"one picture of two", "👩" + joins + "👧 👩🏽" + joins + "🚀", "", "emoji emoji"},
		{"one with a sign that is a letter too", "❤" + drawn + joins + "🔥 👩" + joins + "⚕" + drawn, "", "emoji emoji emoji emoji"},
		{"one with a picture that Go's Unicode doesn't have yet", "👩" + joins + "\U0001faff", "", "emoji"},
		{"a picture and no other", "👩" + joins + " 👩" + joins + "a =" + joins + "👩 " + joins + "👩", strings.Repeat(joins, 4), ""},
		{"two pictures joined twice", "👩" + joins + joins + "👧 👩" + parts + "👧", joins + joins + parts, ""},
		{"signs of mathematics", "=" + joins + "=" + parts + "=|" + joins + "|$" + parts + "$", joins + parts + joins + parts, ""},

		{"letters of Persian that would touch", "می" + parts + "خواهم", "", "Arabic"},
		{"the same with their marks", "یّ" + parts + "ِه", "", "Arabic"},
		{"letters that don't touch", "کار" + parts + "ها ب" + parts + "ء", parts + parts, ""},
		{"letters that touch by themselves", "می" + joins + "خ", joins, ""},
		{"a word's end", "می" + parts + " خ" + parts, parts + parts, ""},
		{"two scripts", "ی" + parts + "a ی" + parts + "ܒ", parts + parts, ""},
		{"two in a row", "می" + parts + joins + "خ" + parts + parts + "و", parts + joins + parts + parts, ""},
		{"with another sign between", "می\u200b" + parts + "خ", "\u200b" + parts, ""},
		{"other scripts whose letters touch", "ܒ" + parts + "ܒ ߞ" + parts + "ߞ ᠨ" + parts + "ᠨ", "", "Syriac Nko Mongolian"},

		{"letters of Hindi", "क्" + joins + "ष क्" + parts + "ष क" + joins + "्य", "", "Devanagari Devanagari Devanagari"},
		{"the same without the mark", "क" + joins + "ष क" + parts + "ष", joins + parts, ""},
		{"letters of Bengali, Kannada and Sinhala", "র" + joins + "্যা ರ" + joins + "್ಕ ශ්" + joins + "රී ද" + joins + "්ධ", "", "Bengali Kannada Sinhala Sinhala"},
		{"the end of a word in Malayalam", "അവന്" + joins + " എന്" + joins + "റെ", "", "Malayalam Malayalam"},
		{"the end of a word in another script", "क्" + joins + " கண்" + joins + " കാ" + joins + " അവന്" + parts, joins + joins + joins + parts, ""},
		{"the mark and no letter", "्" + joins + "क a्" + joins + "b", joins + joins, ""},

		{"letters that never touch", "a" + parts + "b" + joins + "c א" + parts + "ב я" + joins + "я 漢" + joins + "字 か" + parts + "な",
			parts + joins + parts + joins + joins + parts, ""},
	} {
		got, needed := mailtext.UnseenIn(c.text), map[string]int{}
		for by := range strings.FieldsSeq(c.needed) {
			needed[by]++
		}
		if got.Needless != c.needless || !maps.Equal(got.Needed, needed) {
			t.Errorf("%s: of %+q %+q is needless and %v needed, want %+q and %v", c.what, c.text, got.Needless, got.Needed, c.needless, needed)
		}
	}
}

// BESIDE A SIGN OF ASCII NOTHING UNSEEN IS NEEDED, but for what makes the keys of a telephone. An
// English text has no other signs, so in it nobody finds room for what nobody sees.
//
// Mutation: need U+FE0F behind a digit whatever stands behind it, or a joiner behind any symbol.
func TestBesideASCIINoUnseenSignIsNeeded(t *testing.T) {
	t.Parallel()
	const keys = "#*0123456789"
	needed := func(before rune, c rune, behind rune) bool {
		return mailtext.UnseenIn(string([]rune{before, c, behind})).Needless == ""
	}
	for before := range rune(utf8.RuneSelf) {
		for behind := range rune(utf8.RuneSelf) {
			for _, c := range parts + joins + drawn + "\ufe0e\u200b\u00ad\u2060\u200f\u202e\u3164\U000e0061\U000e0101" {
				if needed(before, c, behind) {
					t.Fatalf("U+%04X is needed between %q and %q", c, before, behind)
				}
			}
		}
		if got, want := needed(before, '\ufe0f', '\u20e3'), strings.ContainsRune(keys, before); got != want {
			t.Errorf("behind %q U+FE0F is needed for a key: %v, want %v", before, got, want)
		}
	}
	all := 0
	for c := range rune(unicode.MaxRune) {
		if mailtext.IsUnseen(c) {
			if all++; needed('a', c, 'b') || needed('1', c, '2') || needed('=', c, '=') || needed(' ', c, ' ') || needed('\n', c, '\n') {
				t.Errorf("U+%04X is needed in ASCII", c)
			}
		}
	}
	if all < 4000 {
		t.Errorf("the premise: only %d signs are unseen", all)
	}
}

// THE LIST OF SIGNS THAT ARE DRAWN AS PICTURES IS UNICODE'S. One that is missing loses its colour, and one
// that is there without a reason can have a sign behind it that nobody sees.
//
//	curl -s https://www.unicode.org/Public/17.0.0/ucd/emoji/emoji-variation-sequences.txt |
//	  grep FE0F | grep -v '^#' | cut -d' ' -f1 | sha256sum
func TestTheListOfPicturesIsUnicodes(t *testing.T) {
	t.Parallel()
	var list strings.Builder
	signs := 0
	for c := range rune(unicode.MaxRune) {
		if mailtext.UnseenIn(string(c)+"\ufe0f\u20e3").Needless == "" {
			signs++
			fmt.Fprintf(&list, "%04X\n", c)
		}
	}
	const want = "2b5073fdb5e611d7a394b5a4eebd6c9dc786c2e8e8097d90ff3295b5b74e0910"
	if got := fmt.Sprintf("%x", sha256.Sum256([]byte(list.String()))); got != want || signs != 371 {
		t.Errorf("the %d signs have the digest %s, want those of Unicode 17.0", signs, got)
	}
}

// Whatever somebody writes, a text has one form, and everything in it that nobody sees is told. Nothing
// that shows is lost.
func FuzzPlainText(f *testing.F) {
	f.Add("Hello Tom,\r\n\r\nPlan B costs\u00a0€49. \t\r\n")
	f.Add("می" + parts + "خواهم क्" + joins + "ष ❤" + drawn + joins + "🔥 1" + drawn + "\u20e3")
	f.Add("\x01\u200b\ufe0e" + parts + joins + drawn + drawn + "\xff\u2028 \n\u034f")
	f.Add("ന്" + joins + "\x00क" + joins + "्" + parts + "ّ" + parts + "ب")
	f.Fuzz(func(t *testing.T, text string) {
		shows := func(text string) string {
			return strings.Map(func(c rune) rune {
				if unicode.IsSpace(c) || unicode.IsControl(c) || mailtext.IsUnseen(c) || c == '\u2800' {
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
		unseen, told := mailtext.UnseenIn(plain), 0
		for _, n := range unseen.Needed {
			told += n
		}
		if there := strings.Count(strings.Map(func(c rune) rune {
			if mailtext.IsUnseen(c) {
				return 'x'
			}
			return -1
		}, plain), "x"); unseen.Needless != "" || told != there {
			t.Errorf("of %d unseen signs in %+q %d are told, and %+q is needless", there, plain, told, unseen.Needless)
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
