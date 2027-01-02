package mailread

import (
	"strconv"
	"strings"

	"golang.org/x/net/html"
)

// walk goes through the tree of a page, and writes on a sheet what a person sees of it.
type walk struct {
	*sheet
	page  *page
	path  []step  // the elements around, the outermost first, with the one that is read
	lists []int   // for each list around, the number of its next item, 0 where it has none
	along float64 // how far an indent and the margins on the line move what comes next on it,
	width float64 // how wide at most what stands before that is,
	flow  flow    // and where that line stands on the page
	ink   color   // the color that the page gives to its text, and
	links color   // the one that it gives to its links
}

// step is an element of the path, with what is set for it.
type step struct {
	*element
	sets  sets
	items int // how many elements in it were read so far
}

// showPage writes on s what a person sees of a page.
func (s *sheet) showPage(source string) {
	p := newPage(s.r)
	p.read(source)
	tree, err := p.tree()
	switch {
	case err != nil:
		// Elements stand in one another deeper than the parser goes.
		s.r.sign(SignBrokenPart, 1, "a page with elements too deep in one another")
		s.mark("which of these words a person sees could not be worked out")
		s.showWords(p)
	default:
		p.gather(tree)
		w := &walk{sheet: s, page: p, flow: flow{at: pageMargin}, ink: black, links: color{b: 0xee / 255.0, a: 1}}
		for _, a := range p.whole["body"] {
			if c, ok := oldColor(a.Val); ok && a.Key == "link" {
				w.links = c
			}
		}
		w.children(tree, &firstLook)
		if p.styles.isCut() {
			p.broken = "a page with more style rules than are read"
		}
		if p.broken != "" {
			s.r.sign(SignBrokenPart, 1, p.broken)
		}
	}
	s.end()
	s.left += p.left
}

// showWords writes every text of a page, whatever it looks like.
func (s *sheet) showWords(p *page) {
	z := html.NewTokenizer(strings.NewReader(p.out.String()))
	write := func(text string) {
		seen, tagged := s.r.clean(text)
		s.words(seen)
		s.hide(SignTagLetters, tagged)
	}
	for {
		switch z.Next() {
		case html.ErrorToken:
			return
		case html.TextToken:
			write(string(z.Text()))
		default:
			t := z.Token()
			e := p.startOf(&html.Node{Data: t.Data, Attr: t.Attr})
			if t.Type == html.StartTagToken && !isDropped(e.tag) {
				write(e.text)
			}
			if isBlock(displayOf(e)) || e.tag == "br" {
				s.newline()
			}
		}
	}
}

func (w *walk) children(n *html.Node, l *look) {
	for c := range n.ChildNodes() {
		w.child(c, l)
	}
}

func (w *walk) child(n *html.Node, l *look) {
	switch {
	case n.Type == html.TextNode && w.r.steps < 0: // whether it is seen can't be worked out any more
		w.left += len(n.Data)
	case n.Type == html.TextNode:
		w.text(n.Data, l)
	case n.Type != html.ElementNode:
	case w.r.steps < 0:
		if e := w.page.startOf(n); !isDropped(e.tag) {
			w.left += len(e.text)
		}
		w.children(n, l)
	default:
		w.element(n, l)
	}
}

// text writes a text that has a look.
func (w *walk) text(text string, l *look) {
	filled, down := w.flow.lines.with(text, l), w.flow.next()-w.flow.lines.high
	ends := area{screen, screenHigh}
	switch from := l.x + w.along + w.width; {
	case from >= l.shows.left || l.aside || w.flow.beside:
	case !l.amid():
		ends.wide = l.endOf(text, from) - l.shows.left
	case l.wide >= 0: // no further than its box goes, or than it is long itself
		ends.wide = max(l.endOf(text, from), l.x+max(0, w.along)+l.wide*max(1, l.scale)) - l.shows.left
	}
	if !l.adrift && !w.flow.rough {
		ends.high = down + l.up + filled.high - l.shows.top
	}
	way := l.hidesText(w.along, down, ends)
	if !l.void && (l.kept || strings.Trim(text, " \t\n\f\r") != "") {
		w.flow.fill(filled.high - w.flow.lines.high)
		w.flow.lines = filled
		w.width += l.widthOf(text)
	}
	if way != "" {
		w.conceal(way, text)
		return
	}
	if l.turned && strings.TrimSpace(text) != "" {
		w.r.sign(SignDirection, 1, w.r.name(text, maxExample))
	}
	if l.kept {
		first := true
		for line := range strings.SplitSeq(text, "\n") {
			if !first {
				w.lineEnd()
			}
			w.plain(line)
			first = false
		}
		return
	}
	seen, tagged := w.r.clean(text)
	if len(w.now) == 0 && strings.Contains(text, "\u00a0") && strings.TrimSpace(seen) == "" {
		w.gap = true // a line with only a blank on it, which Word writes for an empty one
	}
	w.words(seen)
	w.hide(SignTagLetters, tagged)
}

