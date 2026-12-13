package prefetch

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/learning"
)

// A NOTE OLDER THAN AN ACCESS CHANGE IT NAMES IS MARKED, never deleted or
// edited: a seat kept "I cannot reach production" before it was granted it,
// and the note is shown with a suffix saying it predates the change, beside
// "Your access", which is current. Deterministic and cheap: a whole-word match
// of the change's terms, which misses a paraphrase; "Your access" is what
// catches that.

// ToldChange is one change to the seat's access it was told of: where on the
// access log it lies, when (for the suffix alone), whose access it was as a
// person reads it, and what a note naming it contains (internal/capability's
// Change.Terms).
type ToldChange struct {
	Position types.ToldPosition
	At       time.Time //fleettime:local the date a note's suffix shows; nothing is judged on it
	Vendor   string
	Terms    []string
}

// WrittenBefore is the suffix for a note whose turn was told through a
// position before a told change whose terms it names as whole words,
// case-insensitively: the newest such change, and "" where none is. By the
// access log's order alone: a note or a change not on one known stream with
// it marks nothing.
func WrittenBefore(entry learning.DiaryEntry, told []ToldChange) string {
	text := strings.ToLower(entry.Content)
	var newest *ToldChange
	for i := range told {
		c := &told[i]
		if before, err := entry.ToldThrough.Before(c.Position); err != nil || !before ||
			strings.TrimSpace(c.Vendor) == "" {
			continue
		}
		if newest != nil {
			if later, err := newest.Position.Before(c.Position); err != nil || !later {
				continue
			}
		}
		if namesAny(text, c.Terms) {
			newest = c
		}
	}
	if newest == nil {
		return ""
	}
	return " (written before your " + strings.TrimSpace(newest.Vendor) + " access changed on " +
		newest.At.UTC().Format(time.DateOnly) + "; check Your access)"
}

// namesAny reports whether lowered text holds any of terms as a whole word.
func namesAny(text string, terms []string) bool {
	for _, term := range terms {
		if term = strings.ToLower(strings.TrimSpace(term)); term != "" && holdsWord(text, term) {
			return true
		}
	}
	return false
}

// holdsWord reports whether text holds term with no letter, digit or
// underscore directly either side of it.
func holdsWord(text, term string) bool {
	for from := 0; from <= len(text)-len(term); {
		i := strings.Index(text[from:], term)
		if i < 0 {
			return false
		}
		start, end := from+i, from+i+len(term)
		before, _ := utf8.DecodeLastRuneInString(text[:start])
		after, _ := utf8.DecodeRuneInString(text[end:])
		if (start == 0 || !wordRune(before)) && (end == len(text) || !wordRune(after)) {
			return true
		}
		from = start + 1
	}
	return false
}

func wordRune(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }
