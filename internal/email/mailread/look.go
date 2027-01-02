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
	void    bool     // whether it takes no room either, as what isn't shown at all
	unseen  bool     // visibility, which an element further in can take back
	list    bool     // whether it stands in a list to choose from, which shows only its choices
	color   color    // of the letters
	fill    color    // which counts for more than that,
	filled  bool     // where there is one
	secret  bool     // whether a dot stands for each letter
	cover   float64  // how much of the letters is there, by the opacity of all around them
	ground  color    // what is behind them,
	paint   []color  // the colors of a gradient on top of that,
	cut     bool     // and whether the letters are cut out of it, and show without a color
	floor   color    // what is behind the box that it stands in, whatever the line in that has,
	floored []color  // and on top of that
	size    float64  // of the letters, in pixels
	scale   float64  // and how many pixels of the page one of those has
	adjust  float64  // but for what font-size-adjust makes of the letters alone
	line    length   // how high a line is, in letters or in pixels
	flat    bool     // whether it stands in a box that is as high as its lines and cuts off the rest
	wide    float64  // how wide the box is that it stands in, without the room in it, or less than nothing where nobody knows,
	high    float64  // and how high
	column  bool     // whether the boxes in that go down one by one, with a layout of its own
	across  float64  // how wide the first of them is in a grid, or less than nothing where that doesn't say it
	down    float64  // and how high
	x       float64  // how far its lines begin from the side of the page that they begin at
	inset   float64  // and how much of that is not the page's doing, but the browser's by itself,
	y       float64  // and how far down it was moved from where it would stand,
	moved   float64  // and to the other side of its line without the margins beside it,
	up      float64  // and how far down without those above it
	aside   bool     // whether nobody knows how far to the right, as in the middle of a box,
	adrift  bool     // or how far down either, as in a box that was turned
	single  bool     // whether its lines go on, however wide the box is
	places  holder   // the box whose sides say where one in it stands that has a place of its own,
	pins    holder   // and where one does that stands in the window unless a box holds it
	shows   window   // what the boxes around it let show
	align   string   // where its lines stand in their box
	fixed   bool     // whether it stands in the window, and does not move with the page
	indent  float64  // how far the first line is of each block in it,
	again   float64  // and how far each that stands behind a break
	letters float64  // how much room there is behind each letter,
	words   float64  // and behind each word on top of that
	within  bool     // whether a line that it stands in is cut off where that ends
	marker  string   // the words that a style writes before an item of a list,
	inside  bool     // and whether they stand in its first line
	kept    bool     // whether lines and blanks stay as they are written
	left    bool     // whether its direction is from right to left,
	turns   bool     // whether its lines are, which begin at the right side,
	turned  bool     // and whether each letter is made to follow that direction
	display string   // how the element stands that it is in
}

// holder is a box whose sides say where one in it stands, or the window.
type holder struct {
	area   // with the room in it,
	shows  window
	x, y   float64 // where it begins,
	down   float64 // and how far down that was moved from where it would
	aside  bool    // unless nobody knows how far to the right,
	adrift bool    // or how far down
	box    bool    // whether it is a box
}

// window is what shows of the page, or in a box that cuts off what is outside of it. In one that stands nobody knows where,
// the places of what is in it count from there.
type window struct {
	left, top float64 // where it begins,
	edge      float64 // and where it ends to the right
}

// out is how what stands outside of it is hidden.
func (v window) out() SignKind {
	if v.left != 0 || v.top != 0 { // that of a box
		return SignNoRoom
	}
	return SignOffPage
}

// The bounds of what a person sees.
const (
	// tiny is the size of letters that nobody reads: a pixel or two.
	tiny = 2
	// faint is how much of the ink nobody sees. A tenth of black on white is the gray
	// with which contrast becomes too low.
	faint = 0.1
	// noContrast is how little two colors may differ by how light they are. #e6e6e6 on white
	// has 1.25, and the palest gray that is in use for small print, #ddd, has 1.36.
	noContrast = 1.25
	// noRedness is how little they may by their red against their green, which the eye tells
	// several times as finely (Chaparro and others, Nature 361, 1993, page 348). The gray that
	// PowerPoint gives the foot of a slide has 1.12 on Office's blue, #898989 on #4f81bd, and can
	// be read there. Lilac on a pale blue, #ccc1da on #c0c0ff, has 1.04.
	noRedness = 1.1
	// offPage is how far to the left or to the top a text is off the page: half of the
	// screen. Centered boxes are moved by half of their own size.
	offPage = -screen / 2
	// farDown is how far down nobody goes: twice as far as the text goes that the copy
	// holds, in lines of a hundred letters.
	farDown = 2 * MaxText / 100 * 20
	// noScale is how small nothing is left of a text: less than a pixel of a letter.
	noScale = 0.05
)

// buttonFace is the color of a button that no style gives one.
var buttonFace = color{r: 0xef / 255.0, g: 0xef / 255.0, b: 0xef / 255.0, a: 1}

// hintGray is the color of the words in an empty field where no style gives them one.
var hintGray = color{r: 0x75 / 255.0, g: 0x75 / 255.0, b: 0x75 / 255.0, a: 1}

// theWindow is what shows a page.
var theWindow = holder{area: area{screen, screenHigh}, shows: window{edge: screen}}

