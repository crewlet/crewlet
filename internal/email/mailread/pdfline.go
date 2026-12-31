package mailread

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"unicode"
)

// A page of a PDF has no lines, only pieces of text at places, in the order that its writer
// painted them in. That is most often the order to read them in, so it is kept. What
// stands beside another on one height is put on one line with it, since programs that fill
// a form paint its labels first and what belongs behind them later.

// How text stands on a page, in parts of the size of its letters where nothing else is said. No
// file says any of it. These were tried on the 1,135 files that pdf.js is tested with.
const (
	// smallGap is how far apart two pieces of text stand that have a blank between them, and
	// wideGap from where on they are two cells of a row. A blank is 0.25 to 0.33 wide, and 0.2
	// where a line is pressed together.
	smallGap, wideGap = 0.17, 2.5
	// maxPDFSpaced is the room between two letters from which on each stands by itself, as in a
	// word that is spread over the boxes of a form: a blank is no wider.
	maxPDFSpaced = 0.3
	// sameWay is the cosine of how far two pieces of one line may be turned against each other: 8
	// degrees, which is less than from one letter to the next around a stamp.
	sameWay = 0.99
	// sameRow is how much higher one text may stand than another in the same row, whose letters
	// are smaller or whose cell is a little lower.
	sameRow = 0.3
	// nextLine is how far below a line the next one of its block stands: the usual one is 1.2, and
	// double spacing 2.
	nextLine = 2.2
	// sameSize is how much larger the letters of a block may be than others in it.
	sameSize = 1.3
	// proseLetters and proseWidth tell text that goes on from line to line from a column of a
	// table: how many letters a line has, and how much of the widest one's width.
	proseLetters, proseWidth = 20, 0.7
	// ofRow is how many of a block's lines have to stand beside another one before it is taken for
	// a column of that: the last row of a table may be of one cell.
	ofRow = 0.8
	// scanned is how much of a page a picture takes that a scanner made of all of it. The text
	// that a program read off it is then nearly all that the page has: nine letters in ten.
	scanned = 0.5
)

// pdfLine is a line of a page: the runs that stand beside one another.
type pdfLine struct {
	runs       []int   // by where they stand along the line
	last       int     // which of them was added last, by its place in runs
	along      point   // the direction that the line goes in
	start, end float64 // how far along it begins and ends
	level      float64 // how far across it stands, higher ones above
	size       float64 // of its largest letters
	letters    int
	block      int  // which of the blocks of lines it belongs to
	prose      bool // whether that block is text that goes on from line to line
	joined     bool // whether its runs were put on another line
}

func (p point) along(way point) float64  { return p.x*way.x + p.y*way.y }
func (p point) across(way point) float64 { return p.y*way.x - p.x*way.y }

// span is from where to where a run goes along a line.
func (r *pdfRun) span(way point) (start, end float64) {
	a, b := r.from.along(way), r.to.along(way)
	return min(a, b), max(a, b)
}

// lines puts the runs of a page on lines.
func (p *pdfPage) lines() []*pdfLine {
	var lines []*pdfLine
	var line *pdfLine
	painted := map[pdfPaintedAt]int{}
	for i := range p.runs {
		if !p.f.r.spend(20) {
			return nil
		}
		run := &p.runs[i]
		if p.isCopy(run, i, painted) {
			continue
		}
		if line == nil || !p.add(line, i) {
			line = &pdfLine{along: run.along, level: run.from.across(run.along), size: run.size, letters: run.letters, runs: []int{i}}
			line.start, line.end = run.span(run.along)
			lines = append(lines, line)
		}
	}
	return p.joinRows(lines)
}

// pdfPaintedAt is a text of one size at a place, whose pitch is an eighth of that size.
type pdfPaintedAt struct {
	text     string
	size     float64
	row, col int64
}

