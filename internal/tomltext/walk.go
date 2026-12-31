package tomltext

import "strings"

// walk is where [measure] stands in a text.
type walk struct {
	measured
	line int
	// table is what a line's key goes into: the last header's table, the text's own before the first.
	table place
	// at is the key or the list place at hand.
	at place
	// open is the lists and inline tables round it, the innermost last.
	open []within
	// naming is where a name may stand: in a header, and in a key up to its `=`.
	naming, header bool
}

// lineEnds is a statement's end, but where a list or an inline table goes on.
func (w *walk) lineEnds() {
	if len(w.open) > 0 {
		return
	}
	if w.header {
		w.table = w.at
	}
	w.at, w.naming, w.header = w.table, true, false
}

// name is one name of a key or a header, n bytes of the text.
func (w *walk) name(n int) {
	w.at.levels++
	w.at.path += n + 1
	w.counts()
}

// opens is a list or an inline table that begins where a value stands. A list's places are a level each; an inline
// table's keys are levels of their own.
func (w *walk) opens(table bool) {
	if !table {
		w.at.levels++
	}
	w.open = append(w.open, within{w.at, table})
	w.naming = table
	w.counts()
}

// closes is the end of the innermost. Only a comma, the end of the one round it or the line's may follow, each of which says
// where it stands.
func (w *walk) closes() {
	if len(w.open) > 0 {
		w.open = w.open[:len(w.open)-1]
	}
}

// next is the comma between two of the innermost.
func (w *walk) next() {
	if len(w.open) > 0 {
		in := w.open[len(w.open)-1]
		w.at, w.naming = in.place, in.table
		w.cost += itemCost
	}
}

// counts adds what the library allocates for the entry that has come to stand at w.at.
func (w *walk) counts() {
	w.levels = max(w.levels, w.at.levels)
	w.cost += entryCost + levelCost*w.at.levels + pathCost*w.at.path
}

// bare reports whether c may stand in a name without quotes.
func bare(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-'
}

// stringEnd is where the string at i ends, the text's end where it does not. No name begins with three quotes: the library
// stops there.
func stringEnd(text string, i int) int {
	quote, three := text[i], `'''`
	escapes := quote == '"'
	if escapes {
		three = `"""`
	}
	if strings.HasPrefix(text[i:], three) {
		for j := i + 3; j < len(text); j++ {
			switch {
			case escapes && text[j] == '\\':
				j++
			case strings.HasPrefix(text[j:], three):
				// UP TO TWO QUOTES of its own may stand before the three that end it.
				for j += 3; j < len(text) && text[j] == quote; j++ {
				}
				return j
			}
		}
		return len(text)
	}
	for j := i + 1; j < len(text); j++ {
		switch {
		case escapes && text[j] == '\\':
			j++
		case text[j] == quote:
			return j + 1
		case text[j] == '\n': // no string goes past its line: the library stops there
			return j
		}
	}
	return len(text)
}
