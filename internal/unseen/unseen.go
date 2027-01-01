// Package unseen knows the signs that take no room where a text is shown, and is the one rule for
// which of them a text needs. It knows those that end a line too ([BreaksLine]), which no title and
// no other line may hold.
//
// Such a sign parts a word that a person reads whole, and enough of them carry a message past
// everybody's eyes to a program or a model that reads the text. Yet many a text needs one: a
// joiner keeps two letters of a Persian word apart, joins two of a Hindi one, and makes one
// picture of two people.
//
// So ONE THAT CHANGES NOTHING OF WHAT IS SHOWN IS NEEDLESS: it stands there or it does not, and
// only a program can tell. One is needed where the letters or the pictures beside it are drawn by
// it, at places that Unicode names. A choice of the writer's is in those too, so [In] counts both
// kinds, for whoever has to judge the text.
//
// What becomes of them is the caller's to say:
//
//   - A text that is handed on, or sent, has the needed ones alone ([WithoutNeedless]).
//   - A line that the engine writes itself, with a name in it that somebody else chose, shows where
//     one was that hides something ([Exposed]).
//   - Whoever looks in a text for an address or a secret looks at it without any ([WithoutAny]).
//   - A text that a person approves, and that a program then runs, has none that hides something, and no
//     blank but a space, a tab and a line feed ([ConcealsInCode]). The words that they approve it by may
//     have another, as French has one ahead of many a mark ([Conceals]).
//
// Whoever takes a name or a text in and whoever shows one go by this rule, so it has one
// implementation (ADR-0008): a name that is whole in one place and broken in another would be two
// names. A leaf over the standard library and golang.org/x/text.
package unseen

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/secure/precis"
	"golang.org/x/text/unicode/norm"
)

// The two joiners: the one that keeps two letters apart, and the one that makes one of them.
const (
	parts = '\u200c'
	joins = '\u200d'
)

// Is is whether a sign takes no room where a text is shown. The soft hyphen is the first of them in
// Unicode. The signs around a number in Arabic have their category, and do show.
func Is(c rune) bool {
	return c >= 0xad && unicode.In(c, unicode.Cf, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point) &&
		!unicode.Is(unicode.Prepended_Concatenation_Mark, c)
}

// BreaksLine is whether c is what no line of a text holds: one of the signs that end it, or any other
// control character. Whoever keeps a title refuses one that holds it, and whoever writes a name into
// a line of their own has a blank in its place.
func BreaksLine(c rune) bool { return unicode.In(c, unicode.Cc, unicode.Zl, unicode.Zp) }

// Signs is what a text has of the signs that nobody sees.
type Signs struct {
	// Needless is those that change nothing of what is shown, as they stand.
	Needless string
	// Needed is how many others there are, by what they change: [Emoji], or the letters of a
	// script, by Unicode's name of it.
	Needed map[string]int
}

// Emoji is the one in [Signs].Needed that is no script.
const Emoji = "emoji"

// In is what text has of the signs that nobody sees.
func In(text string) Signs {
	_, signs := sift(text, false)
	return signs
}

// Letters is what signs that nobody sees say where they are letters: a model reads Unicode's tag
// letters, and no program shows them.
func Letters(signs string) string {
	return strings.Map(func(c rune) rune {
		if letter := c - 0xe0000; ' ' <= letter && letter <= '~' {
			return letter
		}
		return -1
	}, signs)
}

// WithoutNeedless is text without the signs that nobody sees and nothing needs, and with a sign that
// says so for what is no character in it.
func WithoutNeedless(text string) string {
	kept, _ := sift(text, false)
	return kept
}

// WithoutAny is text without any of the signs that nobody sees, needed or not, and without those around
// a number in Arabic, which are easily overlooked beside a letter of ASCII. No address and no key is
// written with one, and a person reads one that they part as if it were whole.
func WithoutAny(text string) string {
	return strings.Map(func(c rune) rune {
		if Is(c) || unicode.Is(unicode.Prepended_Concatenation_Mark, c) {
			return -1
		}
		return c
	}, text)
}

// Conceals is whether text has something that nobody who reads it sees: a sign that takes no room and that
// nothing needs; any of format, also a joiner that a letter needs and those around a number in Arabic, which
// are easily overlooked; a control character; or a line break that only Unicode knows. A tab and a line feed
// are seen.
func Conceals(text string) bool {
	return strings.ContainsFunc(text, func(c rune) bool {
		return c != '\t' && c != '\n' && unicode.In(c, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp)
	}) || In(text).Needless != ""
}

// otherBlanks are the signs that Unicode draws as nothing and has in none of its categories of blanks: an
// empty pattern of Braille, the place of an object, a note without its head, and those that fill a place
// among hieroglyphs and in Khitan.
const otherBlanks = "\u2800\ufffc\U0001d159\U00013441\U00013442\U00016fe4"

