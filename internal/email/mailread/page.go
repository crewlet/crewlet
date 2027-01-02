package mailread

import (
	"bytes"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/charset"

	"github.com/crewlet/crewlet/internal/textcut"
)

// How much of a message's pages is read, all of them together. The text that stands behind
// it is counted, and the copy says that it is missing.
const (
	// maxPage is how many bytes of tags and texts are read, twenty times what the copy
	// holds. In 1,200 real pages, of a public corpus, a letter that a person sees comes with
	// eleven bytes at most, and with six in 99 of 100.
	maxPage = 20 * MaxText
	// maxTags is how many tags and texts. In 99 of 100 of those pages there is one for every
	// two letters at most, so 100 KB of text comes with some 50,000.
	maxTags = 100_000
	// maxFlat is how deep elements may stand in one another before a tag counts for more
	// than one: the parser looks through all that are open, and takes about a microsecond
	// longer for every 64. No real page is deeper than 43.
	maxFlat = 64
	// maxNodes is how large the tree of a page may grow. The parser opens an element such
	// as font anew in every paragraph behind the one in which it was not ended, as browsers
	// do: with no limit 32 KB of those make a tree of three million. A node takes some 120
	// bytes, so this is 60 MB.
	maxNodes = 500_000
	// maxSource is how much of a page is looked at, without the files that are written into
	// it: 99 in 100 real pages have at most three bytes for each that is read.
	maxSource = 4 * maxPage
	// maxWord is how long a word may be before it is taken for such a file, a picture in
	// base64 where its address should stand. One would fill the page before its text began.
	// The longest word in a real page has 2,700 characters.
	maxWord = 8 << 10
	// minLine is the shortest line that a program writes base64 in, but for the last one: 76
	// characters are what RFC 2045 allows, and 64 what others write. Between two of them
	// stand a line end and an indent, maxIndent together.
	minLine, maxIndent = 60, 8
	// maxOpen is how many open elements are looked through for the one that an end tag
	// ends: as many as the parser lets stand in one another.
	maxOpen = 512
	// maxSheets is how many <style> elements a page may have. A newsletter has some ten.
	maxSheets = 1_000
)

// ours begins the name of an element that this package writes in place of one that the
// parser would open anew too often.
const ours = "our-"

// page is a page as the parser gets it: the writer's own tags in their order, without
// those that the copy has no use for. Which element stands in which is for the parser to
// say, as it does for a browser.
type page struct {
	r      *reader
	out    strings.Builder
	styles styles
	base   origin // where its links begin, by its <base> element
	left   int    // how many bytes of its text were not read
	broken string // why it is read more simply than a browser reads it, if it is
	begun  bool   // whether something was read that no <!doctype> stands behind
	named  bool   // whether its header says its character set, or it was counted as in one that nobody knows

	starts []*start                    // the start tags in it, equal ones once
	places map[string]int              // where each stands in them
	plain  map[string]*start           // the ones without attributes, by their names
	whole  map[string][]html.Attribute // what every <html> and every <body> says

	open   []opened // the elements that are open, as far as the tags tell
	tables int      // how many of them are tables
	sheets int      // how many styles were read

	// The parser keeps a list of the elements such as <font> that were not ended in their
	// turn, and opens all of them anew in every paragraph. held is how long that list can be
	// by now, and room how long it may be, so that the tree stays below maxNodes. An element
	// may be on it even when it was ended, if that was out of turn: that can be so for the
	// first unsure ones of open.
	held, room, unsure int
}

func newPage(r *reader) *page {
	p := &page{r: r, places: map[string]int{}, plain: map[string]*start{}, whole: map[string][]html.Attribute{}}
	p.styles.variables = map[string][]token{}
	return p
}

// tree is the page as the parser reads it, whose scripts don't run.
func (p *page) tree() (*html.Node, error) {
	return html.ParseWithOptions(strings.NewReader(p.out.String()), html.ParseOptionEnableScripting(false))
}

