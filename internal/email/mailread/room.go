package mailread

import (
	"strings"
)

// widths and heights say how large a box is in one direction, and how large at most and at least.
var (
	widths  = [3]property{cssWidth, cssMaxWidth, cssMinWidth}
	heights = [3]property{cssHeight, cssMaxHeight, cssMinHeight}
)

// area is how large the content of a box is, each less than nothing where nobody knows.
type area struct{ wide, high float64 }

// extent is how large the content of a box is in one direction, and how much room it has from there to where it ends. Both
// are less than nothing where that goes by what stands in it. auto is its size where nothing else says one, and known
// whether a share of whole is a size.
func (s *sets) extent(l *look, of *[3]property, before, behind side, whole, auto float64, known bool) (content, room float64) {
	px := func(at int) (float64, bool) {
		n, ok := s.px(of[at], l.size, whole)
		return n, ok && (known || !s[of[at]].share)
	}
	size, ok := px(0)
	border := ok && s[cssBoxSizing].is("border-box")
	if !ok {
		size = auto
	}
	if most, ok := px(1); ok && (size < 0 || most < size) {
		size = most
	}
	if least, ok := px(2); ok && size >= 0 {
		size = max(size, least)
	}
	switch {
	case size < 0 || s[of[2]].is("min-content", "max-content", "fit-content"):
		return -1, -1
	case border:
		size = max(0, size-before.wide()-behind.wide())
	}
	return size, size + behind.room
}

// knows is whether a share of the height of the box that l stands in is one of a known height.
func (l *look) knows(p *page) bool { return l.high >= 0 || p.styles.old }

// given is how large the content of a box is by what it stands in where it says no size itself, or less than nothing. That
// is as small as one can get that cuts off the rest, and only for such a one it matters.
func (w *walk) given(e *start, s *sets, l, up *look, b *box) (across, down float64) {
	if b.free || ownSize(e.tag) {
		return -1, -1
	}
	// inside is what is left of a size between the margins and the sides of the box.
	inside := func(size float64, first, last property, before, behind side) float64 {
		if size < 0 {
			return size
		}
		above, _ := s.px(first, l.size, screen)
		below, _ := s.px(last, l.size, screen)
		return max(0, size-above-below-before.wide()-behind.wide())
	}
	across, down = -1, -1
	if isBlock(b.display) && !strings.HasPrefix(b.display, "table") {
		across = up.wide
	}
	if setsApart(up.display) {
		down = up.high
	}
	switch {
	case !setsApart(up.display):
	case strings.HasSuffix(up.display, "grid"):
		if w.path[len(w.path)-2].items == 1 { // the others are in any of its rows and columns
			if up.across >= 0 {
				across = up.across
			}
			if up.down >= 0 {
				down = up.down
			}
		}
	default:
		main, whole := cssWidth, up.wide
		if up.column {
			main, whole = cssHeight, up.high
		}
		if basis := s[cssBasis]; basis.says() && !basis.is("auto") {
			if s[main] = basis; basis.share && up.column && whole < 0 { // as large as what stands in it, as for a word
				s[main] = set{}
			}
		}
		if s[cssGrow].says() && s[cssGrow].n > 0 && (!up.column || whole >= 0) { // it takes the room that is left
			s[main] = set{}
		}
	}
	return inside(across, cssMarginLeft, cssMarginRight, b.sides[sideLeft], b.sides[sideRight]),
		inside(down, cssMarginTop, cssMarginBottom, b.sides[sideTop], b.sides[sideBottom])
}

// lengthOf is how many signs there are in a text, of which several blanks show as one.
func (l *look) lengthOf(text string) (signs int) {
	blank := false
	for _, c := range text {
		was := blank
		if blank = strings.ContainsRune(" \t\n\f\r", c); l.kept || !was || !blank {
			signs++
		}
	}
	return signs
}