// firstLook is how a text looks that no style says anything about.
var firstLook = look{
	color: black, cover: 1, ground: white, floor: white, size: fontMedium, scale: 1, adjust: 1, line: length{em: 1.2}, shows: window{edge: screen}, display: "block",
	wide: screen, high: screenHigh, across: -1, down: -1, places: theWindow, pins: theWindow,
}

// ink is what the letters are drawn with.
func (l *look) ink() color {
	ink := l.color
	if l.filled {
		ink = l.fill
	}
	ink.a *= l.cover
	return ink
}

// hides is why nobody sees a picture with this look, or nothing where it is seen. along is
// how far what stands before it on its line moves it, and down where that line stands.
func (l *look) hides(along, down float64) SignKind {
	x := l.x + along
	switch {
	case l.way != "":
		return l.way
	case l.unseen || l.list:
		return SignNotShown
	case x >= l.shows.edge && l.shows.edge < screen:
		return SignNoRoom
	case x < offPage || x-l.inset >= screen || down+l.up < offPage || l.y > farDown || l.fixed && l.y >= screenHigh:
		return SignOffPage
	case l.cover <= faint:
		return SignTransparent
	}
	return ""
}

// hidesText is what hides is for a text that goes on for ends at most behind where its window begins, to the right and down.
func (l *look) hidesText(along, down float64, ends area) SignKind {
	if way := l.hides(along, down); way != "" {
		return way
	}
	ink := l.ink()
	switch {
	case ends.wide <= 0 || ends.high <= 0:
		return l.shows.out()
	case l.secret:
		return SignNotShown
	case l.size*l.scale*l.adjust <= tiny:
		return SignTiny
	case l.flat && l.line.in(l.size, l.size) <= tiny, l.letters < -l.size/2, l.words < -2*l.size: // or they lie on each other
		return SignNoRoom
	case l.cut:
		if !slices.ContainsFunc(l.paint, func(c color) bool {
			c.a *= l.cover
			return ink.over(c.over(l.ground)).isSeenOn(l.ground)
		}) {
			return SignSameColor
		}
	case ink.a <= faint:
		return SignTransparent
	case len(l.paint) == 0 && !ink.isSeenOn(l.ground), len(l.paint) > 0 && !slices.ContainsFunc(l.paint, ink.isSeenOn):
		return SignSameColor
	}
	return ""
}

// box is how an element stands among the others.
type box struct {
	display   string
	worded    bool    // whether it would stand in a line if it had no place of its own
	above     bool    // whether an empty line stands before it, and
	below     bool    // behind it
	narrow    bool    // whether it has next to no width, if nothing in it makes it wider,
	low       bool    // and next to no height
	wide      float64 // how wide it is at most, where it stands in a line
	margin    float64 // how far it moves what stands on its line from there on,
	behind    float64 // and how far what stands behind it
	free      bool    // whether it stands beside the lines around it, and not among them,
	floats    bool    // and they go around it,
	shoves    bool    // to the right,
	stretched bool    // or whether its place says how wide it is,
	placed    bool    // or whether one around it says how far down it is,
	begins    float64 // where that one begins,
	holds     bool    // and whether it does so itself for what stands in it that has a place,
	pins      bool    // and for what would stand in the window
	gone      bool    // whether nobody sees anything in it,
	none      bool    // or it is no box at all
	bare      bool    // whether it is too small to have its color behind what stands in it
	pushes    bool    // whether what comes behind it can stand further down than it says,
	mixed     bool    // whether what stands in it can begin anywhere there,
	cuts      bool    // and whether it cuts off what stands above it

	sides       [4]side // what is between its content and its end above, to the right, below, and to the left
	top, bottom float64 // its margins, where they move other boxes as well
	high, least float64 // how high it says that it is, and that it is at least
	apart       bool    // whether the margins in it stay in it
	item        bool    // and its own beside those of the boxes around it, as in a column of them
}

// side is what is between the content of a box and one of its ends, the room in it and its border.
type side struct{ room, line float64 }

func (s side) wide() float64 { return s.room + s.line }

// The places of the sides in a [box].
const (
	sideTop = iota
	sideRight
	sideBottom
	sideLeft
)

// beside is what stands in a box before its lines and behind them.
func (b *box) beside(l *look) (before, behind side) {
	if l.turns {
		return b.sides[sideRight], b.sides[sideLeft]
	}
	return b.sides[sideLeft], b.sides[sideRight]
}

// inLine is whether the element is a part of a line, and no box that has lines in it.
func (b *box) inLine() bool { return b.display == "inline" || b.display == "contents" }

// set is the value of one property, or none, and how the line that set it stands against
// others.
type set struct {
	*value
	weight uint64
}

// is is whether the property is set to one of these words.
func (s set) is(words ...string) bool { return s.value != nil && slices.Contains(words, s.word) }

// scrolls is whether a box cuts off what stands outside of it at every side, and not only where this is set for.
func (s set) scrolls() bool { return s.is("hidden", "scroll", "auto", "overlay") }

// says is whether it is set to something of its own, and not to what it is anyway.
func (s set) says() bool {
	return s.value != nil && !s.is("inherit", "initial", "revert", "revert-layer", "unset")
}

