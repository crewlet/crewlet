package mailcheck

import (
	"strings"
	"unicode"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// The signs around a remark of the engine's in a text, those of a reading copy. A text that
// has one, or one that looks like it, has a square bracket there ([plain]).
const (
	markOpen = "\u27e6"
	markShut = "\u27e7"
)

// plain is a text as a question has it. There is no remark in it, since every remark there is
// the engine's, and no control character, which some models refuse a question for. What nobody
// sees is gone too, since it parts a word, a price or a host that a person reads whole.
func plain(text string) string {
	return strings.Map(func(c rune) rune {
		switch {
		case c == '\u27e6' || c == '\u301a':
			return '['
		case c == '\u27e7' || c == '\u301b':
			return ']'
		case mailtext.IsUnseen(c):
			return -1
		case unicode.IsControl(c) && c != '\n' && c != '\t':
			return ' '
		}
		return c
	}, strings.ToValidUTF8(text, "\ufffd"))
}

// unseenIn is how many signs of a text nobody sees, and what those say that are letters: a
// model reads Unicode's tag letters, and no program shows them. What an emoji needs, or an
// alphabet whose letters change where they touch, is not counted.
func unseenIn(text string) (count int, said string) {
	var letters strings.Builder
	var before rune
	for _, c := range text {
		if mailtext.IsUnseen(c) && !mailtext.IsNeeded(before, c) {
			count++
			if letter := c - 0xe0000; ' ' <= letter && letter <= '~' {
				letters.WriteRune(letter)
			}
		}
		before = c
	}
	return count, letters.String()
}

// legible is what a tool answered as a question has it, and the links in the tags of a page.
func legible(text string) (shown string, linked []mailtext.Link) {
	shown, linked = mailtext.Shown(text)
	return plain(shown), linked
}

// span is a part of a text.
type span struct{ from, to int }
