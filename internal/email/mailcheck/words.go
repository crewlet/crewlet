package mailcheck

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// word is a word of a text.
type word struct {
	span
	key string // what two spellings of one word have in common
	// halves is how much of a word it is. A script that puts no space between words has
	// each of its signs here as half of one: a word of Chinese or Japanese has about two.
	halves int
	// name is whether it is written with a capital that no beginning sentence gave it.
	name bool
}

// unspaced is whether a sign belongs to a script that puts no space between words. Thai is
// the first of them in Unicode.
func unspaced(c rune) bool {
	return c >= 0x0e00 && unicode.In(c, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar)
}

// words are the words of a text. Whatever stands between them is no part of one, so two
// texts have the same words whatever their lines, quotes and stops are.
func words(text string) []word {
	var found []word
	begins := true // whether a sentence does
	for at := 0; at < len(text); {
		c, size := utf8.DecodeRuneInString(text[at:])
		if !unicode.IsLetter(c) && !unicode.IsDigit(c) {
			begins = begins || c == '.' || c == '!' || c == '?' || c == ':' || c == '\n'
			at += size
			continue
		}
		w := word{span: span{at, at + size}, halves: 2, name: unicode.IsUpper(c) && !begins}
		if unspaced(c) {
			w.halves = 1
		}
		for w.to < len(text) {
			next, more := utf8.DecodeRuneInString(text[w.to:])
			if !unicode.IsMark(next) && (w.halves == 1 || !unicode.IsLetter(next) && !unicode.IsDigit(next) || unspaced(next)) {
				break
			}
			w.to += more
		}
		w.key = strings.ToLower(norm.NFKC.String(text[at:w.to]))
		found = append(found, w)
		begins, at = false, w.to
	}
	return found
}
