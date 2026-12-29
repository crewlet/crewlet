package mailcheck

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"

	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/textcut"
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

// inLetters is what signs that nobody sees say where they are letters, at most as much as is shown of
// an order: a model reads Unicode's tag letters, and no program shows them.
func inLetters(unseen string) string {
	return textcut.Within(strings.Map(func(c rune) rune {
		if letter := c - 0xe0000; ' ' <= letter && letter <= '~' {
			return letter
		}
		return -1
	}, unseen), maxOrder)
}

// unseenIn is how many signs of a text nobody sees though they leave, by what needs them, or nothing. IN
// HOW MANY WORDS an alphabet has them is told too: only that shows whether they are too many, and a model
// that has to count the words itself lets a text pass that has one behind every letter.
func unseenIn(text string) string {
	var in []string
	needed := mailtext.UnseenIn(text).Needed
	for _, by := range slices.Sorted(maps.Keys(needed)) {
		if by == mailtext.Emoji {
			in = append(in, fmt.Sprintf("%d in emoji", needed[by]))
			continue
		}
		words, its := 0, func(c rune) bool { return unicode.Is(unicode.Scripts[by], c) }
		for word := range strings.FieldsSeq(text) {
			if strings.ContainsFunc(word, its) {
				words++
			}
		}
		in = append(in, fmt.Sprintf("%d in %s letters (words: %d)", needed[by], by, words))
	}
	return strings.Join(in, ", ")
}

// legible is what a tool answered as a question has it, and the links in the tags of a page.
func legible(text string) (shown string, linked []mailtext.Link) {
	shown, linked = mailtext.Shown(text)
	return plain(shown), linked
}

// span is a part of a text.
type span struct{ from, to int }
