package mailread

import (
	"math"
	"slices"
	"strconv"
	"strings"
)

// look is how a text looks that stands in an element, as far as that decides whether a
// person sees it.
type look struct {
	way     SignKind // why nobody sees it whatever it says itself, or nothing
	unseen  bool     // visibility, which an element further in can take back
	ink     color    // of the letters
	filled  bool     // whether that is a fill, which counts for more than a color
	cover   float64  // how much of the ink is there, by the opacity of all around it
	ground  color    // what is behind the letters
	unknown bool     // or whether that is a gradient, which has many colors
	cut     bool     // and whether the letters are cut out of it, and show without ink
	size    float64  // of the letters, in pixels
	x, y    float64  // how far it was moved from where it would stand
	indent  float64  // and how far the first line is of each block in it
	kept    bool     // whether lines and blanks stay as they are written
	left    bool     // whether its direction is from right to left,
	turned  bool     // and whether each letter is made to follow that one
}

// The bounds of what a person sees.
const (
	// tiny is the size of letters that nobody reads: a pixel or two.
	tiny = 2
	// faint is how much of the ink nobody sees. A tenth of black on white is the gray
	// with which contrast becomes too low.
	faint = 0.1
	// noContrast is how little two colors may differ. #e6e6e6 on white has 1.25, and the
	// palest gray that is in use for small print, #ddd, has 1.36.
	noContrast = 1.25
	// offPage is how far to the left or to the top a text is off the page: half of the
	// screen. Centered boxes are moved by half of their own size.
	offPage = -screen / 2
)

// firstLook is how a text looks that no style says anything about.
var firstLook = look{ink: black, cover: 1, ground: white, size: 16}

// hides is why nobody sees a picture with this look, or nothing where it is seen. along is
// how far what stands before it on its line moves it.
func (l *look) hides(along float64) SignKind {
	x := l.x + along
	switch {
	case l.way != "":
		return l.way
	case l.unseen:
		return SignNotShown
	case x < offPage || x > 2*screen || l.y < offPage:
		return SignOffPage
	case l.cover <= faint:
		return SignTransparent
	}
	return ""
}

// hidesText is what hides is for a text.
func (l *look) hidesText(along float64) SignKind {
	if way := l.hides(along); way != "" {
		return way
	}
	ink := l.ink
	ink.a *= l.cover
	switch {
	case l.size <= tiny:
		return SignTiny
	case ink.a <= faint && !l.cut:
		return SignTransparent
	case !l.unknown && contrast(ink.over(l.ground), l.ground) < noContrast:
		return SignSameColor
	}
	return ""
}

// box is how an element stands among the others.
type box struct {
	display string
	above   bool    // whether an empty line stands before it, and
	below   bool    // behind it
	small   bool    // whether it has next to no width or height, if nothing in it makes it larger
	margin  float64 // how far it moves what stands on its line from there on
	free    bool    // whether it stands beside the lines around it, and not among them
}

// inLine is whether the element is a part of a line, and no box that has lines in it.
func (b *box) inLine() bool { return b.display == "inline" || b.display == "contents" }

// set is the value of one property, and how the line that set it stands against others.
type set struct {
	value  string
	weight uint64
}

// The places that a style can have before the weight of its selector counts.
const (
	byAttribute = 1 // the least: such as bgcolor
	byElement   = 1 << 62
	byForce     = 1 << 63 // !important
)

type sets [cssProperties]set

func (s *sets) put(d declaration, weight uint64) {
	if d.important {
		weight |= byForce
	}
	if weight >= s[d.of].weight {
		s[d.of] = set{d.value, weight}
	}
}

// px is the length that a property is set to, and whether it is one.
func (s *sets) px(of property, em, whole float64) (float64, bool) {
	return length(s[of].value, em, whole)
}

// styled is what the attributes of an element and the rules of its page set for it. The
// element is the last one of the path.
func (w *walk) styled(e *start) *sets {
	around := w.path[:len(w.path)-1]
	s := &w.path[len(around)].sets
	for _, d := range e.old {
		s.put(d, byAttribute)
	}
	try := func(rules []*rule) {
		for _, r := range rules {
			if w.r.steps--; w.r.steps < 0 {
				return
			}
			if !r.last.fits(&e.element) || !w.around(r.around, around) {
				continue
			}
			for _, d := range r.sets {
				s.put(d, r.weight)
			}
		}
	}
	rules := &w.page.styles
	try(rules.byTag[""])
	try(rules.byTag[e.tag])
	if e.id != "" {
		try(rules.byID[e.id])
	}
	w.r.steps -= len(e.classes)
	for _, class := range e.classes {
		try(rules.byClass[class])
	}
	for _, d := range e.own {
		s.put(d, byElement)
	}
	for of := firstOwn; of < cssProperties && len(around) > 0; of++ {
		if s[of].value == "inherit" {
			s[of].value = around[len(around)-1].sets[of].value
		}
	}
	return s
}

