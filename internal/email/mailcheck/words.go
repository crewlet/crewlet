package mailcheck

import (
	"iter"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// word is a word of a text.
type word struct {
	span
	key string // what two spellings of one word have in common
	// halves is how much of a word it is. A script that puts no space between words has
	// each of its signs here as half of one: a word of Chinese or Japanese has about two.
	halves int
	name   bool // whether it is written with a capital, as a name is
}

// words are the words of a text, one after the other. Whatever stands between them is no part
// of one, so two texts have the same words whatever their lines, quotes and stops are.
func words(text string) iter.Seq[word] {
	return func(yield func(word) bool) {
		for at := 0; at < len(text); {
			c, size := utf8.DecodeRuneInString(text[at:])
			if !unicode.IsLetter(c) && !unicode.IsDigit(c) {
				at += size
				continue
			}
			w := word{span: span{at, at + size}, halves: 2, name: unicode.IsUpper(c)}
			if mailtext.Unspaced(c) {
				w.halves = 1
			}
			for w.to < len(text) {
				next, more := utf8.DecodeRuneInString(text[w.to:])
				if !unicode.IsMark(next) && (w.halves == 1 || !unicode.IsLetter(next) && !unicode.IsDigit(next) || mailtext.Unspaced(next)) {
					break
				}
				w.to += more
			}
			w.key = strings.ToLower(norm.NFKC.String(text[at:w.to]))
			if !yield(w) {
				return
			}
			at = w.to
		}
	}
}

// terms are the words of a text by which a part of another one is known again. One sign of a
// script without spaces stands in every text, so there each two neighbours are a word.
func terms(text string) iter.Seq[word] {
	return func(yield func(word) bool) {
		var before word
		for w := range words(text) {
			term := w
			if w.halves == 1 {
				term = word{span: span{before.from, w.to}, key: before.key + w.key}
			}
			if (w.halves == 2 || before.halves == 1 && before.to == w.from) && !yield(term) {
				return
			}
			before = w
		}
	}
}