// isCopy is whether a run was painted already, and is again a little beside it, which is how
// some programs write bold letters. Of two of which one is hidden the other counts. painted holds
// the runs so far, to which this one, which is number i, is added.
func (p *pdfPage) isCopy(run *pdfRun, i int, painted map[pdfPaintedAt]int) bool {
	start, end := run.span(run.along)
	pitch := run.size / 8
	near := min(pitch, (end-start)/2) // the next l of hello is as far away as one is wide
	at := pdfPaintedAt{run.text, run.size, int64(run.from.y / pitch), int64(run.from.x / pitch)}
	p.f.r.spend(workKept)
	for next := range 9 {
		beside := at
		beside.row, beside.col = at.row+int64(next/3-1), at.col+int64(next%3-1)
		n, ok := painted[beside]
		if !ok {
			continue
		}
		if was := &p.runs[n]; math.Hypot(was.from.x-run.from.x, was.from.y-run.from.y) <= near {
			if was.way != "" {
				was.way = run.way
			}
			return true
		}
	}
	painted[at] = i
	return false
}

// add puts a run on a line, if it stands on it and beside what is there.
func (p *pdfPage) add(l *pdfLine, i int) bool {
	run := &p.runs[i]
	start, end := run.span(l.along)
	size := max(l.size, run.size)
	if run.along.along(l.along) < sameWay || math.Abs(run.from.across(l.along)-l.level) > size/2 {
		return false
	}
	at := l.last
	from, to := p.runs[l.runs[at]].span(l.along)
	switch {
	case start >= to-size && (at+1 == len(l.runs) || p.startOf(l, at+1) >= end-size/2): // right behind the last one
		at++
	case end <= from+size/2 && (at == 0 || p.endOf(l, at-1) <= start+size/2): // or right before it
	default:
		at, _ = slices.BinarySearchFunc(l.runs, start, func(i int, start float64) int {
			if from, _ := p.runs[i].span(l.along); from < start {
				return -1
			}
			return 1
		})
		if at > 0 && p.endOf(l, at-1) > start+size/2 || at < len(l.runs) && p.startOf(l, at) < end-size/2 {
			return false // it stands on another
		}
	}
	p.f.r.spend((len(l.runs) - at) / 8)
	l.runs = slices.Insert(l.runs, at, i)
	l.last = at
	l.start, l.end, l.size = min(l.start, start), max(l.end, end), size
	l.letters += run.letters
	return true
}

func (p *pdfPage) startOf(l *pdfLine, at int) float64 {
	start, _ := p.runs[l.runs[at]].span(l.along)
	return start
}

func (p *pdfPage) endOf(l *pdfLine, at int) float64 {
	_, end := p.runs[l.runs[at]].span(l.along)
	return end
}

// joinRows puts a column of short lines, such as prices, beside the lines on the same
// height that were painted before it. Lines of two columns of prose stay apart.
func (p *pdfPage) joinRows(lines []*pdfLine) []*pdfLine {
	blocks := blocksOf(lines)
	byLevel := slices.Clone(lines)
	slices.SortStableFunc(byLevel, func(a, b *pdfLine) int { return cmp.Compare(b.level, a.level) })
	place := make(map[*pdfLine]int, len(lines))
	for i, l := range byLevel {
		place[l] = i
	}
	for n, block := range blocks {
		if block[0].prose {
			continue
		}
		partners := make([]*pdfLine, len(block))
		found := 0
		for i, l := range block {
			partners[i] = p.partner(l, byLevel, place[l])
			if partners[i] != nil && partners[i].block < n && (!partners[i].prose || len(block) >= 3) {
				found++
			} else {
				partners[i] = nil
			}
		}
		if float64(found) < ofRow*float64(len(block)) {
			continue
		}
		for i, l := range block {
			if to := partners[i]; to != nil {
				p.join(to, l)
				l.joined = true
			}
		}
	}
	return slices.DeleteFunc(lines, func(l *pdfLine) bool { return l.joined })
}

