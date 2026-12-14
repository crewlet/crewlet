package browser

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// HandBackResult is what a person says of what they did with a seat's browser
// as they hand it back, a closed list: the engine tells the model it as their
// word, never as what happened.
type HandBackResult string

// The results a person hands a seat's browser back with.
const (
	// HandBackDone is a person saying they did what they took it for.
	HandBackDone HandBackResult = "done"
	// HandBackCouldnt is a person saying they could not.
	HandBackCouldnt HandBackResult = "couldnt"
)

// HandBackResults is every result a person hands a seat's browser back with.
func HandBackResults() []HandBackResult { return []HandBackResult{HandBackDone, HandBackCouldnt} }

// Valid reports whether this build knows r.
func (r HandBackResult) Valid() bool { return slices.Contains(HandBackResults(), r) }

// Said is what a person said they did, as the engine's words to the model and
// to a run's reviewer attribute it to them after "saying they": their word,
// never what happened. Empty for a result this build does not know, which
// they are told as no more than a hand-back.
func (r HandBackResult) Said() string {
	switch r {
	case HandBackDone:
		return "did what they took it for"
	case HandBackCouldnt:
		return "could not do what they took it for"
	}
	return ""
}

// MaxNoteChars bounds the note a person hands a seat's browser back with, in
// characters: a few sentences, what they did and what the agent should know
// next. The words of the hold's end carry it to the box, whose bound is
// [MaxHoldWordsBytes]: 500 characters of four bytes each, 2,000 bytes, beside
// the end's sentence and the note's fence, stay under it.
const MaxNoteChars = 500

// NoteOf is a person's note as a hand-back carries it: every C0 and C1 control
// character stripped but the line feed, which keeps their lines, and whether
// what is left is within [MaxNoteChars] characters. A carriage return is
// stripped too, so a note written with CRLF line ends keeps them as LF.
func NoteOf(raw string) (string, bool) {
	note := strings.Map(func(r rune) rune {
		if r != '\n' && unicode.IsControl(r) {
			return -1
		}
		return r
	}, raw)
	return note, utf8.RuneCountInString(note) <= MaxNoteChars
}
