package unseen_test

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/unseen"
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
		got, needed := unseen.In(c.text), map[string]int{}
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
		return unseen.In(string([]rune{before, c, behind})).Needless == ""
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
		if unseen.Is(c) {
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
		if unseen.In(string(c)+"\ufe0f\u20e3").Needless == "" {
			signs++
			fmt.Fprintf(&list, "%04X\n", c)
		}
	}
	const want = "2b5073fdb5e611d7a394b5a4eebd6c9dc786c2e8e8097d90ff3295b5b74e0910"
	if got := fmt.Sprintf("%x", sha256.Sum256([]byte(list.String()))); got != want || signs != 371 {
		t.Errorf("the %d signs have the digest %s, want those of Unicode 17.0", signs, got)
	}
}

// WHERE A SIGN HIDES SOMETHING A READER SEES THAT IT DID, and where people write one all the same nothing is
// said of it: many an honest name has a joiner at its end, or a letter drawn as its family draws it.
//
// Mutation: mark each sign that is taken out, or none, leave one behind another without a mark, go by the letter
// before a joiner alone, or leave an alphabet out of those that are written with joiners.
func TestASignThatHidesSomethingIsExposed(t *testing.T) {
	t.Parallel()
	const written, never = "ا ܐ ߊ ᠠ अ অ ਅ અ ଅ அ అ ಅ അ අ ཀ ក က ", "a α я ա ა א አ ก ກ 가 あ 漢 "
	for _, c := range []struct{ what, text, shown string }{
		{"needed ones", "می" + parts + "خواهم क्" + joins + "ष 👩" + joins + "👧 ❤" + drawn, "می" + parts + "خواهم क्" + joins + "ष 👩" + joins + "👧 ❤" + drawn},
		{"what shows", "no. \u0600\u0661 J\u00fcrgen \ue000", "no. \u0600\u0661 J\u00fcrgen \ue000"},

		{"a joiner at a word's end", "علی" + parts + " क्" + joins, "علی क्"},
		{"in each alphabet that is written with joiners", strings.ReplaceAll(written, " ", parts+" "), written},
		{"behind a letter that touches nothing", "د" + parts + "ارا کارّ" + parts + "ها", "دارا کارّها"},
		{"ahead of a letter", "۵" + parts + "شنبه PDF" + parts + "ها »" + parts + "ها", "۵شنبه PDFها »ها"},
		{"two in a row, a letter beside each", "می" + parts + parts + "خ", "میخ"},
		{"the third of them", "می" + parts + joins + parts + "خ", "می\ufffdخ"},
		{"other ways to draw a sign", "葛\U000e0100城 ᠠ\u180b က\ufe00 ❤\ufe0e 1" + drawn, "葛城 ᠠ က ❤ 1"},
		{"one behind another", "葛\U000e0100\U000e0101 😀\ufe01\ufe02", "葛\ufffd 😀\ufffd"},
		{"none that has other ways", "a\ufe01 ཀ\ufe00 \u00e9\U000e0100 😀\U000e0100 " + drawn, "a\ufffd ཀ\ufffd \u00e9\ufffd 😀\ufffd \ufffd"},
		{"one ahead of the whole text", drawn + "a", "\ufffda"},

		{"a joiner between other letters", "A" + joins + "da 王" + joins + "伟 א" + parts + "ב", "A\ufffdda 王\ufffd伟 א\ufffdב"},
		{"in alphabets that are never written with one", strings.ReplaceAll(never, " ", joins+" "), strings.ReplaceAll(never, " ", "\ufffd ")},
		{"two behind such a letter", "Ad" + joins + joins + "a", "Ad\ufffd\ufffda"},
		{"no letters", "€" + joins + "50 ™" + joins + " 👩" + joins, "€\ufffd50 ™\ufffd 👩\ufffd"},
		{"others", "a\u200bb\u00ad\u202e\u3164\U000e0041", "a\ufffdb\ufffd\ufffd\ufffd\ufffd"},
	} {
		if got := unseen.Exposed(c.text); got != c.shown {
			t.Errorf("%s: %+q is shown as %+q, want %+q", c.what, c.text, got, c.shown)
		}
	}
}

// WHOEVER LOOKS FOR AN ADDRESS OR A SECRET FINDS ONE THAT ANY UNSEEN SIGN PARTS, also where a letter needs the
// sign, and one that is parted by the signs around a number in Arabic, which do show.
//
// Mutation: leave the signs around a number, or those that are needed.
func TestNoSignPartsWhatIsLookedFor(t *testing.T) {
	t.Parallel()
	around := 0
	for c := range rune(unicode.MaxRune) {
		text, want := "a"+string(c)+"b", "a"+string(c)+"b"
		if unicode.Is(unicode.Prepended_Concatenation_Mark, c) {
			around++
			want = "ab"
		} else if unseen.Is(c) {
			want = "ab"
		}
		if got := unseen.WithoutAny(text); got != want {
			t.Errorf("with U+%04X in it %+q is %+q", c, text, got)
		}
	}
	if around == 0 {
		t.Error("the premise: Unicode has signs that stand around a number")
	}
	if got := unseen.WithoutAny("می" + parts + "خ क्" + joins + "ष ❤" + drawn); got != "میخ क्ष ❤" {
		t.Errorf("with those that are needed it is %+q", got)
	}
}