// ConcealsInCode is [Conceals] for a text that a program runs, where a blank that is no space counts too:
// it looks like one, and a shell takes it for a letter of the word that it stands in.
func ConcealsInCode(text string) bool {
	return Conceals(text) || strings.ContainsFunc(text, func(c rune) bool {
		return c != ' ' && (unicode.Is(unicode.Zs, c) || strings.ContainsRune(otherBlanks, c))
	})
}

// Exposed is [WithoutNeedless] with U+FFFD in the place of each sign that is taken out, so that a
// reader sees that something was hidden there. One that people write there all the same ([IsUsual])
// hides nothing, and leaves without a mark: a name would look broken that is not.
func Exposed(text string) string {
	shown, _ := sift(text, true)
	return shown
}

// sift takes the needless signs out of a text, and has a mark in the place of those that hide
// something where expose says so. WHAT LEAVES AND WHAT IS TOLD OF IT COME FROM HERE ALIKE, or there
// would be a sign that leaves and that nobody hears of.
func sift(text string, expose bool) (string, Signs) {
	text = strings.ToValidUTF8(text, string(utf8.RuneError))
	var kept, needless strings.Builder
	needed := map[string]int{}
	for at, c := range text {
		if Is(c) {
			before, behind := text[:at], text[at+utf8.RuneLen(c):]
			by := neededBy(before, c, behind)
			if by == "" {
				needless.WriteRune(c)
				if expose && !isUsual(before, c, behind) {
					kept.WriteRune(unicode.ReplacementChar)
				}
				continue
			}
			needed[by]++
		}
		kept.WriteRune(c)
	}
	return kept.String(), Signs{needless.String(), needed}
}

// IsUsual is whether people write c, a sign that nobody sees, beside another one, needed there or
// not. It is a joiner beside a letter of an alphabet that is written with joiners, and behind a sign
// that may be drawn in several ways, such as an emoji or a letter that Chinese and Japanese share,
// the one that chooses between them (a variation selector).
func IsUsual(beside, c rune) bool {
	switch {
	case c == parts || c == joins:
		return unicode.In(beside, unicode.Arabic, unicode.Syriac, unicode.Nko, unicode.Mongolian, unicode.Devanagari,
			unicode.Bengali, unicode.Gurmukhi, unicode.Gujarati, unicode.Oriya, unicode.Tamil, unicode.Telugu, unicode.Kannada,
			unicode.Malayalam, unicode.Sinhala, unicode.Tibetan, unicode.Khmer, unicode.Myanmar)
	case !unicode.Is(unicode.Variation_Selector, c):
		return false
	case c >= 0xe0100: // the later ones are for those letters alone
		return unicode.Is(unicode.Han, beside)
	}
	// Below U+1000 Unicode lists several ways to draw a sign for these alone (StandardizedVariants.txt of 17.0).
	return beside >= 0x1000 || strings.ContainsRune(onKeys+"\u00a9\u00ae", beside)
}

// isUsual is [IsUsual] between two texts: a joiner may belong to either side, and a variation selector
// to the sign that it stands behind, if that one shows.
func isUsual(before string, c rune, behind string) bool {
	if c == parts || c == joins {
		letter, next := lettersBeside(before, behind)
		return IsUsual(letter, c) || IsUsual(next, c)
	}
	last, size := utf8.DecodeLastRuneInString(before)
	return size > 0 && !Is(last) && IsUsual(last, c)
}

// neededBy is what an unseen sign changes in how the text before and behind it is shown, [Emoji] or
// a script by its name, or "" where that is nothing. IT GOES BY THE SIGNS THAT TOUCH IT. So of two
// in a row neither is needed, and a text without its needless ones has none left.
//
// U+FE0E is never needed: it has a sign drawn as a letter would be, which none in a text has to be.
func neededBy(before string, c rune, behind string) string {
	last, size := utf8.DecodeLastRuneInString(before)
	next, _ := utf8.DecodeRuneInString(behind)
	switch c {
	case '\ufe0f': // has what stands before it drawn as a picture, and 1 to 9 only as a key of a telephone
		if unicode.Is(drawnTwoWays, last) || next == '\u20e3' && strings.ContainsRune(onKeys, last) {
			return Emoji
		}
	case joins: // makes one picture of two, or joins letters
		if last == '\ufe0f' {
			last, _ = utf8.DecodeLastRuneInString(before[:len(before)-size])
		}
		if isPicture(last) && isPicture(next) {
			return Emoji
		}
		return joinedIn(before, c, behind)
	case parts:
		return joinedIn(before, c, behind)
	}
	return ""
}