// start is what this package reads of a start tag. Whatever takes time that grows with the
// tag is worked out here, once: the parser may open one element anew in every paragraph.
type start struct {
	element
	attributes []html.Attribute
	text       string        // what stands in an element that holds nothing but text
	old        []declaration // what its attributes set of its style
	own        []declaration // and what its style sets, once that was asked
	asked      bool
	leads      *link // where it leads, once that was asked
	// inside is whether it holds an earlier message, and behind whether all that stands
	// behind it does.
	inside, behind bool
}

// opened is an element that was not ended yet.
type opened struct {
	name   string
	as     string // what it was written as
	reopen bool   // whether the parser may open it anew
	cell   bool   // whether it is a cell of a table, in which nothing outside is opened anew
	space  string // svg or math where it is a part of such a drawing
	drawn  bool   // and whether what stands right in it is read by the rules of those
	closed bool   // whether an end tag in it ends nothing that is around it,
	block  bool   // or at least that of one like <span> does not
}

// get is an attribute, and whether there is one.
func (s *start) get(name string) (string, bool) {
	for _, a := range s.attributes {
		if a.Key == name {
			return a.Val, true
		}
	}
	return "", false
}

// withoutFiles is a page without the files in base64 that are written into it. Words as
// long that are none are taken out too, and counted.
func withoutFiles(page []byte) (rest []byte, left int) {
	copied := 0
	for at := 0; at < len(page); {
		// Lines of base64, with nothing but a line end and an indent between them.
		end, next := at, at
		for {
			from := next
			for next < len(page) && (base64Digit(page[next]) >= 0 || strings.IndexByte("=-_%", page[next]) >= 0) {
				next++
			}
			if next-from < minLine {
				break
			}
			end = next
			for next < min(len(page), end+maxIndent) && strings.IndexByte(" \t\r\n", page[next]) >= 0 {
				next++
			}
		}
		if end-at > maxWord {
			rest = append(rest, page[copied:at]...)
			copied = end
			if !bytes.HasSuffix(bytes.TrimRight(page[:at], " \t\r\n"), []byte("base64,")) {
				left += end - at
			}
		}
		at = next + 1
	}
	if copied == 0 {
		return page, 0
	}
	return append(rest, page[copied:]...), left
}

// read reads the source of the page as far as the limits go. Its styles are read to the
// end, since one of them can hide what stands before it.
func (p *page) read(source string) {
	p.room = maxNodes / min(maxTags, 2*strings.Count(source, "<")+1)
	p.styles.old = true // until it says otherwise
	z := html.NewTokenizer(strings.NewReader(source))
	var raw *start // the element whose text comes next, where that is nothing but text
	for {
		z.AllowCDATA(len(p.open) > 0 && p.open[len(p.open)-1].space != "")
		kind := z.Next()
		p.r.tags -= 1 + min(len(p.open), maxOpen)/maxFlat
		full := p.r.tags < 0 || p.r.page < 0
		switch kind {
		case html.ErrorToken:
			return
		case html.StartTagToken, html.SelfClosingTagToken:
			raw = p.start(z, kind == html.SelfClosingTagToken, full)
		case html.EndTagToken:
			if name, _ := z.TagName(); !full && raw == nil {
				p.end(string(name))
			}
			raw = nil
		case html.DoctypeToken:
			if !p.begun && !isOld(string(z.Raw())) {
				// By it a table ends a paragraph, and the case of a class counts.
				p.out.WriteString("<!doctype html>")
				p.styles.old = false
			}
			p.begun = true
		case html.TextToken:
			text := string(z.Text())
			p.begun = p.begun || strings.TrimSpace(text) != ""
			if raw != nil && isDropped(raw.tag) {
				raw.text = text // of which only the styles are of use, or what a style shows
				continue
			}
			if full {
				p.left += len(text)
				continue
			}
			fits := textcut.Bytes(text, max(0, p.r.page))
			p.left += len(text) - len(fits)
			p.r.page -= len(text)
			if raw != nil {
				raw.text = fits
				continue
			}
			p.out.WriteString(html.EscapeString(fits))
		}
	}
}