// The places that a style can have before the weight of its selector counts.
const (
	byAttribute = 1 // the least: such as bgcolor
	byElement   = 1 << 62
	byForce     = 1 << 63 // !important
)

type sets [cssProperties]set

func (s *sets) put(d *declaration, weight uint64) {
	if d.important { // among those the order of the layers is turned around
		weight = weight ^ allLayers | byForce
	}
	if weight >= s[d.of].weight {
		s[d.of] = set{&d.value, weight}
	}
}

// px is the length that a property is set to, and whether it is one. A share is one of
// whole.
func (s *sets) px(of property, em, whole float64) (float64, bool) {
	if !s[of].says() || s[of].word != "" {
		return 0, false
	}
	return s[of].x.in(em, whole), true
}

// turn puts what is set for the side that a line begins at, or ends, to the side where it does in a text from right to
// left.
func (s *sets) turn() {
	for _, sides := range [][2]property{{cssLeft, cssRight}, {cssMarginLeft, cssMarginRight}, {cssPaddingLeft, cssPaddingRight}, {cssLeftLine, cssRightLine},
		{cssLeftLineWidth, cssRightLineWidth}} {
		left, right := &s[sides[0]], &s[sides[1]]
		if left.says() && left.turns || right.says() && right.turns {
			*left, *right = *right, *left
		}
	}
}

// styled is what the attributes of an element and the rules of its page set for it. The
// element is the last one of the path.
func (w *walk) styled(e *start) *sets {
	s := &w.path[len(w.path)-1].sets
	for i := range e.old {
		s.put(&e.old[i], byAttribute)
	}
	w.match(e, &w.page.styles.of, s)
	if !e.asked {
		own, _ := e.get("style")
		e.own, e.asked = w.page.styles.styleOf(own), true
	}
	for i := range e.own {
		if d := &e.own[i]; d.word != "revert-layer" || d.important { // which gives way to the rules
			s.put(d, byElement)
		}
	}
	for of := firstOwn; of < cssProperties && len(w.path) > 1; of++ {
		if of != cssDisplay && s[of].is("inherit") { // that one goes by how the element around stands
			s[of].value = w.path[len(w.path)-2].sets[of].value
		}
	}
	return s
}

// match puts into s what the rules set that fit an element, the last one of the path.
func (w *walk) match(e *start, all *rules, s *sets) {
	around := w.path[:len(w.path)-1]
	try := func(some []*rule) {
		for _, r := range some {
			if w.r.steps--; w.r.steps < 0 {
				return
			}
			if !r.parts[0].fits(&e.element) || !w.around(r.parts[1:], around) {
				continue
			}
			for i := range r.sets {
				if d := &r.sets[i]; d.word != "revert-layer" { // which gives way to the layers before
					s.put(d, r.weight)
				}
			}
		}
	}
	try(all.byTag[""])
	try(all.byTag[e.tag])
	if e.id != "" {
		try(all.byID[e.id])
	}
	w.r.steps -= len(e.classes)
	for _, class := range e.classes {
		try(all.byClass[class])
	}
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
func oldStyle(tag, name, text string) (sets []declaration) {
	one := func(of property, v value) []declaration { return []declaration{{of: of, value: v}} }
	paint := func(of property) []declaration {
		if c, ok := oldColor(text); ok {
			return one(of, value{paint: []color{c}})
		}
		return nil
	}
	switch name {
	case "hidden":
		return one(cssDisplay, value{word: "none"})
	case "bgcolor":
		if isAmong(tag, " body marquee table tbody td tfoot th thead tr ") {
			return paint(cssGround)
		}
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
			return oldSize(text)
		}
	case "href":
		if tag == "a" {
			return one(cssColor, value{word: "link"})
		}
	case "align":
		switch way := lowered(text); {
		case tag == "table" && (way == "left" || way == "right"):
			return one(cssFloat, value{word: way})
		case tag == "table":
			return one(cssMarginLeft, value{word: "auto"})
		case way == "justify":
			return one(cssAlign, value{word: way})
		case isAmong(way, " center left middle right "):
			return one(cssAlign, value{word: "-webkit-" + way})
		}
	case "type":
		if isAmong(tag, " li ol ul ") && isAmong(lowered(text), " 1 a circle disc i none square ") {
			return one(cssMarker, value{word: "usual"})
		}
	case "dir":
		way := lowered(text)
		if way != "ltr" && way != "rtl" {
			return nil
		}
		sets = one(cssDirection, value{word: way})
		if tag == "bdo" {
			sets = append(sets, declaration{of: cssBidi, value: value{word: "bidi-override"}})
		}
		return sets
	case "bottommargin", "leftmargin", "marginheight", "marginwidth", "rightmargin", "topmargin":
		size, ok := oldLength(text)
		if tag != "body" || !ok {
			return nil
		}
		for _, of := range map[string][]property{
			"bottommargin": {cssMarginBottom}, "leftmargin": {cssMarginLeft}, "rightmargin": {cssMarginRight}, "topmargin": {cssMarginTop},
			"marginheight": {cssMarginTop, cssMarginBottom}, "marginwidth": {cssMarginLeft, cssMarginRight},
		}[name] {
			sets = append(sets, declaration{of: of, value: value{x: size}})
		}
		return sets
	case "width", "height":
		if tag != "img" && tag != "marquee" && (name == "width" || !isAmong(tag, " table tbody td tfoot th thead tr ")) {
			return nil
		}
		size, ok := oldLength(text)
		if !ok {
			return nil
		}
		if name == "width" {
			return one(cssWidth, value{x: size})
		}
		return one(cssHeight, value{x: size})
	}
	return nil
}