// blocksOf parts lines in blocks of ones that stand right below one another, and says
// which of them are prose: lines of some length that fill most of their width.
func blocksOf(lines []*pdfLine) (blocks [][]*pdfLine) {
	for i, l := range lines {
		if i > 0 && l.isBelow(lines[i-1]) {
			blocks[len(blocks)-1] = append(blocks[len(blocks)-1], l)
		} else {
			blocks = append(blocks, []*pdfLine{l})
		}
		l.block = len(blocks) - 1
	}
	for _, block := range blocks {
		letters, width, widest := 0, 0.0, 0.0
		for _, l := range block {
			letters += l.letters
			width += l.end - l.start
			widest = max(widest, l.end-l.start)
		}
		n := len(block)
		prose := n >= 3 && letters >= proseLetters*n && width >= proseWidth*widest*float64(n)
		for _, l := range block {
			l.prose = prose
		}
	}
	return blocks
}

// isBelow is whether a line is the next one below another, in letters of the same size.
func (l *pdfLine) isBelow(other *pdfLine) bool {
	down := other.level - l.level
	return l.along.along(other.along) > sameWay && 0 < down && down < nextLine*l.size &&
		l.size < sameSize*other.size && other.size < sameSize*l.size && l.start < other.end && other.start < l.end
}

// partner is the line painted first of those that stand beside a line on the same height.
func (p *pdfPage) partner(l *pdfLine, byLevel []*pdfLine, at int) (first *pdfLine) {
	look := func(i int) bool {
		o := byLevel[i]
		if !p.f.r.spend(2) {
			return false
		}
		if math.Abs(o.level-l.level) > sameRow*min(l.size, o.size) {
			return math.Abs(o.level-l.level) <= l.size
		}
		if o != l && !o.joined && o.along.along(l.along) > sameWay && (o.end <= l.start || l.end <= o.start) &&
			(first == nil || o.block < first.block) {
			first = o
		}
		return true
	}
	for i := at - 1; i >= 0 && look(i); i-- {
	}
	for i := at + 1; i < len(byLevel) && look(i); i++ {
	}
	return first
}

// join puts the runs of one line on another.
func (p *pdfPage) join(to, l *pdfLine) {
	to.runs = append(to.runs, l.runs...)
	if !p.f.r.spend(10 * len(to.runs)) {
		return
	}
	slices.SortStableFunc(to.runs, func(a, b int) int {
		from, _ := p.runs[a].span(to.along)
		other, _ := p.runs[b].span(to.along)
		return cmp.Compare(from, other)
	})
	to.start, to.end, to.size = min(to.start, l.start), max(to.end, l.end), max(to.size, l.size)
	to.letters += l.letters
}

// asRead is a line that was gathered from left to right, as its letters stand on the page,
// in the order that they are read in. Words from right to left stand in it backwards, and in
// a line that goes so itself the words do too, but not the numbers and the Latin words.
func asRead(line string) string {
	left, right := 0, 0
	signs := []rune(line)
	for _, c := range signs {
		if isLeftwardLetter(c) {
			left++
		} else if unicode.IsLetter(c) {
			right++
		}
	}
	if left == 0 {
		return line
	}
	is := isLeftwardLetter // in a line from left to right the words that are to be turned
	if left > right {
		slices.Reverse(signs)
		for i, c := range signs {
			signs[i] = mirrored(c)
		}
		is = func(c rune) bool { return !isLeftwardLetter(c) && (unicode.IsLetter(c) || unicode.IsDigit(c)) }
	}
	for i := 0; i < len(signs); i++ {
		if !is(signs[i]) {
			continue
		}
		end := i + 1
		for j := i + 1; j < len(signs) && (is(signs[j]) || strings.ContainsRune(" .,:/-_@+'\u00a0", signs[j]) || unicode.IsMark(signs[j])); j++ {
			if is(signs[j]) || unicode.IsMark(signs[j]) {
				end = j + 1
			}
		}
		slices.Reverse(signs[i:end])
		i = end
	}
	return string(signs)
}

// mirrored is a bracket as it is in a line that goes the other way.
func mirrored(c rune) rune {
	const pairs = "()[]{}<>\u00ab\u00bb\u2039\u203a"
	signs := []rune(pairs)
	if i := slices.Index(signs, c); i >= 0 {
		return signs[i^1]
	}
	return c
}