// around is whether the elements around one, from the outermost to its parent, fit what a
// selector asks of them.
func (w *walk) around(parts []compound, path []step) bool {
	if len(parts) == 0 {
		return true
	}
	for i := len(path) - 1; i >= 0; i-- {
		if w.r.steps--; w.r.steps < 0 {
			return false
		}
		fits := parts[0].fits(path[i].element)
		if fits && w.around(parts[1:], path[:i]) {
			return true
		}
		// What none of the elements around this one fits, none of those around an outer
		// one does, unless it has to be the very next.
		if parts[0].parent || fits && !parts[1].parent {
			return false
		}
	}
	return false
}

// oldStyle is what an attribute other than style sets, for the elements that have it.
func oldStyle(tag, name, value string) []declaration {
	paint := func(of property) []declaration {
		if c, ok := oldColor(value); ok {
			hex := func(v float64) string { return strconv.FormatInt(0x100+int64(math.Round(v*255)), 16)[1:] }
			return []declaration{{of: of, value: "#" + hex(c.r) + hex(c.g) + hex(c.b)}}
		}
		return nil
	}
	switch name {
	case "hidden":
		return []declaration{{of: cssDisplay, value: "none"}}
	case "bgcolor":
		return paint(cssGround)
	case "text":
		if tag == "body" {
			return paint(cssColor)
		}
	case "color":
		if tag == "font" {
			return paint(cssColor)
		}
	case "size":
		if tag == "font" {
			return []declaration{{of: cssFontSize, value: oldSize(value)}}
		}
	case "href":
		if tag == "a" {
			return []declaration{{of: cssColor, value: "#0000ee"}}
		}
	case "dir":
		way := declare("direction", strings.ToLower(value))
		if tag == "bdo" {
			way = append(way, declaration{of: cssBidi, value: "bidi-override"})
		}
		return way
	case "width", "height":
		if tag == "img" {
			return declare(name, strings.TrimSpace(value))
		}
	}
	return nil
}

// oldSize is the size of <font size>, which goes from 1 to 7 or says how many more or
// fewer than 3 (HTML, section 15.3.4).
func oldSize(value string) string {
	value = strings.TrimSpace(value)
	n, _, _ := number(value)
	if strings.HasPrefix(value, "+") || strings.HasPrefix(value, "-") {
		n += 3
	}
	sizes := []string{"10px", "13px", "16px", "18px", "24px", "32px", "48px"}
	return sizes[int(min(max(n, 1), 7))-1]
}

// look is how a text looks that stands in an element, which stands in one with the look
// up, and how the element stands among others.
func (w *walk) look(e *start, up *look) (look, box) {
	s, l := w.styled(e), *up
	b := box{display: displayOf(e.tag)}
	if own := s[cssDisplay].value; isDisplay(own) {
		b.display = own
	}
	s[cssDisplay].value = b.display // for what stands in it and says that it inherits
	if _, open := e.get("open"); l.way == "" && (b.display == "none" || isUnseen(e.tag) || e.tag == "dialog" && !open) {
		l.way = SignNotShown
	}
	switch s[cssVisibility].value {
	case "hidden", "collapse":
		l.unseen = true
	case "visible", "initial":
		l.unseen = false
	}
	if size, ok := fontSize(s[cssFontSize].value, up.size); ok {
		l.size = size
	} else if s[cssFontSize].value == "initial" {
		l.size = firstLook.size
	}
	if part, ok := fraction(s[cssOpacity].value); ok {
		l.cover *= part
	}
	if e.tag == "table" { // HTML, section 15.3.8
		l.indent = 0
	}
	w.paint(s, &l)
	w.place(s, &l, &b)
	if hasMargin(e.tag) && (len(w.lists) == 0 || e.tag != "ul" && e.tag != "ol") { // a list in a list has none
		b.above = b.above || s[cssMarginTop].value == ""
		b.below = b.below || s[cssMarginBottom].value == ""
	}
	switch s[cssWhiteSpace].value {
	case "":
		l.kept = l.kept || slices.Contains([]string{"listing", "plaintext", "pre", "textarea", "xmp"}, e.tag)
	case "pre", "pre-wrap", "pre-line", "break-spaces":
		l.kept = true
	default:
		l.kept = false
	}
	if direction := s[cssDirection].value; direction != "" && direction != "inherit" {
		l.left = direction == "rtl"
	}
	if strings.HasSuffix(s[cssBidi].value, "-override") {
		l.turned = l.left
	}
	return l, b
}

// paint reads the colors of an element. A picture behind it is not loaded, as the ones in a
// text are not.
func (w *walk) paint(s *sets, l *look) {
	if c, ok := colorOf(s[cssColor].value); ok && !l.filled {
		l.ink = c
	} else if s[cssColor].value == "initial" {
		l.ink = black
	}
	if c, ok := colorOf(s[cssFillColor].value); ok {
		l.ink, l.filled = c, true
	}
	ground, ok := colorOf(s[cssGround].value)
	if s[cssGround].value == "currentcolor" {
		ground, ok = l.ink, true
	}
	if ok && ground.a > 0 {
		l.ground = ground.over(l.ground)
		l.unknown = l.unknown && ground.a < 1
	}
	if strings.Contains(s[cssPicture].value, "gradient(") {
		l.unknown = true
	}
	l.cut = l.unknown && (l.cut || s[cssGroundClip].value == "text")
}

