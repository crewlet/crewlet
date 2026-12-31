package mailcheck

import (
	"fmt"
	"hash/maphash"
	"iter"
	"maps"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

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

// beginnings are the links that a longer one begins with, each by its digest and how long its key is, and last
// that one itself. Another may end before a sign that parts it from what comes next, as the comma in a line of
// a table does, and before a word of another script that touches it, as in Korean. Before / ? # & and a port
// the address itself goes on.
//
// One digest grows with them, or a link of nothing but commas would cost the square of its length.
func beginnings(key string) iter.Seq2[uint64, int] {
	return func(yield func(uint64, int) bool) {
		var digest maphash.Hash
		digest.SetSeed(digests)
		written, hasPath, before := 0, false, '/'
		for at, c := range key {
			parts := strings.ContainsRune("!'()*,;[]", c) ||
				c == ':' && (hasPath || at+1 < len(key) && (key[at+1] < '0' || '9' < key[at+1])) ||
				c >= utf8.RuneSelf && before < utf8.RuneSelf && !strings.ContainsRune("/?#&=", before)
			hasPath, before = hasPath || c == '/', c
			if !parts {
				continue
			}
			end := len(strings.TrimRight(key[:at], "/")) // as a [mailtext.Link].Key ends
			digest.WriteString(key[written:end])
			if written = end; !yield(digest.Sum64(), end) {
				return
			}
		}
		digest.WriteString(key[written:])
		yield(digest.Sum64(), len(key))
	}
}

// span is a part of a text.
type span struct{ from, to int }
