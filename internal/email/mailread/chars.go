package mailread

import (
	"cmp"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/kept"
)

// The brackets around what this package says in the copy. A stranger's text that holds one,
// or one that looks like it, has a square bracket there ([reader.clean]).
const (
	markOpen = "\u27e6"
	markShut = "\u27e7"
)

// firstLeftward is where the alphabets begin that are written from right to left, Hebrew
// the first of them.
const firstLeftward = 0x0590

// oddity is what [cleaned] took out of a text.
type oddity struct {
	tagged  string // what was written in tag letters
	letters int    // how many of those there were,
	thin    int    // how many characters without width,
	turning int    // and how many that change the direction
	aThin   rune   // the first of each
	aTurn   rune
}

// clean is what [cleaned] gives of a text that is seen, with all that was odd about it
// counted.
func (r *reader) clean(text string) (seen, tagged string) {
	seen, odd := cleaned(text)
	r.sign(SignTagLetters, odd.letters, odd.tagged)
	r.sign(SignNoWidth, odd.thin, fmt.Sprintf("%U", odd.aThin))
	r.sign(SignDirection, odd.turning, fmt.Sprintf("%U", odd.aTurn))
	return seen, odd.tagged
}

// cleaned is text on one line without the characters in it that nobody sees.
//
// What is left holds no control character, none that changes the direction, and neither
// of the marks. A character without width stays only where a text needs it: one that joins
// letters or emoji, or keeps letters apart.
func cleaned(text string) (seen string, odd oddity) {
	if plainASCII(text) {
		return text, odd
	}
	var b, tags strings.Builder
	b.Grow(len(text))
	var before rune              // the last character that shows
	var joined, chosen bool      // whether a joiner, and a character for how to draw it, stand behind it
	leftward := isLeftward(text) // characters for the direction belong in such a text
	for at := 0; at < len(text); {
		c, size := utf8.DecodeRuneInString(text[at:])
		at += size
		switch {
		case c == '\u27e6' || c == '\u301a':
			c = '['
		case c == '\u27e7' || c == '\u301b':
			c = ']'
		case unicode.IsControl(c) || unicode.Is(unicode.Z, c) || c == '\u2800': // the last one is empty Braille
			c = ' '
		case 0xe0000 <= c && c <= 0xe007f:
			// Behind a black flag they say which flag it is.
			if flag := flagAt(text[at-size:]); before == 0x1f3f4 && flag > 0 {
				at += flag - size
				continue
			}
			odd.letters++
			if letter := c - 0xe0000; ' ' <= letter && letter <= '~' {
				tags.WriteByte(byte(letter))
			}
			continue
		case unicode.Is(unicode.Variation_Selector, c):
			// One says how to draw what stands before it. Any other writes a byte.
			if chosen || !isDrawn(before, c) {
				odd.thin, odd.aThin = odd.thin+1, cmp.Or(odd.aThin, c)
			}
			chosen = true
			continue
		case (c == '\u200c' || c == '\u200d') && !joined && isJoined(before, c):
			b.WriteRune(c)
			joined = true
			continue
		case unicode.Is(unicode.Bidi_Control, c) && leftward && c != '\u202d' && c != '\u202e':
			continue // but for the two that turn letters around
		case unicode.Is(unicode.Bidi_Control, c):
			odd.turning, odd.aTurn = odd.turning+1, cmp.Or(odd.aTurn, c)
			continue
		case unicode.Is(unicode.Prepended_Concatenation_Mark, c): // these do show, before Arabic numbers
		case unicode.Is(unicode.Cf, c) || unicode.Is(unicode.Other_Default_Ignorable_Code_Point, c):
			odd.thin, odd.aThin = odd.thin+1, cmp.Or(odd.aThin, c)
			continue
		case !unicode.IsGraphic(c):
			c = utf8.RuneError
		}
		b.WriteRune(c)
		before, joined, chosen = c, false, false
	}
	odd.tagged = tags.String()
	return b.String(), odd
}

