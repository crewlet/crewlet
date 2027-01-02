package mailread

import (
	"cmp"
	"math"
	"strings"
)

// filledArea is how much of what the words in a drawing stand on is its fill. It is nothing where nobody says what
// outline it has.
type filledArea uint8

const (
	noArea   filledArea = iota + 1 // nothing, as of a line or a group
	along                          // nothing either, since WordArt writes along that line
	aside                          // nor here, where the words have a hole or a gap of their own
	someArea                       // nobody knows how much
	wholeArea
)

// under is what the words in a drawing stand on that the color c fills, where behind is what is behind it.
func (c *color) under(area filledArea, behind *color) *color {
	fill := c.on(behind)
	switch {
	case area == wholeArea:
		return fill
	case area == someArea && areApart(fill, behind):
		return &pattern
	}
	return behind
}

// outline is one that a drawing has point by point, as far as that says how much of the drawing it encloses.
type outline struct {
	box     rect     // around all of its points
	points  int      // how many these are
	first   [5]point // and the first of them
	lines   int      // how many lines it has,
	isApart bool     // and whether the next point begins another one
	isBent  bool     // whether any goes otherwise than straight from a point to the next
	isLost  bool     // whether any takes working out
}

// onePage is the frame of a drawing that says none: a page, in parts of which a point has 12,700.
var onePage = rect{right: 595 * 12_700, high: 842 * 12_700}

// add takes the next point of it.
func (o *outline) add(p point) {
	if math.IsNaN(p.x + p.y) {
		o.isLost = true
		return
	}
	if o.points == 0 {
		o.box = nowhere
	}
	if o.points == 0 || o.isApart {
		o.lines, o.isApart = o.lines+1, false
	}
	if o.box = o.box.with(p); o.points < len(o.first) {
		o.first[o.points] = p
	}
	o.points++
}

// isUpright is whether it is an upright rectangle: four corners one after another, and perhaps the first once more.
func (o *outline) isUpright() bool {
	a, b, c, d := o.first[0], o.first[1], o.first[2], o.first[3]
	return (o.points == 4 || o.points == 5 && o.first[4] == a) && o.lines == 1 && !o.isBent &&
		(a.x == b.x && b.y == c.y && c.x == d.x && d.y == a.y || a.y == b.y && b.x == c.x && c.y == d.y && d.x == a.x)
}

// area is how much it encloses of a drawing with this frame. What takes less than a hundredth of its width or its height
// is nothing: of a drawing as large as a page that is no larger than a letter.
func (o *outline) area(frame rect) filledArea {
	part, wide, high := o.box.and(frame), frame.right-frame.left, frame.high-frame.low
	takes := min((part.right-part.left)/wide, (part.high-part.low)/high)
	switch {
	case o.isLost:
		return someArea
	case o.points == 0:
		return noArea
	case frame.isEmpty():
		return someArea
	case takes < 0.01:
		return noArea
	case takes > 0.99 && o.isUpright():
		return wholeArea
	}
	return someArea
}

// drawnArea is that of a shape in this place which the element e draws point by point, where e was begun last (section
// 20.1.9.8 of the format). It can have a million points, so nothing more of it is looked at once it encloses a part.
func (w *officeText) drawnArea(e *officeTag, place rect) filledArea {
	size, all := onePage, noArea
	if place != everywhere {
		size = rect{right: place.right - place.left, high: place.high - place.low}
	}
	var o *outline // of the lines that are read now, or nil where nothing fills them
	var frame rect // in the numbers that they count in
	isShaded := false
	area := func() filledArea { // with them
		if o == nil {
			return all
		}
		own := o.area(frame)
		if own != noArea && isShaded { // in a shade that nobody knows
			return someArea
		}
		return max(all, own)
	}
	w.x.skim(e, func(e *officeTag) (isMore bool) {
		switch {
		case e == nil:
			all = someArea
		case e.name == "path":
			all, o = area(), nil
			frame = rect{right: e.number("w", 0), high: e.number("h", 0)}
			if frame == (rect{}) {
				frame = size
			}
			fill := cmp.Or(e.attr("fill"), "norm")
			if isShaded = fill != "norm"; fill != "none" {
				o = &outline{}
			}
		case o == nil:
		case e.name == "moveTo" || e.name == "close":
			o.isApart = true
		case e.name == "cubicBezTo" || e.name == "quadBezTo":
			o.isBent = true
		case e.name == "arcTo":
			o.isLost = true
		case e.name == "pt": // which can name a number that the shape works out
			o.add(point{e.number("x", math.NaN()), e.number("y", math.NaN())})
			return o.points <= len(o.first) || area() != someArea
		}
		return all != someArea
	})
	return area()
}