// widthOf is how wide a text is at most that looks like l, all on one line.
func (l *look) widthOf(text string) float64 {
	wide := float64(l.lengthOf(text)) * (l.size + max(0, l.letters) + max(0, l.words)) * max(1, l.scale)
	if l.kept && strings.Contains(text, "\t") { // nobody knows how far that goes
		wide += screen
	}
	return wide
}

// endOf is how far to the right a text ends at most that looks like l and begins at from, behind others on its line.
func (l *look) endOf(text string, from float64) float64 {
	if l.kept && strings.Contains(text, "\n") { // where another line begins at the side
		from = max(from, l.x)
	}
	wide := l.widthOf(text)
	if l.wide >= 0 && !l.single {
		longest := 0.0
		for word := range strings.FieldsSeq(text) {
			longest = max(longest, l.widthOf(word))
		}
		wide = min(wide, max(from, l.x)+max(l.wide*max(1, l.scale), longest)-from)
	}
	return from + wide
}

// ownSize is whether an element is never smaller than what it shows, whatever it stands in.
func ownSize(tag string) bool {
	switch tag {
	case "audio", "button", "canvas", "embed", "fieldset", "iframe", "img", "input", "math", "meter", "object", "progress", "select", "svg",
		"textarea", "video":
		return true
	}
	return false
}