// isOld is whether a page with this <!doctype> is read by the rules of old (HTML, sections
// 13.2.5.53 and 13.2.6.4.1). The parser has the list of those that are, and asks for more than
// browsers do in how one is written.
func isOld(doctype string) bool {
	const blanks = " \t\r\n\f"
	rest := strings.TrimLeft(strings.TrimSuffix(doctype[len("<!doctype"):], ">"), blanks)
	end := strings.IndexAny(rest+" ", blanks)
	name, rest := lowered(rest[:end]), strings.Trim(rest[end:], blanks)
	quoted := func() (id string, ok bool) {
		rest = strings.TrimLeft(rest, blanks)
		if rest == "" || rest[0] != '"' && rest[0] != '\'' {
			return "", false
		}
		id, rest, ok = strings.Cut(rest[1:], rest[:1])
		return id, ok
	}
	if name != "html" || rest == "" {
		return name != "html"
	}
	how := lowered(rest[:min(len(rest), len("public"))])
	rest = rest[len(how):]
	id, ok := quoted()
	if how == "system" {
		return !ok || strings.EqualFold(id, "http://www.ibm.com/data/dtd/v11/ibmxhtml1-transitional.dtd")
	}
	if system, more := quoted(); how != "public" || !ok || !more && rest != "" {
		return true
	} else if low := lowered(id); system == "" && (strings.HasPrefix(low, "-//w3c//dtd html 4.01 frameset//") || strings.HasPrefix(low, "-//w3c//dtd html 4.01 transitional//")) {
		return true
	}
	// By the rules of old a table stands in a paragraph.
	tree, err := html.Parse(strings.NewReader(`<!doctype html public "` + strings.ReplaceAll(id, `"`, "") + `" ""><p><table>`))
	if err != nil {
		return true
	}
	for n := range tree.Descendants() {
		if n.Data == "table" {
			return n.Parent.Data == "p"
		}
	}
	return true
}

// isDropped is whether an element holds text that is for programs. It is no loss to the
// copy, unless a style shows it.
func isDropped(tag string) bool { return tag == "script" || tag == "style" || tag == "title" }

// isRaw is whether an element holds nothing but text, in which a tag is none. A page whose
// scripts don't run reads <noscript> like any other element.
func isRaw(tag string) bool {
	switch tag {
	case "iframe", "noembed", "noframes", "plaintext", "script", "style", "textarea", "title", "xmp":
		return true
	}
	return false
}

// drawn is whether the element that is open is read by the rules of drawings, which know no
// element that holds nothing but text.
func (p *page) drawn() bool { return len(p.open) > 0 && p.open[len(p.open)-1].drawn }

