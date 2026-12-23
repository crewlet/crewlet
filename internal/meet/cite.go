package meet

import (
	"strings"
	"unicode"

	"github.com/google/uuid"
)

// citedDigits is how much of a meet's id names it where a line is short: the
// first eight characters, as the dashboard and the agents write one, and how
// the whole id begins.
const citedDigits = 8

// Citations is the meets some words may name, each by the first
// [citedDigits] characters of its id.
type Citations map[string]struct{}

// CitationsIn reads them out of words: every word of exactly [citedDigits]
// hexadecimal digits, a short id alone or the head of a whole one. A commit's
// short id may be one too, and names no meet.
func CitationsIn(words string) Citations {
	out := Citations{}
	for _, word := range strings.FieldsFunc(strings.ToLower(words), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		if len(word) == citedDigits && strings.Trim(word, "0123456789abcdef") == "" {
			out[word] = struct{}{}
		}
	}
	return out
}

// Of reports whether they name meet id.
func (c Citations) Of(id uuid.UUID) bool {
	_, cited := c[id.String()[:citedDigits]]
	return cited
}