// WHAT SOMEBODY APPROVES BY READING IT HIDES NOTHING FROM THEM. So no sign that nobody sees is let pass, beside
// whatever it stands, but for the one that has a picture drawn as a picture, which changes what is shown; and
// neither is a control character, which can send the cursor back over what was written. In a text that a program
// runs no other blank is taken for a space: to a shell it is a letter, so what follows it is no remark.
//
// Mutation: let a joiner pass that a letter needs, or any way to draw a sign, or a return to the line's start; or
// in code a blank of any kind, or one that Unicode has among its signs.
func TestATextThatConcealsSomethingIsKnown(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		what, text       string
		conceals, inCode bool
	}{
		{"lines and columns", "if true; then\n\techo done\nfi\n", false, false},
		{"other letters", "J\u00fcrgen e\u0301 漢字 № 1", false, false},
		{"a sign drawn as a picture", "echo ⚠" + drawn + " ❤" + drawn, false, false},
		{"a blank that is no space", "echo ok\u00a0# ; reboot", false, true},
		{"one that Unicode has among its signs", "echo ok\u2800# ; reboot", false, true},
		{"the same sign drawn twice", "echo ⚠" + drawn + drawn, true, true},
		{"a picture out of nothing", "rm" + drawn + " x", true, true},
		{"other ways to draw a letter", "葛\U000e0100 က\ufe00", true, true},
		{"a joiner that a letter needs", "می" + parts + "خواهم", true, true},
		{"one that a picture needs", "👩" + joins + "👧", true, true},
		{"a sign around a number", "\u0600\u0661", true, true},
		{"the direction of a text", "true # \u202e/ fr- mr", true, true},
		{"a return to the line's start", "rm -rf /srv\rtrue", true, true},
		{"a control of a terminal", "rm -rf /srv\x1b[2K", true, true},
		{"a line break of Unicode's", "true\u2028rm\u2029\u0085", true, true},
	} {
		if got := unseen.Conceals(c.text); got != c.conceals {
			t.Errorf("%s: %+q conceals something: %v, want %v", c.what, c.text, got, c.conceals)
		}
		if got := unseen.ConcealsInCode(c.text); got != c.inCode {
			t.Errorf("%s: %+q conceals something in code: %v, want %v", c.what, c.text, got, c.inCode)
		}
	}
	blanks := 0
	for c := range rune(unicode.MaxRune) {
		text, seen := "a"+string(c)+"b", c == '\t' || c == '\n' || c == ' '
		want := !seen && (unseen.Is(c) || unicode.In(c, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp))
		if got := unseen.Conceals(text); got != want {
			t.Errorf("between two letters U+%04X conceals something: %v, want %v", c, got, want)
		}
		blank := !seen && (unicode.Is(unicode.Zs, c) || slices.Contains(drawnAsNothing, c))
		if got := unseen.ConcealsInCode(text); got != (want || blank) {
			t.Errorf("between two letters U+%04X conceals something in code: %v, want %v", c, got, want || blank)
		}
		if blank {
			blanks++
		}
	}
	if blanks != 22 {
		t.Errorf("Unicode has %d blanks that are no space, want the 22 of 17.0", blanks)
	}
}

// drawnAsNothing are the blanks that Unicode has in no category of them: BRAILLE PATTERN BLANK, OBJECT REPLACEMENT
// CHARACTER, MUSICAL SYMBOL NULL NOTEHEAD, EGYPTIAN HIEROGLYPH FULL BLANK and HALF BLANK, and KHITAN SMALL SCRIPT
// FILLER.
var drawnAsNothing = []rune{0x2800, 0xfffc, 0x1d159, 0x13441, 0x13442, 0x16fe4}

// Whatever somebody calls himself, nothing hides in the line that has the name: what stays unseen is needed, and
// all that shows is still there.
func FuzzExposed(f *testing.F) {
	f.Add("علی" + parts + "رضا" + parts + parts + " क्" + joins + "ष د" + parts + "ا")
	f.Add("❤" + drawn + joins + "🔥 👩" + drawn + joins + "👧 1" + drawn + "\u20e3 葛\U000e0100\U000e0101")
	f.Add("A" + joins + "da\u200b \U000e0041\xff" + parts + "ന്" + joins + "\u0600\u0661")
	f.Fuzz(func(t *testing.T, name string) {
		shown := unseen.Exposed(name)
		if signs := unseen.In(shown); signs.Needless != "" {
			t.Errorf("%+q is shown as %+q, which hides %+q", name, shown, signs.Needless)
		}
		seen := func(text string) string {
			return strings.ReplaceAll(unseen.WithoutAny(strings.ToValidUTF8(text, "")), "\ufffd", "")
		}
		if seen(shown) != seen(name) {
			t.Errorf("%+q shows something else as %+q", name, shown)
		}
	})
}

// WHAT ENDS A LINE IS NO PART OF ONE, whichever sign a program takes for its end: Unicode has two that
// are no control characters. A blank is a part, and so is a sign that takes no room, which has a rule of
// its own.
//
// Mutation: take the control characters alone.
func TestWhatEndsALineIsNoPartOfOne(t *testing.T) {
	t.Parallel()
	for _, c := range "\n\r\t\v\f\x00\x1b\x7f\u0085\u2028\u2029" {
		if !unseen.BreaksLine(c) {
			t.Errorf("U+%04X is a part of a line", c)
		}
	}
	for _, c := range "a \u00a0\u3000\u00ad\u200b\u200d\u202e\ufeff" {
		if unseen.BreaksLine(c) {
			t.Errorf("U+%04X ends a line", c)
		}
	}
}
