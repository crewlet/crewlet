package mailcheck

import (
	"math/bits"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/email"
)

const (
	// maxGiven is how much of what an agent read its check is shown: 30 KB, some 8,000
	// tokens. Two hundred would be 65,000, and 150 such emails a day would use up a
	// budget of ten million.
	maxGiven = 30 << 10
	// aroundEach is what one text costs beside its words: the two lines of its fence, the
	// one above it and the empty one behind it.
	aroundEach = 200
	// maxPiece is how large the pieces are that a long text is taken in: a paragraph.
	maxPiece = 512
	// gap stands where a part of a text was left out.
	gap = "\n[...]\n"
)

// Passages are the parts of what an agent read that its email rests on, at most 30 KB of
// them: first where a number, a price, a link or a name of the email stands, then what has
// the most in common with it. Each is one of the texts with the rest left out. All of them
// come back as they are where there is room.
func Passages(text string, given []email.Source) []email.Source {
	return passages(text, given, maxGiven)
}

func passages(text string, given []email.Source, room int) []email.Source {
	size := 0
	for _, s := range given {
		size += len(s.Tool) + len(s.Text) + aroundEach
	}
	if size <= room {
		return given
	}
	pieces := piecesOf(text, given)
	best := make([]*piece, len(pieces)) // those that say the most first
	for i := range pieces {
		best[i] = &pieces[i]
	}
	slices.SortStableFunc(best, func(a, b *piece) int { return b.score - a.score })

	begun := make([]bool, len(given))
	take := func(p *piece) bool {
		cost := p.to - p.from + len(gap)
		if !begun[p.source] {
			cost += len(given[p.source].Tool) + aroundEach + len(gap)
		}
		if !p.taken && cost <= room {
			p.taken, begun[p.source] = true, true
			room -= cost
		}
		return p.taken
	}
	// One place for each number and link, then one for each name, and each of them where
	// the engine saw it before where the agent says that it stands.
	for _, of := range []func(*piece) []string{(*piece).ofNumbers, (*piece).ofNames} {
		placed := map[string]bool{}
		for _, seen := range []bool{true, false} {
			for _, p := range best {
				adds := func(key string) bool { return !placed[key] }
				if given[p.source].Seen == seen && slices.ContainsFunc(of(p), adds) && take(p) {
					for _, key := range of(p) {
						placed[key] = true
					}
				}
			}
		}
	}
	for _, p := range best {
		take(p)
	}
	return joined(given, pieces)
}

// piece is a part of one of the texts, and what of the email stands in it.
type piece struct {
	source int
	span
	numbers, names, words []string // the links are among the numbers
	score                 int
	taken                 bool
}

func (p *piece) ofNumbers() []string { return p.numbers }
func (p *piece) ofNames() []string   { return p.names }

// piecesOf cuts the texts into pieces and says of each how much it has to do with the email.
// What stands in few of them counts for more than what stands in half of them: each time
// that their number can be halved is worth one more.
func piecesOf(text string, given []email.Source) []piece {
	text = plain(text)
	numbers, names, others := known{}, map[string]bool{}, map[string]bool{}
	numbers.add(text)
	for w := range words(text) {
		switch {
		case strings.ContainsFunc(w.key, unicode.IsDigit): // which is among the numbers
		case w.name:
			names[w.key] = true
		case utf8.RuneCountInString(w.key) > 3: // shorter ones stand in every text
			others[w.key] = true
		}
	}
	var pieces []piece
	stands := map[string]int{} // in how many pieces
	for i, s := range given {
		for _, at := range split(s.Text) {
			p, part := piece{source: i, span: at}, plain(unescaped(s.Text[at.from:at.to]))
			stand := known{}
			stand.add(part)
			for key := range stand {
				if numbers[key] {
					p.numbers = append(p.numbers, key)
					stands[key]++
				}
			}
			found := map[string]bool{}
			for w := range words(part) {
				if name := names[w.key]; (name || others[w.key]) && !found[w.key] {
					found[w.key] = true
					stands[w.key]++
					if name {
						p.names = append(p.names, w.key)
					} else {
						p.words = append(p.words, w.key)
					}
				}
			}
			pieces = append(pieces, p)
		}
	}
	for i := range pieces {
		p := &pieces[i]
		for _, keys := range [][]string{p.numbers, p.names, p.words} {
			for _, key := range keys {
				p.score += bits.Len(uint(len(pieces) / stands[key]))
			}
		}
	}
	return pieces
}

// split cuts a text into pieces, between two lines where it can, or between two words.
func split(text string) []span {
	var pieces []span
	for from := 0; from < len(text); {
		to := min(from+maxPiece, len(text))
		if to < len(text) {
			for range utf8.UTFMax - 1 {
				if !utf8.RuneStart(text[to]) {
					to--
				}
			}
			for _, between := range []string{"\n", " ", ","} {
				if at := strings.LastIndex(text[from:to], between); at > 0 {
					to = from + at + len(between)
					break
				}
			}
		}
		pieces = append(pieces, span{from, to})
		from = to
	}
	return pieces
}

// joined are the texts with the pieces that were taken.
func joined(given []email.Source, pieces []piece) []email.Source {
	var shown []email.Source
	for i := 0; i < len(pieces); {
		source, text, end := pieces[i].source, strings.Builder{}, 0
		for ; i < len(pieces) && pieces[i].source == source; i++ {
			if p := pieces[i]; p.taken {
				if p.from > end {
					text.WriteString(gap)
				}
				text.WriteString(given[source].Text[p.from:p.to])
				end = p.to
			}
		}
		if end == 0 {
			continue
		}
		if end < len(given[source].Text) {
			text.WriteString(gap)
		}
		shown = append(shown, email.Source{Tool: given[source].Tool, Text: text.String(), Seen: given[source].Seen})
	}
	return shown
}