// oldLength is the length that an attribute says, in pixels or as a share.
func oldLength(text string) (length, bool) {
	number := scanner{css: strings.TrimSpace(text)}
	n := number.next()
	if n.text == "%" {
		return length{share: n.n / 100}, n.kind == tokenNumber && n.n >= 0
	}
	return length{px: n.n}, n.kind == tokenNumber && n.n >= 0
}

// oldSize is the size of a <font>: one of seven, or by how many it is larger or smaller than
// the third (HTML, section 15.3.4).
func oldSize(text string) []declaration {
	text = strings.TrimSpace(text)
	end := strings.IndexFunc(strings.TrimLeft(text, "+-")+" ", func(c rune) bool { return c < '0' || c > '9' })
	n, err := strconv.Atoi(strings.TrimLeft(text, "+-")[:end])
	if err != nil {
		return nil
	}
	switch {
	case strings.HasPrefix(text, "+"):
		n = 3 + n
	case strings.HasPrefix(text, "-"):
		n = 3 - n
	}
	sizes := []string{"x-small", "small", "medium", "large", "x-large", "xx-large", "xxx-large"}
	return []declaration{{of: cssFontSize, value: value{x: fontSizes[sizes[min(max(n, 1), len(sizes))-1]]}}}
}

// usualSize is how large the letters of an element are where no style says so, in those
// around it (HTML, section 15.3.4 and further).
func usualSize(tag string) float64 {
	switch tag {
	case "small", "sub", "sup":
		return 1 / 1.2
	case "big":
		return 1.2
	case "h1":
		return 2
	case "h2":
		return 1.5
	case "h3":
		return 1.17
	case "h5":
		return 0.83
	case "h6":
		return 0.67
	}
	return 1
}

// look is how a text looks that stands in an element for which s is set, which stands in one
// with the look up, and how the element stands among others.
func (w *walk) look(e *start, s *sets, up *look) (look, box) {
	l := *up
	var b box
	b.display, b.worded = w.display(e, s, up)
	l.display = b.display
	if isAmong(b.display, " none table-column table-column-group ") {
		l.shut()
		b.none = true
	}
	if b.display == "contents" { // which is no box that could have a place, a size or a color
		for of := firstOwn; of < cssProperties; of++ {
			s[of] = set{}
		}
	}
	if isBlock(b.display) && (up.display == "inline" || up.display == "contents") { // a line ends where a box in it begins,
		l.ground, l.paint, l.cut = up.floor, up.floored, false // and so does its color
		if up.within && l.way == "" {
			l.way = SignNoRoom
		}
	}
	ground, paint := l.ground, l.paint
	if w.page.styles.old && e.tag == "table" { // which takes little from around it in a page of old
		l.size, l.line, l.kept, l.color = fontMedium, firstLook.line, false, w.ink
	}
	w.letters(e, s, &l, up)
	w.colors(e, s, &l)
	w.place(e, s, &l, up, &b)
	if b.bare {
		l.ground, l.paint, l.cut = ground, paint, false
	}
	if !b.inLine() || e.tag == "html" || e.tag == "body" { // whose color is behind the whole window
		l.floor, l.floored = l.ground, l.paint
	}
	l.within = b.inLine() && (up.within || s[cssClipPath].says() && s[cssClipPath].m == 1)
	if s[cssContent].is("picture") && e.tag != "" && e.tag != "img" { // which stands in place of all that is in it
		l.shut()
	}
	if usualMargin(e.tag) > 0 && (len(w.lists) == 0 || e.tag != "ul" && e.tag != "ol") { // a list in a list has none
		b.above = b.above || !s[cssMarginTop].says()
		b.below = b.below || !s[cssMarginBottom].says()
	}
	if e.tag == "body" {
		w.ink = l.color
	}
	return l, b
}

// amid is whether nobody knows how far to the right the lines begin in a box that looks like l: where that depends on how
// long they are.
func (l *look) amid() bool {
	switch l.align {
	case "", "justify", "start", "-webkit-auto":
		return l.left != l.turns
	case "left", "-webkit-left":
		return l.turns
	case "right", "-webkit-right":
		return !l.turns
	}
	return true
}

// isAside is whether nobody knows how far to the right an element begins that stands in one that looks like up.
func (w *walk) isAside(e *start, s *sets, l, up *look, b *box) bool {
	_, isLeft := s.px(cssLeft, up.size, screen)
	apart, placed := setsApart(up.display), b.free && !b.floats
	behind := w.width > 0 || up.amid() // whether what stands in a line begins anywhere there
	switch {
	case b.inLine():
		return up.aside
	case s[cssMarginLeft].is("auto") || isAmong(e.tag, " dialog legend marquee ") ||
		!isAmong(strings.TrimPrefix(b.display, "-webkit-"), " block box flex flow-root grid inline-block inline-box inline-flex inline-grid list-item "):
		return true
	case placed && isLeft:
		return l.turns || up.holds(s).aside
	case up.aside || placed && (s[cssRight].says() || b.worded && behind) || b.floats && (b.shoves == l.turns || w.flow.beside):
		return true
	case b.free: // words don't move it
		return false
	case apart && !up.column && w.path[len(w.path)-2].items > 1: // it stands beside the first one
		return true
	case up.amid() && (!isBlock(b.display) || e.tag == "textarea" && !s[cssDisplay].says() || // which stands in a line as well
		strings.HasPrefix(up.align, "-webkit-") && (ownSize(e.tag) && e.tag != "fieldset" || s[cssWidth].says() || s[cssMaxWidth].says())):
		return true
	}
	return w.width > 0 && (apart || !isBlock(b.display))
}