// oldCommands are the letters for what comes next in an outline of before 2010 that are two. All others are one.
const oldCommands = " ae al at ar wa wr qx qy qb nf ns "

// oldOutline reads one in that form: such letters, and behind them the numbers of points (section 19.1.2.14 of part 4 of
// the format). One that is left out is 0, and those behind some letters count from the point before them.
func oldOutline(path string) outline {
	var o, filled outline // the second without the lines since the last e, which can say that nothing fills them
	var start, at point
	isFilled := true
	for path = strings.TrimSpace(path); path != ""; {
		letters := 1
		if len(path) > 1 && isAmong(path[:2], oldCommands) {
			letters = 2
		}
		what, numbers := path[:letters], path[letters:]
		if next := strings.IndexFunc(numbers, func(c rune) bool { return c >= 'a' && c <= 'z' }); next >= 0 {
			numbers = numbers[:next]
		}
		path = path[letters+len(numbers):]
		switch what {
		case "m", "t":
			o.isApart = true
			at = o.follow(numbers, at, what == "t", 1)
			start = at
		case "l", "r":
			at = o.follow(numbers, at, what == "r", 1)
		case "c", "v", "qx", "qy", "qb":
			o.isBent = true
			at = o.follow(numbers, at, what == "v", 3)
		case "x":
			at, o.isApart = start, true
		case "nf":
			isFilled = false
		case "ns": // no line
		case "e":
			if !isFilled {
				o = filled
			}
			filled, isFilled = o, true
		default: // an arc, or what this package doesn't know
			o.isLost = true
		}
	}
	if !isFilled {
		return filled
	}
	return o
}

// follow takes the points that some numbers say, and returns the last. Where isNear is set each counts from where the one
// before it ended, which is every point of a line, and every third one of a curve.
func (o *outline) follow(numbers string, at point, isNear bool, each int) point {
	if strings.TrimSpace(numbers) == "" {
		return at
	}
	var from, p point
	if isNear {
		from = at
	}
	n := 0
	for part := range strings.SplitSeq(numbers, ",") {
		words := strings.Fields(part)
		if len(words) == 0 {
			words = []string{"0"}
		}
		for _, word := range words {
			if n++; n%2 == 1 {
				p.x = from.x + numberOr(word, math.NaN())
				continue
			}
			p.y = from.y + numberOr(word, math.NaN())
			if o.add(p); isNear && n%(2*each) == 0 {
				from = p
			}
		}
	}
	o.isLost = o.isLost || n%2 == 1
	return p
}

// reach takes points that are said by lengths. What a length is that says no unit its group says, so that takes working
// out.
func (o *outline) reach(lengths string) {
	var p point
	n := 0
	for word := range strings.FieldsFuncSeq(lengths, func(c rune) bool { return c == ',' || c <= ' ' }) {
		v := lengthIn(oldUnits.Replace(word), 12_700, math.NaN())
		if numberOr(word, 0) != 0 {
			v = math.NaN()
		}
		if n++; n%2 == 1 {
			p.x = v
			continue
		}
		p.y = v
		o.add(p)
	}
	o.isLost = o.isLost || n == 0 || n%2 == 1 // the usual ones have no unit either
}