// conceal hides a text. The characters without width in it are not counted: newsletters
// fill their hidden line with hundreds of them.
func (s *sheet) conceal(way SignKind, text string) {
	seen, odd := cleaned(text)
	s.r.sign(SignTagLetters, odd.letters, odd.tagged)
	s.hide(way, seen)
	s.hide(SignTagLetters, odd.tagged)
}

// element writes what stands in n, which stands in an element with the look up.
func (w *walk) element(n *html.Node, up *look) {
	e := w.page.startOf(n)
	if last := len(w.path) - 1; last >= 0 {
		w.path[last].items++
	}
	if kind, _ := e.get("type"); e.tag == "input" && lowered(kind) == "hidden" { // which no style shows
		return
	}
	w.path = append(w.path, step{element: &e.element})
	defer func() { w.path = w.path[:len(w.path)-1] }()
	l, b := w.look(e, w.styled(e), up)
	down := w.flow.next()
	if n.Namespace == "" && isDropped(e.tag) && l.hides(0, down) != "" {
		return
	}
	own := l.hides(w.along, down) == "" && !b.narrow && !b.low // whether the element itself is seen, whatever is in it
	empty := isEmpty(e) && !l.void
	if empty {
		l.shut()
	}
	b.gone, b.none = l.way != "", b.none || up.void
	around := w.enter(&l, &b)
	if empty {
		w.flow.fill(max(b.high, anyHigh))
	}
	if !b.none {
		way, _ := e.get("align")
		w.flow.beside = w.flow.beside || ownSize(e.tag) && lowered(way) == "left"
		w.flow.rough = w.flow.rough || b.pushes || ownSize(e.tag) && (e.tag != "img" || b.high == 0) || e.tag == "hr" ||
			strings.HasPrefix(b.display, "table")
	}
	seen, line := w.seen, len(w.lines)
	if own && isFrame(e) {
		w.mark("a page in a frame, which was not read")
	}
	switch e.tag {
	case "br":
		if l.way == "" {
			w.lineEnd()
			w.along, w.width = l.again, 0
		}
		if w.flow.lines.many > 0 {
			w.flow.lines = lines{}
		} else if !l.void { // an empty one
			w.flow.fill(l.lineHigh())
		}
	case "hr":
		if l.way == "" {
			w.gap = true
			w.flow.fill(halfLine)
		}
		w.inside(n, e, &l)
	case "img", "area":
		w.picture(e, &l, &b)
	case "input":
		w.input(e, &l, &b)
	case "a":
		said := w.said
		w.said = nil
		w.inside(n, e, &l)
		if w.seen > seen {
			w.leads(w.linkOf(e, "href"), string(w.said), line)
		}
		w.said = said
	case "blockquote":
		w.end()
		w.quote++
		w.history(n, e, &l)
		w.end()
		w.quote--
	case "ul", "ol", "menu", "dir":
		w.list(n, e, &l)
	case "li":
		if l.way == "" {
			w.item = w.bullet(e)
		}
		w.marker(e, &l, &b, up)
		w.inside(n, e, &l)
		w.item = ""
	case "tr":
		w.row(n, e, &l)
	case "details":
		w.folded(n, e, &l)
	case "option", "optgroup":
		w.choice(n, e, &l)
	case "textarea":
		w.content(n, e, &l)
		if words, _ := e.get("placeholder"); strings.Trim(e.text, "\r\n") == "" {
			w.hint(e, words, &l)
		}
	default:
		w.marker(e, &l, &b, up)
		w.history(n, e, &l)
	}
	if e.tag == "area" && w.seen > seen {
		w.leads(w.linkOf(e, "href"), "", line)
	}
	if _, ok := e.get("formaction"); ok && w.seen > seen { // a button that leads elsewhere than its form
		w.leads(w.linkOf(e, "formaction"), "", line)
	}
	w.leave(&b, around)
	if ownSize(e.tag) && !b.none && (b.inLine() || e.tag == "textarea") {
		w.width += screen // nobody knows how wide
	}
	if e.tag == "form" && w.seen > seen {
		w.leads(w.linkOf(e, "action"), "", line)
		w.newline()
	}
}

