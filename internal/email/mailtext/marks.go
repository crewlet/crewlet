package mailtext

import (
	"strings"
	"unicode/utf8"
)

// MarkOpen and MarkShut stand around what the engine itself says in a text that others wrote: a copy
// of an email, a question about one. ONLY THE ENGINE WRITES THEM. What a stranger wrote is [WithoutMarks]
// first, so nothing in it passes for a remark of the engine's. The subject that an answer repeats is kept with
// its writer's brackets, all but the marks, and is [WithoutMarks] wherever somebody is shown it.
const (
	MarkOpen = "\u27e6"
	MarkShut = "\u27e7"
)

// WithoutMarks is a stranger's text with each sign of it [Unmarked]. IT COMES BEHIND THE LAST STEP THAT
// DECODES A TEXT, or that step could bring a mark out of it again.
//
// A LINK ENDS IN IT WHERE IT DID. A bracket of another script ends one, and a plain one can be a part of it
// ([Links]), so a blank stands before a plain one that the link would go on over.
func WithoutMarks(text string) string {
	if !strings.ContainsFunc(text, func(c rune) bool { return Unmarked(c) != c }) {
		return text
	}
	var out strings.Builder
	out.Grow(len(text))
	from := 0 // behind the bracket before it
	for at, c := range text {
		plain := Unmarked(c)
		if plain != c {
			if GoesOver(text[from:at], plain) {
				out.WriteByte(' ')
			}
			from = at + utf8.RuneLen(c)
		}
		out.WriteRune(plain)
	}
	return out.String()
}

// GoesOver is whether the last link in a text would go on over a plain bracket that stood right behind it.
func GoesOver(text string, bracket rune) bool {
	links := Links(text + string(bracket) + "x") // the x is whatever word comes next
	return len(links) > 0 && links[len(links)-1].To > len(text)
}

// Unmarked is c as it stands in a stranger's text: the plain square bracket of its side for either mark
// and for each bracket that could be taken for one, and any other sign as it is (package doc).
func Unmarked(c rune) rune {
	if c < '\u2045' { // the first of them, behind ASCII and most alphabets
		return c
	}
	return squared(c)
}

// squared is the plain square bracket for each of those that [Unmarked] changes. The one that shuts a pair
// stands below at the place that the one which opens it has above.
func squared(c rune) rune {
	if '\u301b' < c && c < '\ufe17' { // most signs of Chinese, Japanese and Korean, and none of the brackets
		return c
	}
	switch c {
	case
		// square, the marks first
		'\u27e6', '\u301a', '\u2045', '\u298b', '\u298d', '\u298f', '\u2e55', '\u2e57', '\ufe47', '\uff3b',
		// tortoise shells
		'\u2772', '\u27ec', '\u2997', '\u3014', '\u3018', '\ufe39', '\ufe5d',
		// lenticular
		'\u3010', '\u3016', '\ufe17', '\ufe3b',
		// of any other form, with a second line
		'\u27ea', '\u2983', '\u2985', '\u2987', '\u2989', '\u2995', '\u29da', '\u2e28', '\u300a', '\u300e', '\ufe3d', '\ufe43', '\uff5f':
		return '['
	case
		'\u27e7', '\u301b', '\u2046', '\u298c', '\u2990', '\u298e', '\u2e56', '\u2e58', '\ufe48', '\uff3d',
		'\u2773', '\u27ed', '\u2998', '\u3015', '\u3019', '\ufe3a', '\ufe5e',
		'\u3011', '\u3017', '\ufe18', '\ufe3c',
		'\u27eb', '\u2984', '\u2986', '\u2988', '\u298a', '\u2996', '\u29db', '\u2e29', '\u300b', '\u300f', '\ufe3e', '\ufe44', '\uff60':
		return ']'
	}
	return c
}