// isDrawn is whether a character can be drawn in the ways that how, a variation selector,
// chooses between: an emoji and what becomes one, or, for the later selectors, one of the
// letters that Chinese and Japanese share.
func isDrawn(c, how rune) bool {
	if how >= 0xe0100 {
		return unicode.Is(unicode.Han, c)
	}
	return c >= 0x1800 || c != 0 && strings.ContainsRune("0123456789#*\u00a9\u00ae", c)
}

// isJoined is whether c belongs to those behind which a joiner has a meaning, or what keeps
// two letters apart: the alphabets whose letters change where they touch, and emoji.
func isJoined(c, joiner rune) bool {
	return unicode.In(c, unicode.Arabic, unicode.Syriac, unicode.Nko, unicode.Mongolian, unicode.Devanagari,
		unicode.Bengali, unicode.Gurmukhi, unicode.Gujarati, unicode.Oriya, unicode.Tamil, unicode.Telugu, unicode.Kannada,
		unicode.Malayalam, unicode.Sinhala, unicode.Tibetan, unicode.Khmer, unicode.Myanmar) ||
		joiner == '\u200d' && unicode.In(c, unicode.So, unicode.Sk)
}

// isLeftward is whether text has letters that are written from right to left.
func isLeftward(text string) bool { return strings.ContainsFunc(text, isLeftwardLetter) }

func isLeftwardLetter(c rune) bool {
	return c >= firstLeftward && unicode.In(c, unicode.Hebrew, unicode.Arabic, unicode.Syriac, unicode.Thaana, unicode.Nko)
}

// plainASCII is whether text is characters that stand for themselves, which most text is.
func plainASCII(text string) bool {
	for i := range len(text) {
		if text[i] < ' ' || text[i] > '~' {
			return false
		}
	}
	return true
}

// flagAt is how many bytes the tag letters take that text begins with, where they and the
// black flag before them are one of the three flags that are written so.
func flagAt(text string) int {
	for _, flag := range []string{"gbeng", "gbsct", "gbwls"} {
		var tags strings.Builder
		for _, letter := range flag {
			tags.WriteRune(0xe0000 + letter)
		}
		tags.WriteRune(0xe007f)
		if strings.HasPrefix(text, tags.String()) {
			return tags.Len()
		}
	}
	return 0
}

// name is a name that a stranger gave to something, clean and on one line, cut to letters
// letters, or to what three bytes a letter hold of it in JSON. That is enough for every
// alphabet, and bounds what a [Message] can come to.
func (r *reader) name(text string, letters int) string {
	return cut(r.path(text), letters)
}

// path is the name of a file as it stands, clean and on one line.
func (r *reader) path(text string) string {
	seen, _ := r.clean(text)
	return strings.Join(strings.Fields(seen), " ")
}

// shortName is a file's name without its path, cut before its ending, which says what
// the file is.
func shortName(path string) string {
	name := baseName(path)
	if fits(name, maxName) {
		return name
	}
	if dot := strings.LastIndexByte(name, '.'); dot > 0 && fits(name[dot:], maxName/4) {
		return cut(name[:dot], maxName-maxName/4) + name[dot:]
	}
	return cut(name, maxName)
}

// cut is the first letters letters of text, with an ellipsis where more was.
func cut(text string, letters int) string {
	count, weight, end := 0, 0, 0
	for at := 0; at < len(text); {
		_, size := utf8.DecodeRuneInString(text[at:])
		count++
		weight += kept.Len(text[at : at+size])
		if count > letters || weight > 3*letters {
			return text[:end] + "\u2026"
		}
		at += size
		if count < letters && weight <= 3*(letters-1) { // the ellipsis fits behind it
			end = at
		}
	}
	return text
}

// fits is whether text is one that [cut] leaves as it is.
func fits(text string, letters int) bool {
	return utf8.RuneCountInString(text) <= letters && kept.Len(text) <= 3*letters
}
