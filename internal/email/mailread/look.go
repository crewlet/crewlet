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
	list    bool     // whether it stands in a list to choose from, which shows only its choices
	color   color    // of the letters
	fill    color    // which counts for more than that,
	filled  bool     // where there is one
	secret  bool     // whether a dot stands for each letter
	cover   float64  // how much of the letters is there, by the opacity of all around them
	ground  color    // what is behind them,
	paint   []color  // the colors of a gradient on top of that,
	cut     bool     // and whether the letters are cut out of it, and show without a color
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
	x, y    float64  // how far it was moved from where it would stand, to the other side of its line and down,
	moved   float64  // how far to the right without the margins beside it,
	up      float64  // and how far down without those above it
	base    float64  // where the box begins whose sides say where one in it stands,
	places  area     // and how large that is
	edge    float64  // where a box around it cuts off what is further to the right
	fixed   bool     // whether it stands in the window, and does not move with the page
	indent  float64  // how far the first line is of each block in it
	kept    bool     // whether lines and blanks stay as they are written
	left    bool     // whether its direction is from right to left,
	turns   bool     // whether its lines are, which begin at the right side,
	turned  bool     // and whether each letter is made to follow that direction
	display string   // how the element stands that it is in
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

// firstLook is how a text looks that no style says anything about.
var firstLook = look{
	color: black, cover: 1, ground: white, size: fontMedium, scale: 1, adjust: 1, line: length{em: 1.2}, edge: screen, display: "block",
	wide: screen, high: -1, across: -1, down: -1, places: area{screen, screenHigh},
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
	case x >= l.edge && l.edge < screen:
		return SignNoRoom
	case x < offPage || x >= screen || l.y < offPage || down+l.up < offPage || l.y > farDown || l.fixed && l.y >= screenHigh:
		return SignOffPage
	case l.cover <= faint:
		return SignTransparent
	}
	return ""
}