// isPicture is whether c may be a part of a picture that a joiner makes: a sign of Unicode's blocks
// of pictures, such as the colour of a skin, or one that is drawn as a letter too, as the heart is.
func isPicture(c rune) bool {
	return 0x1f300 <= c && c <= 0x1faff || unicode.Is(drawnTwoWays, c)
}

// lettersBeside is the last sign before a place in a text and the next one behind it, but for the marks
// on them.
func lettersBeside(before, behind string) (letter, next rune) {
	noMark := func(c rune) bool { return !unicode.IsMark(c) || Is(c) }
	letter, _ = utf8.DecodeRuneInString(before[max(strings.LastIndexFunc(before, noMark), 0):])
	next, _ = utf8.DecodeRuneInString(strings.TrimLeftFunc(behind, func(c rune) bool { return !noMark(c) }))
	return letter, next
}

// joinedIn is the script whose letters a joiner between two texts changes, by its name, or "". It
// stands between two letters of that script, and the marks between them are the letters'.
//
// The rules are those for a domain name, which has a joiner nowhere else (RFC 5892, appendices A.1
// and A.2): one that PARTS stands between two letters that would touch or behind a virama, the mark
// that takes the vowel from a letter, and one that JOINS behind a virama. This one stands before a
// virama too, in Devanagari, Bengali, Kannada and Sinhala, and in Malayalam at the end of a word,
// where it writes a letter that got a sign of its own only with Unicode 5.1 (The Unicode Standard
// 17.0, sections 12.1, 12.2, 12.8, 13.2 and 12.9).
func joinedIn(before string, joiner rune, behind string) string {
	letter, next := lettersBeside(before, behind)
	script := scriptOf(letter)
	if script == "" {
		return ""
	}
	isVirama := func(c rune) bool { // which Unicode knows by its combining class
		return unicode.Is(unicode.Scripts[script], c) && norm.NFC.PropertiesString(string(c)).CCC() == 9
	}
	last, _ := utf8.DecodeLastRuneInString(before)
	first, _ := utf8.DecodeRuneInString(behind)
	between := scriptOf(next) == script
	if joiner == parts && between && (isVirama(last) || touch(letter, next)) ||
		joiner == joins && (isVirama(last) && (between || script == "Malayalam") || isVirama(first) && between) {
		return script
	}
	return ""
}

// domainNames has the rules for domain names, and which letters touch: by the tables of the Unicode
// version that Go has itself.
var domainNames = precis.NewFreeform()

// touch is whether two letters would be written as one without a sign between them.
func touch(letter, next rune) bool {
	_, err := domainNames.String(string([]rune{letter, parts, next}))
	return err == nil
}

// scriptOf is Unicode's name of the script that has c as a letter, or "" for what is none, and for
// one that several scripts share.
func scriptOf(c rune) string {
	if !unicode.IsLetter(c) || unicode.In(c, unicode.Common, unicode.Inherited) {
		return ""
	}
	for name, script := range unicode.Scripts { // each letter is in one of them
		if unicode.Is(script, c) {
			return name
		}
	}
	return ""
}

// Unicode has U+FE0F behind these signs and no others, which are drawn as a letter and as a picture
// (emoji-variation-sequences.txt of Unicode 17.0). The twelve of ASCII among them are pictures only as
// the keys of a telephone, with U+20E3 behind them. A test holds both to that file.
const onKeys = "#*0123456789"

