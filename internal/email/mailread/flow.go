package mailread

import (
	"math"
	"strings"
)

// flow is how far down its page the next line stands, as far as margins of less than nothing can move that out of sight.
// The heights are guesses, and rather too large than too small: a text that is called hidden is seen by nobody.
type flow struct {
	at         float64   // where what was written so far ends,
	more, less float64   // and how far the margins since then move what comes next down and up
	boxes      []float64 // where each box around it begins, the outermost first,
	tops       int       // but for so many at the end of them, which begin where the next line does
	lines      lines     // those on which a text goes on
	rough      bool      // whether something stood there that can be higher than it says, as a table or a field
	beside     bool      // and whether a box floats there, which can move the lines to the right
}

// lines are those of one block as far as they are written.
type lines struct {
	many float64 // how many there are,
	high float64 // how high all of them are,
	tall float64 // and how high the last is
	full float64 // how long what stands on them is, on one line,
	ends float64 // and how many of them end before they are full
}

const (
	// pageMargin is how far down a page begins.
	pageMargin = 8
	// column is how wide the lines are that the height of a text is guessed by: half of a newsletter.
	column = 300
	// anyHigh is the height of a picture that doesn't say its own.
	anyHigh = 1000
)

// next is where the next line stands.
func (f *flow) next() float64 { return f.at + f.more + f.less }

// margin moves it. Of several margins with nothing between them the largest counts, and the one of the least (CSS 2,
// section 8.3.1).
func (f *flow) margin(size float64) { f.more, f.less = max(f.more, size), min(f.less, size) }

// fill has something stand there. No margin behind it moves the boxes that it stands in.
func (f *flow) fill(high float64) {
	f.at, f.more, f.less, f.lines = f.next(), 0, 0, lines{}
	for ; f.tops > 0; f.tops-- {
		f.boxes[len(f.boxes)-f.tops] = f.at
	}
	f.at += high
}

// begin has a box begin there.
func (f *flow) begin(b *box) {
	f.lines = lines{}
	if b.item {
		f.fill(0)
	}
	f.margin(b.top)
	f.boxes, f.tops = append(f.boxes, 0), f.tops+1
	if above := b.sides[sideTop].wide(); b.apart || above > 0 {
		f.fill(above)
	}
}

// end has the last box end. It is never lower than nothing, whatever the margins in it are, but they go on behind it where
// nothing keeps them apart from its own.
func (f *flow) end(b *box) {
	f.lines = lines{}
	last := len(f.boxes) - 1
	low := b.least > 0 && (f.tops > 0 || f.at < f.boxes[last]+b.least) // whether it is higher than what stands in it
	if below := b.sides[sideBottom].wide(); b.apart || b.high > 0 || below > 0 || low {
		f.fill(below)
	}
	if f.tops > 0 {
		f.boxes, f.tops = f.boxes[:last], f.tops-1
	} else {
		f.boxes, f.at = f.boxes[:last], max(f.at, f.boxes[last]+max(b.high, b.least))
	}
	f.margin(b.bottom)
}

// lineHigh is how high a line is at least that a text stands on which looks like l.
func (l *look) lineHigh() float64 { return max(l.line.in(l.size, l.size), l.size) * max(1, l.scale) }

// with is how they are at most with a text on them that looks like l.
func (s lines) with(text string, l *look) lines {
	wide := column / max(1, l.scale)
	if l.wide >= 0 {
		wide = min(wide, l.wide)
	}
	wide = max(l.size, wide-2*l.size) // what has no room there any more goes on the next
	s.full += float64(l.lengthOf(text)) * (0.6*l.size + max(0, l.letters, l.words))
	if l.kept {
		s.ends += float64(strings.Count(text, "\n"))
	}
	before, line := s.many, l.lineHigh()
	s.many = math.Ceil(s.full/wide) + s.ends
	s.high += (s.many - before) * line
	if before > 0 { // the last one can go on with this text
		s.high += max(0, line-s.tall)
	}
	s.tall = max(s.tall, line)
	return s
}