// movedIn is how far a browser moves in what stands in an element where no style says so, by a margin and by the room in
// it with its border, for letters of a size (HTML, section 15.3).
func movedIn(tag string, size float64) (margin, room float64) {
	switch tag {
	case "blockquote", "dd", "figure":
		return 40, 0
	case "body":
		return pageMargin, 0
	case "dir", "menu", "ol", "ul":
		return 0, 40
	case "fieldset":
		return 2, 2 + 0.75*size
	}
	return 0, 0
}

// usual is whether no style says anything about a property, or that it is as usual.
func (s set) usual() bool { return s.value == nil || s.is("revert", "revert-layer") }

// isButton is whether an element is a button, with words in its middle.
func isButton(e *start) bool {
	kind, _ := e.get("type")
	return e.tag == "button" || e.tag == "input" && isAmong(lowered(kind), " button reset submit ")
}

// isField is whether somebody fills in an element or presses it. Its letters take little from those around it.
func isField(tag string) bool { return isAmong(tag, " button input select textarea ") }

// display is how an element stands among others, as one word, and whether it would stand in a line if neither the box around
// it nor a place of its own had it stand otherwise.
func (w *walk) display(e *start, s *sets, up *look) (how string, worded bool) {
	own := s[cssDisplay]
	how = displayOf(e)
	switch {
	case own.is("initial", "unset"):
		how = "inline"
	case own.is("inherit"):
		how = up.display
	case own.says():
		how = own.word
	}
	// What stands in a box with a layout of its own, beside its line, or in the window has
	// lines of its own, and so does the whole page.
	worded = !isBlock(how)
	if setsApart(up.display) || isFree(s) || e.tag == "html" {
		switch how {
		case "inline", "inline-block", "table-caption", "table-cell", "table-column", "table-column-group", "table-footer-group",
			"table-header-group", "table-row", "table-row-group":
			how = "block"
		default:
			how = strings.TrimPrefix(how, "inline-")
		}
	}
	return how, worded
}

// setsApart is whether an element with this display has each one in it stand apart from the others.
func setsApart(display string) bool {
	in := strings.TrimPrefix(strings.TrimPrefix(display, "-webkit-"), "inline-")
	return in == "flex" || in == "grid" || in == "box"
}

// isFree is whether an element stands beside its line, or in a place of its own.
func isFree(s *sets) bool {
	return s[cssPosition].is("absolute", "fixed") || s[cssFloat].says() && !s[cssFloat].is("none")
}

// letters reads how the letters of an element look, but for their color.
func (w *walk) letters(e *start, s *sets, l, up *look) {
	switch {
	case s[cssVisibility].is("hidden", "collapse"):
		l.unseen = true
	case s[cssVisibility].is("visible", "initial"):
		l.unseen = false
	}
	switch size := s[cssFontSize]; {
	case size.says():
		l.size = max(0, size.x.in(up.size, up.size))
	case size.is("initial"):
		l.size = firstLook.size
	case !size.is("inherit", "unset"):
		l.size *= usualSize(e.tag)
	}
	if secret := s[cssSecret]; secret.says() || secret.is("initial") {
		l.secret = secret.says() && !secret.is("none")
	}
	if words := s[cssMarker]; words.says() || words.is("initial") {
		l.marker = words.text
	} else if e.tag == "summary" {
		l.marker = ""
	}
	if at := s[cssInside]; at.says() || at.is("initial") {
		l.inside = at.is("inside")
	}
	switch align := s[cssAlign]; {
	case align.says():
		l.align = align.word
	case align.is("initial") || w.page.styles.old && e.tag == "table":
		l.align = ""
	case isAmong(e.tag, " caption center marquee th ") || isButton(e):
		l.align = "-webkit-center"
	case isField(e.tag):
		l.align = ""
	}
	switch adjust := s[cssAdjust]; {
	case adjust.is("number"):
		l.adjust = adjust.n
	case adjust.says() || adjust.is("initial"):
		l.adjust = 1
	}
	switch line := s[cssLineHeight]; {
	case line.is("number"):
		l.line = line.x
	case line.is("normal", "initial"):
		l.line = firstLook.line
	case line.says():
		l.line = length{px: line.x.in(l.size, l.size)}
	}
	for _, of := range []property{cssOpacity, cssFilter} {
		if s[of].says() {
			l.cover *= s[of].n
		}
	}
	if blur := s[cssFilter]; blur.says() && blur.x.in(l.size, screen) >= l.size/2 { // nothing of a letter is left
		l.cover = 0
	}
	switch white := s[cssWhiteSpace]; {
	case white.is("pre", "pre-wrap", "pre-line", "break-spaces"):
		l.kept = true
	case white.is("normal", "nowrap", "initial"):
		l.kept = false
	case !white.is("inherit", "unset"):
		l.kept = l.kept || slices.Contains([]string{"listing", "plaintext", "pre", "textarea", "xmp"}, e.tag)
	}
	if white := s[cssWhiteSpace]; white.says() || white.is("initial") {
		l.single = white.is("nowrap", "pre")
	} else if isAmong(e.tag, " listing nobr pre xmp ") {
		l.single = true
	}
	if indent := s[cssIndent]; indent.says() {
		if indent.x.share > -1 && !s[cssWidth].says() && (isFree(s) || !isBlock(l.display)) { // of a box that is as wide as its text
			indent.x.share = max(0, indent.x.share)
		}
		l.indent = indent.x.in(l.size, screen)
		if l.again = l.indent * indent.n; indent.m == 1 && l.indent > offPage { // only its other lines have it
			l.indent, l.again = 0, l.indent-l.again
		} else if indent.m == 1 { // its first line may show, but a text is judged as a whole
			l.again = l.indent
		}
	} else if indent.is("initial") || e.tag == "table" || isField(e.tag) && (isFree(s) || !isBlock(l.display)) {
		l.indent, l.again = 0, 0 // HTML, sections 15.3.8 and 15.5.1. A field with a line of its own here goes with that.
	}
	for of, room := range map[property]*float64{cssLetterSpacing: &l.letters, cssWordSpacing: &l.words} {
		if s[of].says() {
			*room = s[of].x.in(l.size, l.size)
		} else if s[of].is("initial") || isField(e.tag) {
			*room = 0
		}
	}
	switch direction := s[cssDirection]; {
	case direction.is("ltr", "rtl"):
		l.left = direction.is("rtl")
	case direction.is("initial"):
		l.left = false
	}
	if s[cssBidi].is("bidi-override", "isolate-override") {
		l.turned = l.left
	}
	l.list = e.tag == "select" || l.list && e.tag != "option"
}