// start reads a start tag. It returns the element whose text comes next as nothing but
// text, if it is one.
func (p *page) start(z *html.Tokenizer, closed, full bool) (raw *start) {
	p.begun = true
	word, more := z.TagName()
	name := string(word)
	if name == "image" && !p.drawn() { // which is one of the two names that browsers know a picture by
		name = "img"
	}
	var attributes []html.Attribute
	colored := false // whether it is a <font> that no drawing can hold
	paged := false   // and whether what a formula says of itself in another way is a page
	for more {
		var key, value []byte
		key, value, more = z.TagAttr()
		k := string(key)
		colored = colored || k == "color" || k == "face" || k == "size"
		if v := lowered(string(value)); k == "encoding" && (v == "text/html" || v == "application/xhtml+xml") {
			paged = name == "annotation-xml"
		}
		if isRead(name, k) && !slices.ContainsFunc(attributes, func(a html.Attribute) bool { return a.Key == k }) {
			attributes = append(attributes, html.Attribute{Key: k, Val: string(value)})
		}
	}
	if p.drawn() {
		z.NextIsNotRawText()
		if endsDrawing(name) || name == "font" && colored {
			p.leave()
			switch name {
			case "body", "head", "meta": // of which the parser gets to see this one alone
				p.out.WriteString("<meta>")
			}
		}
	}
	switch name {
	case "html", "body":
		if p.drawn() { // where it is an element like any other
			break
		}
		if p.find(isTemplate, nil) >= 0 {
			return nil // where they say nothing about the page
		}
		for _, a := range attributes {
			if !slices.ContainsFunc(p.whole[name], func(b html.Attribute) bool { return a.Key == b.Key }) {
				p.whole[name] = append(p.whole[name], a)
			}
		}
		return nil
	case "meta":
		p.passOver(attributes)
		return nil
	case "basefont", "bgsound", "col", "frame", "frameset", "head", "keygen", "link", "param", "source", "track", "wbr":
		return nil
	case "noscript":
		z.NextIsNotRawText()
	}
	drawn := p.drawn()
	holds := !drawn && isRaw(name) && name != "plaintext"
	if name == "style" {
		if p.sheets++; p.sheets > maxSheets {
			p.broken = "a page with more styles than are read"
		}
		full = p.sheets > maxSheets
	}
	if full {
		if holds { // its text is counted like any other
			return &start{element: element{tag: name}}
		}
		return nil
	}
	if strings.HasPrefix(name, ours) {
		name = "x" + name // the writer has no use for ours
	}
	e := opened{name: name, as: name, reopen: !drawn && isReopened(name)}
	if drawn {
		e.space = p.open[len(p.open)-1].space
	} else {
		p.imply(name)
		if name == "svg" || name == "math" {
			e.space = name
		}
	}
	if holds {
		raw = newStart(name, attributes, &p.styles)
		p.write(name, p.keep(raw), "></"+name+">")
		return raw
	}
	if name == "plaintext" && !drawn {
		// All that follows is its text, in which the parser opens elements anew. A <pre>
		// stands as it does, and its text can be written like any other.
		e.as = "pre"
		attributes = append(attributes, html.Attribute{Key: "plaintext"})
	}
	e.cell = p.tables > 0 && (name == "td" || name == "th")
	e.drawn = e.space != "" && (!drawn || !holdsPage(e.space, name) && !paged)
	e.closed = !drawn && isClosed(name) || drawn && !e.drawn
	e.block = e.space == "" && isAmong(name, blocks)
	if e.reopen {
		if p.held++; p.held > p.room {
			e.as, e.reopen, p.broken = ours+name, false, "a page with elements that do not end"
			p.held--
		}
	}
	place := -1
	if len(attributes) > 0 {
		place = p.placeOf(name, attributes)
	}
	end := ">"
	if closed {
		end = " />"
	}
	if name == "font" && colored { // what the parser goes by as well
		end = " color" + end
	} else if paged {
		end = " encoding=text/html" + end
	}
	p.write(e.as, place, end)
	switch {
	case !drawn && (name == "area" || name == "base" || name == "br" || name == "embed" || name == "hr" || name == "img" || name == "input"):
	case closed && (drawn || e.drawn): // only in a drawing does a tag such as <g/> end what it begins
	case !drawn && p.tables == 0 && isTablePart(name) && !p.inPattern(): // which is none outside of a table
	default:
		p.open = append(p.open, e)
		if name == "table" {
			p.tables++
		}
	}
	return nil
}

// leave closes the drawing that is open.
func (p *page) leave() {
	for p.drawn() {
		p.close(len(p.open) - 1)
	}
}

func isTemplate(e opened) bool { return e.name == "template" }

// inPattern is whether what comes next stands right in a template, or in a part of a table
// there, where it needs no table around it.
func (p *page) inPattern() bool {
	last := len(p.open) - 1
	return last >= 0 && (isTemplate(p.open[last]) || isTablePart(p.open[last].name))
}

// isTablePart is whether an element stands in a table alone.
func isTablePart(name string) bool {
	switch name {
	case "caption", "colgroup", "tbody", "td", "tfoot", "th", "thead", "tr":
		return true
	}
	return false
}