// fit reads how large an element is, and whether it has room for what stands in it. gone is
// whether nothing of it is left anyway.
func (w *walk) fit(e *start, s *sets, l, up *look, b *box, gone bool) {
	// Less than half a letter of a line, or of its beginning, says nothing to anybody. A
	// picture says little in place of one, and many a small one has words.
	room := max(tiny, l.size/2)
	if e.tag == "img" {
		room = tiny
	}
	at := l.x + b.margin
	if !isBlock(b.display) {
		at += w.along
	}
	// A line of text and a cell of a table are as large as what stands in them. What a
	// small box does not cut off shows as well, and what it cuts off to one side it does to
	// the other, unless it is by clip.
	boxed := !b.inLine() && !strings.HasPrefix(b.display, "table")
	paints := boxed && (s[cssContents].is("auto") || s[cssContain].says() && s[cssContain].n == 1 || s[cssClipPath].says() && s[cssClipPath].m == 1)
	isPage := e.tag == "html" || e.tag == "body" // which cut off nothing by themselves, but for the window
	cuts := func(of, other property) bool {
		return paints || boxed && (e.tag == "marquee" || s[of].says() && !s[of].is("visible") || s[other].scrolls())
	}
	across, down := w.given(e, s, l, up, b)
	// One that is set apart is as large as if nothing stood in it. It then has no height, and no width but that of its line.
	empty := 0.0
	for _, of := range []property{cssContain, cssContainer} {
		if s[of].says() {
			empty = max(empty, s[of].m)
		}
	}
	inRow := setsApart(up.display) && !up.column && !strings.HasSuffix(up.display, "grid")
	if boxed && empty > 0 && (b.free || inRow || !isBlock(b.display)) && !b.stretched {
		across, _ = s.px(cssEmptyWidth, l.size, screen)
	}
	if boxed && empty == 2 {
		down, _ = s.px(cssEmptyHeight, l.size, screenHigh)
	}
	if strings.HasSuffix(b.display, "grid") && (!s[cssRows].says() || s[cssRows].is("none")) && s.track(cssRows, cssMoreRows, l, screenHigh) == 0 { // so has each row
		down = 0
	}
	// What a share of it counts of is the box around it, or the one that places it, and the screen where nobody knows.
	wider, higher, known := up.wide, up.high, up.knows(w.page)
	if s[cssPosition].is("absolute", "fixed") {
		in := up.holds(s)
		wider, higher, known = in.wide, in.high, true
	}
	if wider < 0 {
		wider = screen
	}
	if higher < 0 {
		higher = screenHigh
	}
	before, behind := b.beside(l)
	over, under := b.sides[sideTop], b.sides[sideBottom]
	wide, width := s.extent(l, &widths, before, behind, wider, across, true)
	high, height := s.extent(l, &heights, over, under, higher, down, known)
	if ratio := s[cssRatio]; boxed && ratio.says() && ratio.n > 0 && (setsApart(b.display) || s[cssOverflowX].scrolls() || s[cssOverflowY].scrolls()) {
		if wide < 0 {
			wide = wider
		}
		if own, _ := s.extent(l, &heights, over, under, higher, -1, known); own < 0 {
			high, height = s.extent(l, &heights, over, under, higher, wide/ratio.n, known)
		} else {
			wide, width = s.extent(l, &widths, before, behind, wider, own*ratio.n, true)
		}
	}
	if b.wide = screen; wide >= 0 && !strings.HasSuffix(b.display, "table") {
		b.wide = before.wide() + wide + behind.wide()
	}
	b.narrow, b.low = b.narrow || width >= 0 && width <= room, height >= 0 && height <= room
	if s[cssHeight].says() && s[cssHeight].word == "" && height >= 0 {
		b.high = over.wide() + high + under.wide()
	} else if least, ok := s.px(cssMinHeight, l.size, higher); ok {
		b.least = over.wide() + least + under.wide()
	}
	cutX, cutY := cuts(cssOverflowX, cssOverflowY), cuts(cssOverflowY, cssOverflowX)
	holdsBack := cutX || isField(e.tag) && e.tag != "button" || b.display == "table-cell" && (s[cssOverflowX].scrolls() || s[cssOverflowY].scrolls())
	if b.cuts = cutY && !isPage; holdsBack && !isPage {
		if left := at + before.line; l.aside || w.flow.beside { // which has such a box stand behind the other
			l.shows.left = left
		} else {
			l.shows.left = max(l.shows.left, left)
		}
		l.aside = false
	}
	if cutX {
		if width >= 0 {
			l.shows.edge = min(l.shows.edge, at+before.wide()+width)
		}
		l.shows.edge, gone = min(l.shows.edge, at+screen), gone || b.narrow
	}
	if cutY {
		l.flat, l.void, gone = height < 0, l.void || b.low, gone || b.low
	} else if boxed && height >= 0 {
		l.flat = false
	}
	if !b.inLine() { // what stands in a line stands in the box around that
		if l.wide, l.high = wide, high; strings.HasPrefix(b.display, "table") { // at least as large as what stands in it
			if l.wide = -1; high > 0 {
				l.high = screenHigh
			}
		}
		if l.high < 0 && w.page.styles.old && isPage { // as high as the window, in a page of old
			l.high = screenHigh
		}
		l.across, l.down = -1, -1
		l.column = setsApart(b.display) && !strings.HasSuffix(b.display, "grid") && s[cssItems].is("column")
		if strings.HasSuffix(b.display, "grid") {
			l.across, l.down = s.track(cssColumns, cssMoreColumns, l, screen), s.track(cssRows, cssMoreRows, l, screenHigh)
		}
	}
	b.bare = boxed && !isPage && !cutX && !cutY && (b.narrow && before.wide()+behind.wide() <= tiny || b.low && over.wide()+under.wide() <= tiny)
	b.apart = cutX || cutY || b.display != "block" && b.display != "list-item" || e.tag == "fieldset"
	gone = gone || s[cssPosition].is("absolute", "fixed") && s[cssClip].says() && s[cssClip].n == 1 || s[cssClipPath].says() && s[cssClipPath].n == 1
	if gone && l.way == "" {
		l.way = SignNoRoom
	}
	if (boxed || b.display == "table-cell" || b.display == "table-caption") && s[cssContents].is("hidden") {
		l.shut()
	}
}

// track is how large the first row or column of a grid is, or less than nothing where that goes by what stands in it.
// more is what it has where it names none.
func (s *sets) track(of, more property, l *look, whole float64) float64 {
	if !s[of].says() || s[of].is("none") {
		of = more
	}
	if n, ok := s.px(of, l.size, whole); ok {
		return n
	}
	return -1
}