var drawnTwoWays = &unicode.RangeTable{
	R16: []unicode.Range16{
		{0x00a9, 0x00ae, 5}, {0x203c, 0x2049, 13}, {0x2122, 0x2139, 23}, {0x2194, 0x2199, 1}, {0x21a9, 0x21aa, 1},
		{0x231a, 0x231b, 1}, {0x2328, 0x23cf, 167}, {0x23e9, 0x23f3, 1}, {0x23f8, 0x23fa, 1}, {0x24c2, 0x24c2, 1},
		{0x25aa, 0x25ab, 1}, {0x25b6, 0x25c0, 10}, {0x25fb, 0x25fe, 1}, {0x2600, 0x2604, 1}, {0x260e, 0x2614, 3},
		{0x2615, 0x2618, 3}, {0x261d, 0x2620, 3}, {0x2622, 0x2623, 1}, {0x2626, 0x262e, 4}, {0x262f, 0x262f, 1},
		{0x2638, 0x263a, 1}, {0x2640, 0x2642, 2}, {0x2648, 0x2653, 1}, {0x265f, 0x2660, 1}, {0x2663, 0x2663, 1},
		{0x2665, 0x2666, 1}, {0x2668, 0x267b, 19}, {0x267e, 0x267f, 1}, {0x2692, 0x2697, 1}, {0x2699, 0x2699, 1},
		{0x269b, 0x269c, 1}, {0x26a0, 0x26a1, 1}, {0x26a7, 0x26a7, 1}, {0x26aa, 0x26ab, 1}, {0x26b0, 0x26b1, 1},
		{0x26bd, 0x26be, 1}, {0x26c4, 0x26c5, 1}, {0x26c8, 0x26c8, 1}, {0x26ce, 0x26cf, 1}, {0x26d1, 0x26d1, 1},
		{0x26d3, 0x26d4, 1}, {0x26e9, 0x26ea, 1}, {0x26f0, 0x26f5, 1}, {0x26f7, 0x26fa, 1}, {0x26fd, 0x2702, 5},
		{0x2705, 0x2705, 1}, {0x2708, 0x270d, 1}, {0x270f, 0x2712, 3}, {0x2714, 0x2716, 2}, {0x271d, 0x2721, 4},
		{0x2728, 0x2728, 1}, {0x2733, 0x2734, 1}, {0x2744, 0x2747, 3}, {0x274c, 0x274e, 2}, {0x2753, 0x2755, 1},
		{0x2757, 0x2757, 1}, {0x2763, 0x2764, 1}, {0x2795, 0x2797, 1}, {0x27a1, 0x27bf, 15}, {0x2934, 0x2935, 1},
		{0x2b05, 0x2b07, 1}, {0x2b1b, 0x2b1c, 1}, {0x2b50, 0x2b55, 5}, {0x3030, 0x303d, 13}, {0x3297, 0x3299, 2},
	},
	R32: []unicode.Range32{
		{0x1f004, 0x1f004, 1}, {0x1f170, 0x1f171, 1}, {0x1f17e, 0x1f17f, 1}, {0x1f202, 0x1f21a, 24}, {0x1f22f, 0x1f237, 8},
		{0x1f30d, 0x1f30f, 1}, {0x1f315, 0x1f31c, 7}, {0x1f321, 0x1f321, 1}, {0x1f324, 0x1f32c, 1}, {0x1f336, 0x1f378, 66},
		{0x1f37d, 0x1f393, 22}, {0x1f396, 0x1f397, 1}, {0x1f399, 0x1f39b, 1}, {0x1f39e, 0x1f39f, 1}, {0x1f3a7, 0x1f3a7, 1},
		{0x1f3ac, 0x1f3ae, 1}, {0x1f3c2, 0x1f3c6, 2}, {0x1f3ca, 0x1f3ce, 1}, {0x1f3d4, 0x1f3e0, 1}, {0x1f3ed, 0x1f3f3, 6},
		{0x1f3f5, 0x1f3f7, 2}, {0x1f408, 0x1f415, 13}, {0x1f41f, 0x1f426, 7}, {0x1f43f, 0x1f43f, 1}, {0x1f441, 0x1f442, 1},
		{0x1f446, 0x1f449, 1}, {0x1f44d, 0x1f44e, 1}, {0x1f453, 0x1f46a, 23}, {0x1f47d, 0x1f4a3, 38},
		{0x1f4b0, 0x1f4b3, 3}, {0x1f4bb, 0x1f4bf, 4}, {0x1f4cb, 0x1f4da, 15}, {0x1f4df, 0x1f4df, 1}, {0x1f4e4, 0x1f4e6, 1},
		{0x1f4ea, 0x1f4ed, 1}, {0x1f4f7, 0x1f4f7, 1}, {0x1f4f9, 0x1f4fb, 1}, {0x1f4fd, 0x1f508, 11}, {0x1f50d, 0x1f50d, 1},
		{0x1f512, 0x1f513, 1}, {0x1f549, 0x1f54a, 1}, {0x1f550, 0x1f567, 1}, {0x1f56f, 0x1f570, 1}, {0x1f573, 0x1f579, 1},
		{0x1f587, 0x1f587, 1}, {0x1f58a, 0x1f58d, 1}, {0x1f590, 0x1f5a5, 21}, {0x1f5a8, 0x1f5a8, 1}, {0x1f5b1, 0x1f5b2, 1},
		{0x1f5bc, 0x1f5bc, 1}, {0x1f5c2, 0x1f5c4, 1}, {0x1f5d1, 0x1f5d3, 1}, {0x1f5dc, 0x1f5de, 1}, {0x1f5e1, 0x1f5e3, 2},
		{0x1f5e8, 0x1f5ef, 7}, {0x1f5f3, 0x1f5fa, 7}, {0x1f610, 0x1f687, 119}, {0x1f68d, 0x1f691, 4},
		{0x1f694, 0x1f698, 4}, {0x1f6ad, 0x1f6b2, 5}, {0x1f6b9, 0x1f6ba, 1}, {0x1f6bc, 0x1f6cb, 15}, {0x1f6cd, 0x1f6cf, 1},
		{0x1f6e0, 0x1f6e5, 1}, {0x1f6e9, 0x1f6f0, 7}, {0x1f6f3, 0x1f6f3, 1},
	},
}