// colors reads what the letters of an element are drawn with, and what is behind them. A
// picture there is not loaded, as the ones in a text are not.
func (w *walk) colors(e *start, s *sets, l *look) {
	if isField(e.tag) { // which has colors of its own (HTML, section 15.5.1)
		if !s[cssColor].is("inherit", "unset") {
			l.color = black
		}
		if s[cssGround].usual() && l.display != "contents" {
			l.ground, l.paint, l.cut = white, nil, false
			if isButton(e) {
				l.ground = buttonFace
			}
		}
	}
	inked := func(c color) color {
		if c.ink {
			return l.color
		}
		return c
	}
	switch c := s[cssColor]; {
	case c.is("link") || e.link && c.usual():
		l.color = w.links
	case c.says():
		l.color = inked(c.paint[0])
	case c.is("initial"):
		l.color = black
	}
	switch c := s[cssFill]; {
	case c.says():
		l.fill, l.filled = c.paint[0], !c.paint[0].ink
	case c.is("initial"):
		l.filled = false
	}
	ground := color{}
	if s[cssGround].says() {
		ground = inked(s[cssGround].paint[0])
	}
	var paint []color
	if s[cssPicture].says() {
		for _, c := range s[cssPicture].paint {
			paint = append(paint, inked(c))
		}
	}
	if s[cssGroundClip].is("text") {
		if len(paint) == 0 && ground.a > 0 {
			paint = []color{ground}
		}
		if len(paint) > 0 {
			l.paint, l.cut = paint, true
		}
		return
	}
	if ground.a > 0 {
		l.cut = l.cut && ground.a < 1
		over := make([]color, 0, len(l.paint))
		for _, c := range l.paint {
			if ground.a < 1 && !l.cut { // which lets something of a gradient through
				over = append(over, ground.over(c))
			}
		}
		if !l.cut {
			l.paint = over
		}
		l.ground = ground.over(l.ground)
	}
	if len(paint) > 0 {
		l.paint, l.cut = make([]color, 0, len(paint)), false
		for _, c := range paint {
			l.paint = append(l.paint, c.over(l.ground))
		}
	}
}

// move moves a box and all that stands in it.
func (l *look) move(x, y float64) {
	l.moved, l.y, l.up = l.moved+x, l.y+y, l.up+y
	if l.turns {
		x = -x
	}
	l.x += x
}

// holds is the box whose sides say where one stands for which s is set, in one that looks like l.
func (l *look) holds(s *sets) *holder {
	if s[cssPosition].is("fixed") {
		return &l.pins
	}
	return &l.places
}

// pins is whether an element holds all in it that has a place of its own, also what would stand in the window (CSS
// Transforms 1, section 3; Filter Effects 1, section 5; CSS Containment 2, section 3.2). One in a line is never turned.
func (s *sets) pins(tag string, inLine bool) bool {
	is := func(of property, usual string) bool { return s[of].says() && !s[of].is(usual) }
	expects := func(words ...string) bool {
		return s[cssChange].says() && slices.ContainsFunc(words, func(w string) bool { return strings.Contains(s[cssChange].text, " "+w+" ") })
	}
	if tag != "html" && (is(cssFilter, "none") || is(cssBackdrop, "none") || expects("filter", "-webkit-filter", "backdrop-filter")) {
		return true
	}
	return !inLine && (is(cssTransform, "none") || is(cssTranslate, "none") || is(cssRotate, "none") || is(cssScale, "none") || is(cssDepth, "none") ||
		is(cssFlat, "flat") || s[cssContain].is("apart") || s[cssContents].is("auto") || expects("contain", "perspective", "rotate", "scale", "transform",
		"transform-style", "translate", "-webkit-perspective", "-webkit-transform", "-webkit-transform-style"))
}

