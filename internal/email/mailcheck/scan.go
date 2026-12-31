package mailcheck

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"

	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/unseen"
)

// The signs around a remark of the engine's in a text, those of a reading copy. [plain] leaves none of
// them in a text.
const (
	markOpen = mailtext.MarkOpen
	markShut = mailtext.MarkShut
)

// plain is a text as a question has it. There is no remark in it, since every remark there is
// the engine's, and no control character, which some models refuse a question for. What nobody
// sees is gone too, since it parts a word, a price or a host that a person reads whole.
func plain(text string) string {
	return mailtext.WithoutMarks(strings.Map(func(c rune) rune {
		switch {
		case unseen.Is(c):
			return -1
		case unicode.IsControl(c) && c != '\n' && c != '\t':
			return ' '
		}
		return c
	}, strings.ToValidUTF8(text, "\ufffd")))
}

// unseenIn is how many signs of a text nobody sees though they leave, by what needs them, or nothing. IN
// HOW MANY WORDS an alphabet has them is told too: only that shows whether they are too many, and a model
// that has to count the words itself lets a text pass that has one behind every letter.
func unseenIn(text string) string {
	var in []string
	needed := unseen.In(text).Needed
	for _, by := range slices.Sorted(maps.Keys(needed)) {
		if by == unseen.Emoji {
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