// spot is where the next word of a page stands.
type spot struct {
	along, width float64
	flow         flow
}

// enter has a box begin that looks like l, and returns the spot for what stands beside it.
func (w *walk) enter(l *look, b *box) spot {
	around := spot{w.along, w.width, w.flow}
	switch {
	case b.none:
		return around
	case b.inLine():
		w.along = further(w.along, b.margin)
		w.hold(l, b)
		return around
	case isBlock(b.display):
		if !b.gone { // else it takes its place all the same, but no line
			w.newline()
			w.gap = w.gap || b.above
		}
		l.x += b.margin
	default: // a box in a line, which has lines of its own
		around.along = further(around.along, b.margin)
		l.x += around.along
	}
	w.along, w.width = l.indent, 0
	if b.free {
		if w.flow = (flow{at: w.flow.next(), rough: w.flow.rough}); b.placed {
			w.flow = flow{at: b.begins}
		}
	}
	w.flow.begin(b)
	if top := w.flow.next() + l.up - b.sides[sideTop].room; b.cuts {
		if !l.adrift && !w.flow.rough {
			top = max(top, l.shows.top)
		}
		l.shows.top, l.adrift, w.flow.rough, w.flow.beside = top, false, false, false
	}
	if b.mixed {
		l.aside, l.adrift = true, true
	}
	w.hold(l, b)
	return around
}

// hold has a box that looks like l say where one in it stands that has a place of its own.
func (w *walk) hold(l *look, b *box) {
	if !b.holds && !b.pins {
		return
	}
	before, behind := b.beside(l)
	over, under := b.sides[sideTop].room, b.sides[sideBottom].room
	in := holder{
		area: area{-1, -1}, shows: l.shows, x: l.x - before.room, y: w.flow.next() + l.up - over, down: l.y,
		aside: l.aside, adrift: l.adrift || w.flow.rough, box: true,
	}
	if b.inLine() { // and nobody knows how large it is
		in.x, in.aside = in.x+w.along, in.aside || l.amid() || w.width > 0 || w.flow.beside
	} else {
		if l.wide >= 0 {
			in.wide = before.room + l.wide + behind.room
		}
		if l.high >= 0 {
			in.high = over + l.high + under
		}
	}
	if l.places = in; b.pins {
		l.pins = in
	}
}

// leave has the last box end, beside which the next word stands at around.
func (w *walk) leave(b *box, around spot) {
	if b.none {
		return
	}
	if b.inLine() {
		w.along = further(w.along, b.behind)
		return
	}
	block := isBlock(b.display)
	if block && !b.gone {
		w.newline()
		w.gap = w.gap || b.below
	}
	w.flow.end(b)
	if b.cuts {
		w.flow.rough, w.flow.beside = w.flow.rough || around.flow.rough, around.flow.beside
	}
	if b.free {
		inner := w.flow
		if w.flow = around.flow; b.floats {
			w.flow.at, w.flow.rough, w.flow.beside = max(w.flow.at, inner.at), w.flow.rough || inner.rough, w.flow.beside || b.shoves
		}
	}
	switch w.along, w.width = around.along, around.width; {
	case block && !b.free: // a new line begins
		w.along, w.width = 0, 0
	case !block:
		w.along, w.width = further(w.along, b.behind), w.width+b.wide
	}
}

// further is how far along its line a text stands behind a margin. A line that is full goes
// on below, so many small margins never move a text out of sight.
func further(along, margin float64) float64 {
	if along += margin; along >= screen && margin < screen {
		return 0
	}
	return along
}