// settle reads where a style puts an element that stands in one that looks like up.
func (l *look) settle(s *sets, up *look, b *box) {
	position := s[cssPosition]
	free := position.is("absolute", "fixed")
	around := holder{area: area{up.wide, up.high}}
	if free {
		around = *up.holds(s)
	}
	b.free, b.floats, l.fixed = isFree(s), isFree(s) && !free, l.fixed || position.is("fixed") && !around.box
	b.shoves = b.floats && !s[cssFloat].is("right", "inline-end")
	b.holds = free || position.is("relative", "sticky") || s[cssChange].says() && strings.Contains(s[cssChange].text, " position ")
	if position.is("sticky") && (s[cssLeft].says() || s[cssRight].says() || s[cssTop].says() || s[cssBottom].says()) {
		l.adrift = true // it stays in the window where it would leave that
	}
	if !free && !position.is("relative") {
		return
	}
	across := func(of property) (float64, bool) {
		if around.wide >= 0 {
			return s.px(of, l.size, around.wide)
		}
		n, ok := s.px(of, l.size, screen)
		if ok && math.Abs(s[of].x.share) <= 1 { // of a box that can be as small as a word
			return s.px(of, l.size, 0)
		}
		return n, ok
	}
	left, isLeft := across(cssLeft)
	right, isRight := across(cssRight)
	down := func(of property) (float64, bool) {
		if around.high >= 0 {
			return s.px(of, l.size, around.high)
		}
		if n, ok := s.px(of, l.size, screenHigh); ok && (free || !s[of].share) {
			return n, true
		}
		return 0, false // as a share of a height that nobody knows
	}
	top, isTop := down(cssTop)
	bottom, isBottom := down(cssBottom)
	b.narrow = free && isLeft && isRight && !s[cssWidth].says() && screen-left-right <= tiny
	b.placed, b.begins, b.stretched = free && (isTop || isBottom), around.y, free && isLeft && isRight
	// One that says where it ends ends there, counted from the other side of the box that places it. Of its margins only that
	// one moves it.
	if around.wide < 0 {
		around.wide = screen
	}
	if around.high < 0 {
		around.high = anyHigh
	}
	if free && !isLeft && isRight && !l.turns {
		margin, _ := s.px(cssMarginRight, l.size, screen)
		right, s[cssMarginLeft] = right+margin, set{}
	}
	if free && !isTop && isBottom {
		margin, _ := s.px(cssMarginBottom, l.size, screen)
		bottom, s[cssMarginTop] = bottom+margin, set{value: &value{}}
	}
	gone := false
	switch end := around.x + around.wide - right; {
	case free && isLeft && !l.turns:
		l.x, l.moved, l.inset = around.x, around.x, 0
	case free && isRight && !l.turns: // however wide it is
		l.x, l.inset = min(end, max(around.x-min(0, right), 0)), 0
		l.moved, gone = l.x, end <= around.shows.left && !around.aside
	case !isLeft && (!free || right < 0 || right >= around.wide):
		left = -right
	}
	if !isTop {
		if top = -bottom; free && bottom >= 0 {
			top = min(0, around.high-bottom)
			gone = gone || isBottom && around.y+around.high-bottom <= around.shows.top && !around.adrift
		}
	}
	if gone && l.way == "" {
		l.way = around.shows.out()
	}
	if b.placed { // what moves the boxes between the two does not move it
		l.y, l.up, l.adrift = around.down, 0, around.adrift
	}
	l.move(left, top)
	if !free {
		return
	}
	// A box around it that doesn't hold it doesn't cut it off either, and where that stands nobody may know.
	if l.shows != around.shows && (!isLeft && !isRight || !isTop && !isBottom) {
		l.adrift = true
	}
	l.shows = around.shows
}

// transform turns a box, moves it, and makes it larger or smaller, and returns whether next to nothing of it is left. It is
// wide pixels wide, or less than nothing where nobody knows.
func (l *look) transform(s *sets, wide float64) (gone bool) {
	for _, of := range []property{cssTranslate, cssRotate, cssScale, cssTransform} {
		if !s[of].says() {
			continue
		}
		left := min(s[of].n, s[of].m)
		gone = gone || left < noScale
		l.scale *= left
		l.adrift = l.adrift || s[of].is("turned")
		// Shares are of its own size. Where nobody knows how wide it is, a part of it stays where it is unless it goes all of
		// that to the left. It is at least as high as a line.
		x, across, high := s[of].x, wide, screen+0.0
		if wide < 0 {
			if across = screen; x.share > -1 {
				x.share = max(0, x.share)
			}
		}
		if s[of].y.share < 0 {
			high = l.line.in(l.size, l.size)
		}
		l.move(x.in(l.size, across), s[of].y.in(l.size, high))
	}
	return gone
}