// place reads where an element stands and how large it is.
func (w *walk) place(s *sets, l *look, b *box) {
	px := func(of property) float64 {
		n, _ := s.px(of, l.size, screen)
		return n
	}
	position, float := s[cssPosition].value, s[cssFloat].value
	free := position == "absolute" || position == "fixed"
	if b.free = free || float != "" && float != "none"; b.free && b.display == "inline" {
		b.display = "block" // which it becomes when it leaves its line
	}
	if free || position == "relative" || position == "sticky" {
		if left, ok := s.px(cssLeft, l.size, screen); ok {
			l.x += left
		} else {
			l.x -= px(cssRight)
		}
		l.y += px(cssTop)
	}
	// A margin in percent is how a column is put beside the one before it, and a cell of a
	// table has none.
	if !strings.HasSuffix(s[cssMarginLeft].value, "%") && !strings.HasPrefix(b.display, "table-") {
		b.margin = px(cssMarginLeft)
	}
	if indent, ok := s.px(cssIndent, l.size, screen); ok {
		l.indent = indent
	}
	gone := false
	if !b.inLine() { // the others have no height of their own, and nothing turns them
		if !strings.HasSuffix(s[cssMarginTop].value, "%") {
			l.y += px(cssMarginTop)
		}
		var x, y float64
		x, y, gone = transformed(s[cssTransform].value, l.size)
		l.x, l.y = l.x+x, l.y+y
	}

	b.above = px(cssMarginTop) >= halfLine
	b.below = px(cssMarginBottom) >= halfLine
	for _, of := range []property{cssWidth, cssHeight, cssMaxWidth, cssMaxHeight} {
		if size, ok := s.px(of, l.size, screen); ok && size <= tiny {
			b.small = true
		}
	}
	// A line of text and a cell of a table are as large as what stands in them, and
	// without overflow that is what a small box shows as well.
	boxed := !b.inLine() && !strings.HasPrefix(b.display, "table")
	overflow := s[cssOverflow].value
	gone = gone || b.small && boxed && overflow != "" && !strings.HasPrefix(overflow, "visible")
	gone = gone || free && clipped(s[cssClip].value, l.size) || clipped(s[cssClipPath].value, l.size)
	if gone && l.way == "" {
		l.way = SignNoRoom
	}
}

// halfLine is how large a margin is that shows as an empty line: half of one.
const halfLine = 8

// arguments are the parts of a CSS function such as scale(0), and what stands behind it.
func arguments(value string) (name string, parts []string, rest string) {
	name, inside, _ := strings.Cut(value, "(")
	inside, rest, _ = strings.Cut(inside, ")")
	parts = strings.FieldsFunc(inside, func(c rune) bool { return c == ',' || c == ' ' })
	return strings.TrimSpace(name), parts, rest
}

// transformed is how far a transform moves an element, and whether it leaves nothing of it.
func transformed(value string, em float64) (x, y float64, gone bool) {
	for value != "" {
		var name string
		var parts []string
		name, parts, value = arguments(value)
		at := func(i int) (n float64) {
			if i < len(parts) {
				n, _ = length(parts[i], em, screen)
			}
			return n
		}
		// A letter of 16 pixels is less than one large then.
		zero := func(i int) bool { return i < len(parts) && math.Abs(at(i)) < 0.05 }
		switch name {
		case "translate", "translate3d":
			x, y = x+at(0), y+at(1)
		case "translatex":
			x += at(0)
		case "translatey":
			y += at(0)
		case "scale", "scale3d", "scalex", "scaley":
			gone = gone || zero(0) || name != "scalex" && name != "scaley" && zero(1)
		case "matrix":
			gone = gone || zero(0) && zero(1) || zero(2) && zero(3)
			x, y = x+at(4), y+at(5)
		}
	}
	return x, y, gone
}

// clipped is whether clip or clip-path leaves nothing to see of an element.
func clipped(value string, em float64) bool {
	value, _, _ = strings.Cut(value, " at ")
	name, parts, _ := arguments(value)
	var n []float64
	for _, p := range parts {
		px, ok := length(p, em, screen)
		if !ok {
			return false
		}
		n = append(n, px)
	}
	switch {
	case len(n) == 0:
		return false
	case name == "rect" && len(n) == 4: // from the top and the left
		return n[2]-n[0] <= tiny || n[1]-n[3] <= tiny
	case name == "inset" && len(n) <= 4: // from each side
		return n[0]+n[sideOf(2, len(n))] >= screen || n[sideOf(1, len(n))]+n[sideOf(3, len(n))] >= screen
	case name == "circle" || name == "ellipse":
		return slices.Min(n) <= tiny/2
	case name == "polygon":
		return slices.Max(n)-slices.Min(n) <= tiny
	}
	return false
}

// sideOf is which of one to four values is that of a side, counted from the top clockwise.
// A missing one is as that of the side across, or as the first.
func sideOf(side, values int) int {
	for side >= values {
		side -= 2
	}
	return max(0, side)
}