// inside writes what stands in an element, and what a style writes before and behind it.
func (w *walk) inside(n *html.Node, e *start, l *look) {
	w.written(&w.page.styles.before, e, l)
	w.content(n, e, l)
	w.written(&w.page.styles.after, e, l)
}

// content writes what stands in an element.
func (w *walk) content(n *html.Node, e *start, l *look) {
	if e.text != "" {
		w.text(e.text, l)
	}
	w.children(n, l)
}

// written writes the text that the rules of a style write in an element, the last one of the
// path.
func (w *walk) written(all *rules, e *start, up *look) {
	if all.byTag == nil && all.byID == nil && all.byClass == nil {
		return
	}
	var s sets
	if w.match(e, all, &s); !s[cssContent].says() || s[cssContent].is("none", "normal") || !w.pays(s[cssContent].text) {
		return
	}
	l, b := w.look(&start{}, &s, up)
	if s[cssContent].text == "" && (b.free || l.void) {
		return
	}
	b.gone, b.none = l.way != "", b.none || up.void
	around := w.enter(&l, &b) // one without a word moves what stands around it as well
	if s[cssContent].text != "" || s[cssContent].n == 1 {
		w.text(s[cssContent].text, &l)
		w.flow.fill(0)
	}
	w.leave(&b, around)
}

// pays is whether there is room for a text that a style writes: here alone a few bytes of a page can write many.
func (w *walk) pays(text string) bool {
	if w.r.page -= len(text); w.r.page < 0 {
		w.left += len(text)
		return false
	}
	return true
}

// marker writes the words that a style puts before an item of a list, the last element of the path, which looks like l and
// stands in one that looks like up.
func (w *walk) marker(e *start, l *look, b *box, up *look) {
	if l.display != "list-item" || e.tag == "summary" && w.path[len(w.path)-2].tag != "details" {
		return
	}
	var s sets
	w.match(e, &w.page.styles.marker, &s)
	text := l.marker
	if content := s[cssContent]; content.says() && !content.is("normal") {
		text = content.text
	}
	inside := l.inside || e.tag == "li" && len(w.lists) == 0 // as in every browser
	if text == "" || !w.pays(text) {
		if inside {
			w.width += 3 * l.size // where the point stands
		}
		return
	}
	// Nothing but its letters can look another way (CSS Lists, section 3.1).
	words, _ := w.look(&start{}, &sets{cssColor: s[cssColor], cssFill: s[cssFill], cssFontSize: s[cssFontSize]}, l)
	if inside {
		w.text(text, &words)
		return
	}
	// It ends where the box of the item begins, and stands on what is behind that.
	before, _ := b.beside(l)
	words.ground, words.paint, words.cut = up.ground, up.paint, up.cut
	around := spot{w.along, w.width, w.flow}
	words.x, words.single, w.along = words.x-before.wide()-words.widthOf(text), true, 0
	w.text(text, &words)
	w.along, w.width, w.flow = around.along, around.width, around.flow
}

// hint writes the words in an empty field, the last element of the path, which looks like up.
func (w *walk) hint(e *start, text string, up *look) {
	s := sets{cssColor: {value: &value{paint: []color{hintGray}}}}
	w.match(e, &w.page.styles.hint, &s)
	s[cssDisplay] = set{value: &value{word: "inline-block"}} // no style takes it out of the field
	l, b := w.look(&start{}, &s, up)
	b.gone, b.none = l.way != "", up.void
	around := w.enter(&l, &b)
	w.text(text, &l)
	w.leave(&b, around)
}

// folded writes what stands in an element that shows only its heading until it is opened.
func (w *walk) folded(n *html.Node, e *start, l *look) {
	shut := *l
	if _, open := e.get("open"); !open {
		shut.shut()
	}
	w.written(&w.page.styles.before, e, l)
	headed := false
	for c := range n.ChildNodes() {
		if !headed && c.Type == html.ElementNode && c.Data == "summary" {
			headed = true
			w.child(c, l)
			continue
		}
		w.child(c, &shut)
	}
	w.written(&w.page.styles.after, e, l)
}

// shut is a look that nobody sees, if it was not one already, and that takes no room.
func (l *look) shut() {
	l.void = true
	if l.way == "" {
		l.way = SignNotShown
	}
}

