package mailcheck

import (
	"fmt"
	"math/bits"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/email"
)

const (
	// maxGiven is how much of what an agent read its check is shown: 30 KB, some 8,000
	// tokens. Two hundred would be 65,000, and 150 such emails a day would use up a
	// budget of ten million.
	maxGiven = 30 << 10
	// maxOrder is how much of an order it is shown, and so what is kept of one: a long message in
	// a chat. What is longer has a document in it.
	maxOrder = 4 << 10
	// aroundEach is what one text costs beside its words: the two lines of its fence, the
	// one above it and the empty one behind it.
	aroundEach = 200
	// maxPiece is how large the pieces are that a long text is taken in: a paragraph.
	maxPiece = 512
	// gap stands where a part of a text was left out.
	gap = "\n[...]\n"
	// leftOut stands for the texts of which nothing is shown, behind the others.
	leftOut = "%d more texts were read, and nothing of them stands here."
)

// Passages are the parts of what an agent read that the check of its email is shown, at most
// 30 KB of them: the best piece of each text that the engine saw, a place for each number,
// price, link and name of the email, and then what has the most in common with it. Each is one
// of the texts with the rest left out. All of them come back as they are where there is room.
//
// Whatever is saved of them is all that the check will know. So where nothing of a text had
// room, one more stands behind the others, seen and without a tool, that says how many those are.
func Passages(text string, given []email.Source) []email.Source {
	return passages(text, given, maxGiven)
}

// counted are the texts that Passages gave, and how many more were read.
func counted(given []email.Source) (shown []email.Source, more int) {
	if last := len(given) - 1; last >= 0 && given[last].Seen && given[last].Tool == "" {
		if n, err := fmt.Sscanf(given[last].Text, leftOut, &more); n == 1 && err == nil {
			return given[:last], more
		}
	}
	return given, 0
}

// WithMore are texts that an agent read, with a word behind them that it read some more, of which
// nobody has anything any more.
func WithMore(given []email.Source, more int) []email.Source {
	if more == 0 {
		return given
	}
	return append(given[:len(given):len(given)], email.Source{Text: fmt.Sprintf(leftOut, more), Seen: true})
}

// Besides are the passages in stored, which [Passages] gave of what an agent had read for an
// earlier email, of whatever is not among given. more is how many texts it had read beside those.
func Besides(given, stored []email.Source) (passages []email.Source, more int) {
	stored, more = counted(stored)
	for _, p := range stored {
		if !slices.ContainsFunc(given, func(s email.Source) bool { return isOf(p, s) }) {
			passages = append(passages, p)
		}
	}
	return passages, more
}

// HasMore is whether something among given was not read yet when stored was put together. That
// holds nothing of some texts, and says how many: where more of given are not in it, one is new.
func HasMore(given, stored []email.Source) bool {
	stored, unread := counted(stored)
	for _, s := range given {
		if s.Text != "" && !slices.ContainsFunc(stored, func(p email.Source) bool { return isOf(p, s) }) {
			unread--
		}
	}
	return unread < 0
}

// isOf is whether p is what [Passages] gave of a text: all of it, or its pieces in their order.
func isOf(p, of email.Source) bool {
	parts, text := strings.Split(p.Text, gap), of.Text
	if p.Tool != of.Tool || p.Seen != of.Seen || len(parts) == 1 {
		return p == of
	}
	last := len(parts) - 1
	if !strings.HasPrefix(text, parts[0]) || !strings.HasSuffix(text, parts[last]) {
		return false
	}
	for _, part := range parts[:last] {
		_, behind, ok := strings.Cut(text, part)
		if !ok {
			return false
		}
		text = behind
	}
	return true
}

