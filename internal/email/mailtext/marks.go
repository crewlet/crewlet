package mailtext

// MarkOpen and MarkShut stand around what the engine itself says in a text that others wrote: a copy
// of an email, a question about one. ONLY THE ENGINE WRITES THEM. What a stranger wrote is [Unmarked]
// first, so nothing in it passes for a remark of the engine's.
const (
	MarkOpen = "\u27e6"
	MarkShut = "\u27e7"
)

// Unmarked is c as it stands in a stranger's text: a square bracket for either mark, and for the two
// signs that look like them.
func Unmarked(c rune) rune {
	switch c {
	case '\u27e6', '\u301a':
		return '['
	case '\u27e7', '\u301b':
		return ']'
	}
	return c
}