// choice writes a choice of a list, or several with a heading. A label stands in place of
// what stands in a choice.
func (w *walk) choice(n *html.Node, e *start, l *look) {
	label, _ := e.get("label")
	if label = strings.TrimSpace(label); label != "" {
		shown := *l
		shown.list = false
		w.text(label, &shown)
		if w.newline(); e.tag == "option" {
			l.shut()
		}
	}
	w.content(n, e, l)
}

// history writes what stands in an element that may hold an earlier message.
func (w *walk) history(n *html.Node, e *start, l *look) {
	was := w.old
	if e.inside || e.behind {
		w.end()
		w.old = true
	}
	w.inside(n, e, l)
	if e.inside {
		w.end()
		w.old = was
	}
}

// isHistory is whether an element holds an earlier message, or all that stands behind it
// belongs to one, by the marks that mail programs leave.
func isHistory(e *start) (inside, behind bool) {
	for _, class := range e.classes {
		class = lowered(class)
		if strings.HasSuffix(class, "_quote") || strings.HasSuffix(class, "_quoted") || class == "gmail_quote_container" ||
			class == "moz-cite-prefix" || class == "moz-forward-container" {
			return true, false
		}
	}
	if kind, _ := e.get("type"); e.tag == "blockquote" && strings.EqualFold(kind, "cite") {
		return true, false
	}
	// Outlook puts x_ before the IDs of a message that it quotes.
	id := strings.TrimLeft(lowered(e.id), "x_")
	return false, id == "divrplyfwdmsg" || id == "appendonsend"
}

// maxAlt is how many letters the words are cut to that stand for a picture: a paragraph.
const maxAlt = 500

// picture writes what stands in place of a picture for a person who does not load it.
func (w *walk) picture(e *start, l *look, b *box) {
	alt, ok := e.get("alt")
	if !ok {
		alt, _ = e.get("title")
	}
	way := l.hides(w.along, w.flow.next())
	if !l.void {
		if w.flow.fill(l.lineHigh()); b.high == 0 {
			w.flow.fill(anyHigh)
		}
	}
	if way == "" && (b.narrow || b.low) {
		way = SignNoRoom
	}
	if way != "" {
		w.conceal(way, alt)
		return
	}
	if alt = w.r.name(alt, maxAlt); alt == "" {
		w.mark("picture")
	} else {
		w.mark("picture: " + alt)
	}
}

// input writes what stands in a field or on a button of a form.
func (w *walk) input(e *start, l *look, b *box) {
	kind, _ := e.get("type")
	switch strings.ToLower(kind) {
	case "image":
		w.picture(e, l, b)
		return
	case "checkbox", "color", "file", "radio", "range":
		return
	}
	value, _ := e.get("value")
	shows := true
	switch lowered(kind) {
	case "password": // which shows as many dots
		shows = false
	case "date", "datetime-local", "month", "number", "time", "week": // which show nothing but such a one
		shows = strings.Trim(value, "0123456789-+.:eTW") == ""
	}
	if !shows && value != "" {
		shut := *l
		shut.shut()
		l = &shut
	} else if value == "" {
		switch lowered(kind) {
		case "button", "date", "datetime-local", "month", "reset", "submit", "time", "week": // which have no such words
		default:
			value, _ = e.get("placeholder")
			w.hint(e, " "+value+" ", l)
			return
		}
	}
	w.text(" "+value+" ", l)
}

// list writes the items of a list.
func (w *walk) list(n *html.Node, e *start, l *look) {
	number := 0
	if e.tag == "ol" {
		number = 1
		if from, ok := e.get("start"); ok {
			if at, err := strconv.Atoi(strings.TrimSpace(from)); err == nil {
				number = at
			}
		}
	}
	w.lists = append(w.lists, number)
	w.inside(n, e, l)
	w.lists = w.lists[:len(w.lists)-1]
}

// bullet is what stands before the next item, which is e.
func (w *walk) bullet(e *start) string {
	last := len(w.lists) - 1
	if last < 0 || w.lists[last] == 0 {
		return strings.Repeat("  ", min(max(last, 0), maxBlanks/2)) + "- "
	}
	if from, ok := e.get("value"); ok {
		if at, err := strconv.Atoi(strings.TrimSpace(from)); err == nil {
			w.lists[last] = at
		}
	}
	w.lists[last]++
	return strings.Repeat("  ", min(last, maxBlanks/2)) + strconv.Itoa(w.lists[last]-1) + ". "
}