// isClosed is whether an end tag in an element ends nothing that is around it (HTML, section
// 13.2.4.2).
func isClosed(name string) bool {
	switch name {
	case "applet", "caption", "marquee", "object", "select", "table", "td", "template", "th":
		return true
	}
	return false
}

// isRead is whether an attribute of an element can matter to what a person sees.
func isRead(tag, name string) bool {
	switch name {
	case "action", "alt", "bgcolor", "class", "color", "data", "dir", "formaction", "height", "hidden", "href", "id", "label", "media",
		"open", "placeholder", "popover", "size", "start", "style", "text", "title", "type", "value", "width":
		return true
	case "charset", "content", "http-equiv":
		return tag == "meta"
	case "link":
		return tag == "body"
	}
	return false
}

// passOver counts a page with a <meta> that names a character set which no browser knows. They
// read the page as if that <meta> said nothing, and so does this package ([statedSet]), but
// another program may know the set and show other words.
func (p *page) passOver(attributes []html.Attribute) {
	if p.named {
		return
	}
	meta := start{attributes: attributes}
	set, stated := meta.get("charset")
	if says, _ := meta.get("http-equiv"); !stated && lowered(says) == "content-type" {
		content, _ := meta.get("content")
		set = typeSet(lowered(content))
	}
	set = textcut.Bytes(strings.TrimSpace(set), maxName)
	if known, _ := charset.Lookup(set); known == nil && set != "" {
		p.r.sign(SignUnknownSet, 1, p.r.name(set, maxName))
		p.named = true
	}
}

// typeSet is the character set in the type that a <meta> gives its page, in lower case, or
// nothing. It is found as browsers find it (HTML, "extracting a character encoding from a meta
// element"), wherever it stands in there.
func typeSet(content string) string {
	const blanks = " \t\r\n\f"
	for {
		_, rest, ok := strings.Cut(content, "charset")
		if !ok {
			return ""
		}
		content = strings.TrimLeft(rest, blanks)
		set, ok := strings.CutPrefix(content, "=")
		if !ok {
			continue
		}
		set = strings.TrimLeft(set, blanks)
		quote := set[:min(1, len(set))]
		if quote != `"` && quote != "'" {
			return set[:strings.IndexAny(set+";", ";"+blanks)]
		}
		if set, _, ok = strings.Cut(set[1:], quote); !ok {
			return ""
		}
		return set
	}
}

// holdsPage is whether an element of a drawing holds what is read like a page again (HTML,
// section 13.2.6).
func holdsPage(space, name string) bool {
	switch name {
	case "desc", "foreignobject", "title":
		return space == "svg"
	case "mi", "mn", "mo", "ms", "mtext":
		return space == "math"
	}
	return false
}

// endsDrawing is whether a start tag ends the drawing that it stands in (HTML, section
// 13.2.6.5).
func endsDrawing(name string) bool {
	switch name {
	case "b", "big", "blockquote", "body", "br", "center", "code", "dd", "div", "dl", "dt", "em", "embed", "h1", "h2", "h3", "h4",
		"h5", "h6", "head", "hr", "i", "img", "li", "listing", "menu", "meta", "nobr", "ol", "p", "pre", "ruby", "s", "small", "span",
		"strong", "strike", "sub", "sup", "table", "tt", "u", "ul", "var":
		return true
	}
	return false
}

// isReopened is whether the parser opens such an element anew where the one around it
// ended first (HTML, section 13.2.4.3).
func isReopened(name string) bool {
	switch name {
	case "a", "b", "big", "code", "em", "font", "i", "nobr", "s", "small", "strike", "strong", "tt", "u":
		return true
	}
	return false
}

// keep is the place of a start tag in those of the page, where only that is written: pages
// have the same tag on thousands of elements, and the parser copies what a tag holds.
func (p *page) keep(s *start) (place int) {
	p.starts = append(p.starts, s)
	return len(p.starts) - 1
}