func passages(text string, all []email.Source, room int) []email.Source {
	size := 0
	for _, s := range all {
		size += len(s.Tool) + len(s.Text) + aroundEach
	}
	if size <= room {
		return all
	}
	given, more := counted(all)
	pieces := piecesOf(text, given)
	best := make([]*piece, len(pieces)) // those that say the most first
	for i := range pieces {
		best[i] = &pieces[i]
	}
	slices.SortStableFunc(best, func(a, b *piece) int { return b.score - a.score })

	begun := make([]bool, len(given))
	room -= aroundEach + len(leftOut)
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
	// A page that somebody wrote for it has more in common with the email than any other, and
	// would take all the room. So no text has a second piece before each has one.
	for _, p := range best {
		if given[p.source].Seen && !begun[p.source] {
			take(p)
		}
	}
	// One place for each number, link and name, where the engine saw it before where the agent
	// says that it stands.
	placed := map[string]bool{}
	for _, seen := range []bool{true, false} {
		for _, p := range best {
			isNew := func(key string) bool { return !placed[key] }
			if given[p.source].Seen == seen && slices.ContainsFunc(p.places, isNew) && take(p) {
				for _, key := range p.places {
					placed[key] = true
				}
			}
		}
	}
	for _, p := range best {
		take(p)
	}
	shown := joined(given, pieces)
	for i, s := range given {
		if !begun[i] && s.Text != "" {
			more++
		}
	}
	return WithMore(shown, more)
}

// Order is an order as the check of an email that says text is shown it, at most 4 KB, or what its
// agent had said before that. It begins with who asked and for what and ends with what they said
// last, which can take back the rest. So of a long one these two pieces are always there, and of the
// others the places that the email rests on.
func Order(text, order string) string {
	if len(order) <= maxOrder {
		return order
	}
	pieces := split(order)
	first, last := pieces[0].to, pieces[len(pieces)-1].from
	return order[:first] + mostOf(text, order[first:last], maxOrder-first-(len(order)-last)) + order[last:]
}

// Forwarded is what came with the order, as the check of an email that says text is given it to
// compare: at most 30 KB, as of what the agent read.
func Forwarded(text, words string) string { return mostOf(text, words, maxGiven) }

// mostOf is as much of words as has room, first the places that an email which says text rests on.
func mostOf(text, words string, room int) string {
	most := ""
	for _, p := range passages(text, []email.Source{{Text: words}}, room) {
		most += p.Text
	}
	return most
}

// piece is a part of one of the texts, and what of the email stands in it.
type piece struct {
	source int
	span
	places []string // the numbers, links and names of the email
	words  []string // its other words
	score  int
	taken  bool
}

// piecesOf cuts the texts into pieces and says of each how much it has to do with the email.
// What stands in few of them counts for more than what stands in half of them: each time
// that their number can be halved is worth one more.
func piecesOf(text string, given []email.Source) []piece {
	text = plain(text)
	numbers, isName := knownIn(text), map[string]bool{} // of its words
	for w := range terms(text) {
		isName[w.key] = isName[w.key] || w.name
	}
	var pieces []piece
	stands := map[string]int{} // in how many pieces
	for i, s := range given {
		for _, at := range split(s.Text) {
			p, stand := piece{source: i, span: at}, numbers.within()
			part, linked := legible(s.Text[at.from:at.to])
			stand.add(part)
			stand.addLinks(linked)
			for key := range stand.keys {
				p.places = append(p.places, key)
			}
			found := map[string]bool{}
			for w := range terms(part) {
				name, asked := isName[w.key]
				if !asked || found[w.key] {
					continue
				}
				if found[w.key] = true; name {
					p.places = append(p.places, w.key)
				} else {
					p.words = append(p.words, w.key)
				}
			}
			for _, key := range slices.Concat(p.places, p.words) {
				stands[key]++
			}
			pieces = append(pieces, p)
		}
	}
	for i := range pieces {
		p := &pieces[i]
		for _, key := range slices.Concat(p.places, p.words) {
			p.score += bits.Len(uint(len(pieces) / stands[key]))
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
