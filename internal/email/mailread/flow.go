package mailread

import "math"

// flow is how far down its page the next line stands, as far as margins of less than nothing can move that out of sight.
// The heights are guesses, and rather too large than too small: a text that is called hidden is seen by nobody.
type flow struct {
	at         float64   // where what was written so far ends,
	more, less float64   // and how far the margins since then move what comes next down and up
	boxes      []float64 // where each box around it begins, the outermost first,
	tops       int       // but for so many at the end of them, which begin where the next line does
}

const (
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
	f.at, f.more, f.less = f.next(), 0, 0
	for ; f.tops > 0; f.tops-- {
		f.boxes[len(f.boxes)-f.tops] = f.at
	}
	f.at += high
}

// begin has a box begin there.
func (f *flow) begin(b *box) {
	if b.item {
		f.fill(0)
	}
	f.margin(b.top)
	f.boxes, f.tops = append(f.boxes, 0), f.tops+1
	if b.apart || b.pad > 0 {
		f.fill(b.pad)
	}
}

// end has the last box end. It is never lower than nothing, whatever the margins in it are, but they go on behind it where
// nothing keeps them apart from its own.
func (f *flow) end(b *box) {
	if b.apart || b.high > 0 || b.floor > 0 {
		f.fill(b.floor)
	}
	if last := len(f.boxes) - 1; f.tops > 0 {
		f.boxes, f.tops = f.boxes[:last], f.tops-1
	} else {
		f.boxes, f.at = f.boxes[:last], max(f.at, f.boxes[last]+b.high)
	}
	f.margin(b.bottom)
}

// takes is how much of the height of a page a text needs that looks like l, at most.
func (l *look) takes(letters, lines int) float64 {
	return l.line.in(l.size, l.size) * (float64(lines) + math.Ceil(float64(letters)*l.size/2/column))
}