// hidesText is what hides is for a text.
func (l *look) hidesText(along, down float64) SignKind {
	if way := l.hides(along, down); way != "" {
		return way
	}
	ink := l.ink()
	switch {
	case l.secret:
		return SignNotShown
	case l.size*l.scale*l.adjust <= tiny:
		return SignTiny
	case l.flat && l.line.in(l.size, l.size) <= tiny:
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
	above     bool    // whether an empty line stands before it, and
	below     bool    // behind it
	narrow    bool    // whether it has next to no width, if nothing in it makes it wider,
	low       bool    // and next to no height
	margin    float64 // how far it moves what stands on its line from there on,
	behind    float64 // and how far what stands behind it
	free      bool    // whether it stands beside the lines around it, and not among them,
	floats    bool    // and they go around it,
	stretched bool    // or whether its place says how wide it is,
	placed    bool    // or whether one around it says where it is, as
	holds     bool    // it does itself for what stands in it

	top, bottom float64 // its margins, where they move other boxes as well
	pad, floor  float64 // the room in it above what stands in it, and below
	high        float64 // how high it says that it is
	apart       bool    // whether the margins in it stay in it
	item        bool    // and its own beside those of the boxes around it, as in a column of them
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

// border is how wide a border is at least, where there is one.
func (s *sets) border(line, width property) float64 {
	return oneIf(s[line].says() && s[line].n == 1 && (!s[width].says() || s[width].n == 1))
}

// turn puts what is set for the side that a line begins at, or ends, to the side where it does in a text from right to
// left.
func (s *sets) turn() {
	for _, sides := range [][2]property{{cssLeft, cssRight}, {cssMarginLeft, cssMarginRight}, {cssPaddingLeft, cssPaddingRight}} {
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
func oldStyle(tag, name, text string) []declaration {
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
		if way := lowered(text); tag == "table" && (way == "left" || way == "right") {
			return one(cssFloat, value{word: way})
		}
	case "dir":
		way := lowered(text)
		if way != "ltr" && way != "rtl" {
			return nil
		}
		sets := one(cssDirection, value{word: way})
		if tag == "bdo" {
			sets = append(sets, declaration{of: cssBidi, value: value{word: "bidi-override"}})
		}
		return sets
	case "width", "height":
		if tag != "img" && tag != "marquee" && (name == "width" || !isAmong(tag, " table tbody td tfoot th thead tr ")) {
			return nil
		}
		number := scanner{css: strings.TrimSpace(text)}
		n := number.next()
		if n.kind != tokenNumber || n.n < 0 {
			return nil
		}
		size := value{x: length{px: n.n}}
		if n.text == "%" {
			size.x = length{share: n.n / 100}
		}
		if name == "width" {
			return one(cssWidth, size)
		}
		return one(cssHeight, size)
	}
	return nil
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
	b := box{display: w.display(e, s, up)}
	l.display = b.display
	if l.way == "" && isAmong(b.display, " none table-column table-column-group ") {
		l.way = SignNotShown
	}
	if w.page.styles.old && e.tag == "table" { // which takes little from around it in a page of old
		l.size, l.line, l.kept, l.color = fontMedium, firstLook.line, false, w.ink
	}
	w.letters(e, s, &l, up)
	w.colors(s, &l)
	w.place(e, s, &l, up, &b)
	if l.way == "" && s[cssContent].is("picture") && e.tag != "" && e.tag != "img" { // which stands in place of all that is in it
		l.way = SignNotShown
	}
	if hasMargin(e.tag) && (len(w.lists) == 0 || e.tag != "ul" && e.tag != "ol") { // a list in a list has none
		b.above = b.above || !s[cssMarginTop].says()
		b.below = b.below || !s[cssMarginBottom].says()
	}
	if e.tag == "body" {
		w.ink = l.color
	}
	return l, b
}

// display is how an element stands among others, as one word.
func (w *walk) display(e *start, s *sets, up *look) string {
	own := s[cssDisplay]
	how := displayOf(e)
	switch {
	case own.is("initial", "unset"):
		how = "inline"
	case own.is("inherit"):
		how = up.display
	case own.says():
		how = own.word
	}
	// What stands in a box with a layout of its own, beside its line, or in the window has
	// lines of its own.
	if setsApart(up.display) || isFree(s) {
		switch how {
		case "inline", "inline-block", "table-caption", "table-cell", "table-column", "table-column-group", "table-footer-group",
			"table-header-group", "table-row", "table-row-group":
			how = "block"
		default:
			how = strings.TrimPrefix(how, "inline-")
		}
	}
	return how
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
func (w *walk) colors(s *sets, l *look) {
	inked := func(c color) color {
		if c.ink {
			return l.color
		}
		return c
	}
	switch c := s[cssColor]; {
	case c.is("link"):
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

// place reads where an element stands and how large it is, in one that looks like up.
func (w *walk) place(e *start, s *sets, l, up *look, b *box) {
	// The parts of a table have no margins, and only its cells have room in them.
	part := strings.HasPrefix(b.display, "table-") && b.display != "table-caption"
	px := func(of property) float64 {
		if part && (of == cssMarginTop || of == cssMarginBottom || b.display != "table-cell") {
			return 0
		}
		n, _ := s.px(of, l.size, screen)
		return n
	}
	if !b.inLine() && l.left != l.turns { // its lines begin at the other side, which only a move takes along
		at := l.moved
		if l.turns = l.left; l.turns {
			at = -at
		}
		if l.edge < screen {
			l.edge += at - l.x
		}
		l.x = at
	}
	if l.left {
		s.turn()
	}
	move := func(x, y float64) {
		l.moved, l.y, l.up = l.moved+x, l.y+y, l.up+y
		if l.turns {
			x = -x
		}
		l.x += x
	}
	position := s[cssPosition]
	free := position.is("absolute", "fixed")
	b.free, b.floats, l.fixed = isFree(s), isFree(s) && !free, l.fixed || position.is("fixed")
	b.holds = free || position.is("relative", "sticky")
	if free || position.is("relative") {
		left, isLeft := s.px(cssLeft, l.size, screen)
		right, isRight := s.px(cssRight, l.size, screen)
		top, isTop := s.px(cssTop, l.size, screenHigh)
		if isTop && !free && s[cssTop].share && !l.knows(w.page) { // a share of a height that nobody knows
			top, isTop = 0, false
		}
		b.narrow = free && isLeft && isRight && !s[cssWidth].says() && screen-left-right <= tiny
		b.placed, b.stretched = free && (isTop || s[cssBottom].says()), free && isLeft && isRight
		if !isLeft {
			left = -right
		}
		if !isTop {
			top = -pxHigh(s, l, cssBottom)
		}
		move(left, top)
	}
	before, room, behind, end := cssMarginLeft, cssPaddingLeft, cssMarginRight, cssPaddingRight
	if l.turns {
		before, room, behind, end = behind, end, before, room
	}
	// A margin of its whole width or less is how a column is put beside the one before it,
	// and a cell of a table has none.
	if margin := s[before]; margin.says() && !part && (margin.x.share == 0 || math.Abs(margin.x.share) > 1) {
		b.margin = px(before)
	}
	if indent, ok := s.px(cssIndent, l.size, screen); ok {
		l.indent = indent
	} else if s[cssIndent].is("initial") || e.tag == "table" { // HTML, section 15.3.8
		l.indent = 0
	}
	if s[cssZoom].says() {
		l.scale *= s[cssZoom].n
	}
	gone := false
	if !b.inLine() { // the others have no height of their own, and nothing turns them
		for _, of := range []property{cssTranslate, cssRotate, cssScale, cssTransform} {
			if !s[of].says() {
				continue
			}
			left := min(s[of].n, s[of].m)
			gone = gone || left < noScale
			l.scale *= left
			move(s[of].x.in(l.size, screen), s[of].y.in(l.size, screen))
		}
		b.pad = px(cssPaddingTop) + s.border(cssTopLine, cssTopLineWidth)
		b.floor = px(cssPaddingBottom) + s.border(cssBottomLine, cssBottomLineWidth)
		l.y += px(cssMarginTop) + b.pad
	}
	b.above = px(cssMarginTop) >= halfLine
	b.below = px(cssMarginBottom) >= halfLine
	w.fit(e, s, l, up, b, gone)
	b.item = up.column
	if inFlow := isBlock(b.display) && !b.free && !strings.HasPrefix(b.display, "table-") && (up.column || !setsApart(up.display)); inFlow {
		b.top, b.bottom = px(cssMarginTop), px(cssMarginBottom)
	}
	b.apart = b.apart || b.free || setsApart(up.display)
	b.behind = px(behind)
	if !b.inLine() {
		l.x += px(room)
	} else {
		b.margin, b.behind = b.margin+px(room), b.behind+px(end)
	}
}

func pxHigh(s *sets, l *look, of property) float64 {
	n, _ := s.px(of, l.size, screenHigh)
	return n
}

// halfLine is how large a margin is that shows as an empty line: half of one.
const halfLine = 8