// row writes the cells of a row, on one line where each has at most one.
func (w *walk) row(n *html.Node, e *start, l *look) {
	w.written(&w.page.styles.before, e, l)
	defer w.written(&w.page.styles.after, e, l)
	w.newline()
	if l.way != "" {
		w.children(n, l)
		return
	}
	from, gap := len(w.lines), w.gap
	around, low := w.flow, 0.0 // the cells all begin there, and the lowest says how high the row is
	var ends []int
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != html.ElementNode {
			continue
		}
		w.flow = flow{at: around.next(), rough: true}
		w.element(c, l)
		w.newline()
		low = max(low, w.flow.next()-around.next())
		ends = append(ends, len(w.lines))
	}
	w.flow = around
	w.flow.rough = true
	w.flow.fill(low)
	w.join(from, ends, gap)
}

// displayOf is how an element stands among others where no style says so. Those that a
// browser keeps out of sight can be shown by a style.
func displayOf(e *start) string {
	switch e.tag {
	case "base", "datalist", "head", "noframes", "rp", "script", "style", "title":
		return "none"
	case "address", "article", "aside", "blockquote", "body", "center", "dd", "details", "dialog", "dir", "div", "dl", "dt",
		"fieldset", "figcaption", "figure", "footer", "form", "h1", "h2", "h3", "h4", "h5", "h6", "header", "hgroup", "hr",
		"html", "legend", "listing", "main", "marquee", "menu", "nav", "ol", "optgroup", "option", "p", "plaintext", "pre",
		"search", "section", "textarea", "ul", "xmp":
		if _, open := e.get("open"); e.tag == "dialog" && !open {
			return "none"
		}
		return e.popped("block")
	case "li", "summary":
		return e.popped("list-item")
	case "table":
		return "table"
	case "caption":
		return "table-caption"
	case "tr":
		return "table-row"
	case "td", "th":
		return "table-cell"
	case "tbody", "tfoot", "thead":
		return "table-row-group"
	case "button", "img", "input", "select":
		return e.popped("inline-block")
	}
	return e.popped("inline")
}

// popped is display, or none for an element that shows only when somebody asks for it.
func (s *start) popped(display string) string {
	if _, ok := s.get("popover"); ok {
		return "none"
	}
	return display
}

// isBlock is whether an element with this display has lines of its own.
func isBlock(display string) bool {
	return !strings.Contains(display, "inline") && display != "contents" && display != "ruby" && display != "run-in" &&
		display != "none"
}

// usualMargin is how high the empty line around an element is where no style says so, in the size of its letters, or 0
// where there is none (HTML, section 15.3).
func usualMargin(tag string) float64 {
	switch tag {
	case "blockquote", "dl", "figure", "h3", "listing", "ol", "p", "plaintext", "pre", "ul", "xmp":
		return 1
	case "h1":
		return 0.67
	case "h2":
		return 0.83
	case "h4":
		return 1.33
	case "h5":
		return 1.67
	case "h6":
		return 2.33
	}
	return 0
}

// isEmpty is whether nothing shows of what stands in an element, whatever a style says: what
// is there for programs that can't show the element itself, and what is only a pattern. Few
// mail programs show a drawing that is written into a page.
func isEmpty(e *start) bool {
	switch e.tag {
	case "audio", "math", "meter", "noembed", "progress", "svg", "template", "video":
		return true
	}
	return isFrame(e)
}

// isFrame is whether an element shows another page in place of what stands in it. An <object>
// does so where nothing has to be loaded for it: an address that holds the page, one of the
// page around it, or none beside a type that a browser shows.
func isFrame(e *start) bool {
	switch e.tag {
	case "embed", "iframe":
		return true
	case "object":
		address, _ := e.get("data")
		kind, _ := e.get("type")
		address, kind = lowered(strings.TrimSpace(address)), lowered(strings.TrimSpace(kind))
		if address == "" {
			return strings.HasPrefix(kind, "text/") || strings.HasPrefix(kind, "image/") || strings.Contains(kind, "xml")
		}
		return address[0] == '#' || address[0] == '?' || strings.HasPrefix(address, "about:") || strings.HasPrefix(address, "data:")
	}
	return false
}
