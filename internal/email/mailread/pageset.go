package mailread

import (
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/pagecharset"
)

// setOf is the character set in which a page is read whose header names the set header, or none.
//
// It counts a page that another program may read in another set, and so with other words: one with
// a name for its set that browsers don't go by, and one that has letters and no name for theirs. A
// set that only mail programs know is better than a guess.
func (r *reader) setOf(header string, page []byte) string {
	found := pagecharset.Find(header, page)
	isGuess := !found.Named && !utf8.Valid(page)
	if found.Other != "" || isGuess {
		r.sign(SignUnknownSet, 1, r.name(found.Other, maxName))
	}
	if pagecharset.Known(header) == found.Set || isGuess && header != "" && mailtext.Knows(header) {
		return header // as it is written, since us-ascii is two sets ([mailtext.Decode])
	}
	return found.Set
}