// placeOf is the place of a start tag with these attributes.
func (p *page) placeOf(name string, attributes []html.Attribute) int {
	key := name
	for _, a := range attributes {
		key += "\x00" + a.Key + "\x00" + a.Val
	}
	place, ok := p.places[key]
	if !ok {
		place = p.keep(newStart(name, attributes, &p.styles))
		p.places[key] = place
		p.r.page -= len(key)
	}
	return place
}

// write writes a start tag, with its place where it has attributes.
func (p *page) write(name string, place int, end string) {
	p.out.WriteString("<" + name)
	if place >= 0 {
		p.out.WriteString(" n=" + strconv.Itoa(place))
	}
	p.out.WriteString(end)
	p.r.page -= len(name) + len("<>")
}

// end writes an end tag.
func (p *page) end(name string) {
	switch name {
	case "body", "frameset", "head", "html":
		return
	case "br", "p": // which stand for a start tag as well, and that ends a drawing
		p.leave()
	}
	if strings.HasPrefix(name, ours) {
		name = "x" + name
	}
	as := name
	at := p.find(func(e opened) bool { return e.name == name }, reach(name))
	if at >= 0 {
		as = p.open[at].as
		p.close(at)
	}
	p.out.WriteString("</" + as + ">")
	p.r.page -= len(as) + len("</>")
}

// blocks are the elements beyond which the end tag of one like <span> does not reach (HTML,
// section 13.2.4.2, the special ones), as far as they are of use here.
const blocks = " address article aside blockquote button center dd details dir div dl dt fieldset figcaption figure footer form " +
	"h1 h2 h3 h4 h5 h6 header hgroup li listing main menu nav noscript ol p pre search section summary tbody tfoot thead tr ul "

// reach is what the end tag for name does not reach beyond (HTML, section 13.2.6.4.7).
func reach(name string) func(opened) bool {
	switch {
	case name == "template":
		return func(opened) bool { return false }
	case name == "table" || isTablePart(name):
		return func(e opened) bool { return e.name == "table" || isTemplate(e) }
	case name == "li":
		return func(e opened) bool { return e.closed || e.name == "ol" || e.name == "ul" }
	case name == "p":
		return func(e opened) bool { return e.closed || e.name == "button" }
	case name == "noscript" || !isReopened(name) && !isClosed(name) && !isAmong(name, blocks):
		return func(e opened) bool { return e.closed || e.block }
	}
	return func(e opened) bool { return e.closed }
}

// find is the place of the last open element that is one, not looking beyond one that is
// none it can stand in. It is -1 where there is none.
func (p *page) find(is, stop func(opened) bool) int {
	for at := len(p.open) - 1; at >= max(0, len(p.open)-maxOpen); at-- {
		if is(p.open[at]) {
			return at
		}
		if stop != nil && stop(p.open[at]) {
			break
		}
	}
	return -1
}

// imply ends the element that a start tag ends, such as a cell where the next one begins.
// Old pages have no end tags for those.
func (p *page) imply(name string) {
	named := func(names ...string) func(opened) bool {
		return func(e opened) bool { return slices.Contains(names, e.name) }
	}
	at := -1
	switch name {
	case "td", "th":
		at = p.find(named("tr", "tbody", "tfoot", "thead", "table"), isTemplate) + 1
	case "tr":
		at = p.find(named("tbody", "tfoot", "thead", "table"), isTemplate) + 1
	case "caption", "colgroup", "tbody", "tfoot", "thead":
		at = p.find(named("table"), isTemplate) + 1
	case "li":
		at = p.find(named("li"), holdsItem)
	case "dd", "dt":
		at = p.find(named("dd", "dt"), holdsItem)
	case "option":
		at = p.find(named("option"), func(e opened) bool { return e.closed })
	case "p":
		at = p.find(named("p"), func(e opened) bool { return e.closed || e.name == "button" })
	}
	if at < 0 || at == len(p.open) || at == 0 && isTablePart(name) {
		return
	}
	if name == "th" && slices.ContainsFunc(p.open[at:], named("caption")) {
		p.out.WriteString("</caption>") // which the parser does not know that a <th> ends as well
	}
	p.close(at)
}