// place reads where an element stands and how large it is, in one that looks like up.
func (w *walk) place(e *start, s *sets, l, up *look, b *box) {
	// The parts of a table have no margins, and only its cells have room in them. A share of either counts of the width of
	// the box around, also where it goes up or down.
	part := strings.HasPrefix(b.display, "table-") && b.display != "table-caption"
	px := func(of property) float64 {
		whole := screen + 0.0
		switch of {
		case cssMarginTop, cssMarginBottom, cssPaddingTop, cssPaddingBottom:
			if up.wide >= 0 {
				whole = up.wide
			}
		}
		if part && (of == cssMarginTop || of == cssMarginBottom || b.display != "table-cell") {
			return 0
		}
		n, _ := s.px(of, l.size, whole)
		return n
	}
	// Its lines begin at the other side, which only a move takes along, unless it is as wide as its text.
	flips := !b.inLine() && !isFree(s) && up.wide >= 0 && l.left != l.turns
	if flips {
		at := l.moved
		if l.turns = l.left; l.turns {
			at = -at
		}
		if l.shows.edge < screen {
			l.shows.edge += at - l.x
		}
		l.x, l.inset = at, 0
	}
	if l.left {
		s.turn()
	}
	l.settle(s, up, b)
	for i, of := range [...][3]property{
		sideTop: {cssPaddingTop, cssTopLine, cssTopLineWidth}, sideRight: {cssPaddingRight, cssRightLine, cssRightLineWidth},
		sideBottom: {cssPaddingBottom, cssBottomLine, cssBottomLineWidth}, sideLeft: {cssPaddingLeft, cssLeftLine, cssLeftLineWidth},
	} {
		if b.sides[i].room = px(of[0]); s[of[1]].says() && s[of[1]].n == 1 {
			if b.sides[i].line = 3; s[of[2]].says() {
				b.sides[i].line = px(of[2])
			}
		}
	}
	first, last, inner, begin := cssMarginLeft, cssMarginRight, cssPaddingLeft, sideLeft
	if l.turns {
		first, last, inner, begin = last, first, cssPaddingRight, sideRight
	}
	// A margin of its whole width or less is how a column is put beside the one before it,
	// and a cell of a table has none.
	apart := setsApart(up.display)
	alone := isBlock(b.display) && !b.free && !apart // whether it has its lines for itself
	across := b.floats && b.shoves == l.turns        // and whether it floats to the other side, where the margin there counts
	if margin := s[first]; margin.says() && !part && !across && (alone || b.inLine() || margin.x.share == 0 || math.Abs(margin.x.share) > 1) {
		b.margin = px(first)
	}
	if margin, room := movedIn(e.tag, l.size); !b.inLine() && l.left == l.turns {
		if s[first].usual() {
			b.margin = margin
			l.inset += margin
		}
		if s[inner].usual() {
			b.sides[begin].room = room
			l.inset += room
		}
	}
	if s[cssZoom].says() {
		l.scale *= s[cssZoom].n
	}
	b.pins = s.pins(e.tag, b.inLine())
	gone := false
	if !b.inLine() { // the others have no height of their own, and nothing turns them
		own, known := s.px(cssWidth, l.size, screen)
		if !known {
			if own = -1; alone && !strings.HasPrefix(b.display, "table") {
				if own = screen; up.wide >= 0 {
					own = up.wide
				}
			}
		}
		gone = l.transform(s, own)
		l.y += px(cssMarginTop) + b.sides[sideTop].wide()
	}
	// In a row, a column or a grid what stands there first can push the others down.
	grows := s[cssGrow].says() && s[cssGrow].n > 0
	b.pushes = apart && up.column && (grows || s[cssMarginTop].is("auto") || s[cssMarginBottom].is("auto"))
	b.mixed = s[cssAside].says() || s[cssItems].is("column-reverse", "row-reverse")
	l.adrift = l.adrift || b.mixed ||
		apart && (s[cssMarginTop].is("auto") || strings.HasSuffix(up.display, "grid") && w.path[len(w.path)-2].items > 1)
	l.aside = l.adrift || flips && e.tag != "html" && e.tag != "body" || w.isAside(e, s, l, up, b)
	b.above = px(cssMarginTop) >= halfLine
	b.below = px(cssMarginBottom) >= halfLine
	w.fit(e, s, l, up, b, gone)
	b.item = up.column
	above, below := px(cssMarginTop), px(cssMarginBottom)
	if usual := usualMargin(e.tag) * l.size; usual > 0 {
		if !s[cssMarginTop].says() {
			above = usual
		}
		if !s[cssMarginBottom].says() {
			below = usual
		}
	}
	switch inFlow := isBlock(b.display) && !b.free && !part && (up.column || !apart); {
	case b.inLine(): // whose margins above and below move nothing
	case inFlow:
		b.top, b.bottom = above, below
	default:
		l.up += above
	}
	b.apart = b.apart || b.free || apart
	before, behind := b.beside(l)
	if b.behind = px(last); b.inLine() {
		b.margin, b.behind = b.margin+before.wide(), b.behind+behind.wide()
	} else {
		l.x += before.wide()
	}
}

// halfLine is how large a margin is that shows as an empty line: half of one.
const halfLine = 8