// holdsItem is whether an item that begins in e ends none that e stands in.
func holdsItem(e opened) bool {
	return e.closed || e.block && e.name != "address" && e.name != "div" && e.name != "p"
}

// close takes the open elements from at on away, and works out which of them the parser is
// done with too. That is so for one that it can open anew if all that began behind that
// one was ended before it, each by its own end tag, or if a cell around it ends. In any
// other case the parser may hold on to it.
func (p *page) close(at int) {
	last, cell := len(p.open)-1, false
	for i, e := range p.open[at:] {
		if e.reopen && (cell || at == last && at >= p.unsure) {
			p.held--
		}
		cell = cell || e.cell
		if e.name == "table" {
			p.tables--
		}
		p.open[at+i] = opened{}
	}
	if p.unsure = min(p.unsure, at); at < last {
		p.unsure = at
	}
	p.open = p.open[:at]
}

// newStart is a start tag with these attributes, on a page with these styles.
func newStart(name string, attributes []html.Attribute, styles *styles) *start {
	s := &start{element: element{tag: name}, attributes: attributes}
	for _, a := range attributes {
		switch a.Key {
		case "id":
			s.id = styles.name(a.Val)
		case "class":
			s.classes = strings.FieldsFunc(styles.name(a.Val), func(c rune) bool { return c <= ' ' && isCSSBlank(byte(c)) })
			slices.Sort(s.classes)
		case "href":
			s.link = name == "a" || name == "area"
		case "style":
			styles.learn(a.Val)
		}
		s.old = append(s.old, oldStyle(name, a.Key, a.Val)...)
	}
	s.inside, s.behind = isHistory(s)
	return s
}

// startOf is the start tag of an element of the tree.
func (p *page) startOf(n *html.Node) *start {
	for _, a := range n.Attr {
		if place, err := strconv.Atoi(a.Val); a.Key == "n" && err == nil && place < len(p.starts) {
			return p.starts[place]
		}
	}
	s := p.plain[n.Data]
	if s == nil {
		s = newStart(strings.TrimPrefix(n.Data, ours), p.whole[n.Data], &p.styles)
		p.plain[n.Data] = s
	}
	return s
}

// gather reads the styles of the page and the address that its links begin with.
func (p *page) gather(tree *html.Node) {
	var sheets []string
	based, title := false, ""
	var in func(n *html.Node)
	in = func(n *html.Node) {
		for c := range n.ChildNodes() {
			// Those of a template, or of a formula, count for nothing.
			if c.Type != html.ElementNode || c.Data == "template" && c.Namespace == "" || c.Data == "math" {
				continue
			}
			if c.Data == "base" && c.Namespace == "" && !based {
				if address, ok := p.startOf(c).get("href"); ok {
					p.base, based = originOf(address), true
				}
			}
			if c.Data == "style" {
				if sheet := p.sheet(c, &title); sheet != "" {
					sheets = append(sheets, sheet)
				}
			}
			in(c)
		}
	}
	in(tree)
	for _, sheet := range sheets {
		p.styles.learn(sheet) // before a rule asks for a variable
	}
	for _, sheet := range sheets {
		p.styles.read(sheet)
	}
	p.styles.end()
}

// sheet is what stands in a <style>, if it is one for this page. Of those with a title only
// the ones with the first title count (CSSOM, section 6.2).
func (p *page) sheet(n *html.Node, first *string) string {
	s := p.startOf(n)
	kind, _ := s.get("type")
	media, _ := s.get("media")
	title, _ := s.get("title")
	if kind != "" && lowered(kind) != "text/css" {
		return ""
	}
	if *first == "" {
		*first = title
	}
	if !forScreen(media) || title != "" && title != *first {
		return ""
	}
	var text strings.Builder
	text.WriteString(s.text)
	for c := range n.ChildNodes() { // of one in a drawing
		if c.Type == html.TextNode {
			text.WriteString(c.Data)
		}
	}
	return text.String()
}
