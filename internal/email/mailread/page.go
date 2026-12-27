package mailread

import (
	"bytes"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/net/html"
)

// How much of a message's pages is read, all of them together. The text that stands behind
// it is counted, and the copy says that it is missing.
const (
	// maxPage is how many bytes of tags and texts are read, twenty times what the copy
	// holds. Of a thousand real pages 99 in 100 have at most 11 bytes for each letter that a
	// person sees.
	maxPage = 20 * MaxText
	// maxTags is how many tags and texts. The same pages have one for every two letters at
	// most, so 100 KB of text comes with some 50,000. Where elements stand deep in one
	// another a tag counts for several: the parser looks through all of them.
	maxTags = 100_000
	// maxNodes is how large the tree of a page may grow. The parser opens an element such
	// as font anew in every paragraph behind the one in which it was not ended, as browsers
	// do: with no limit 32 KB of those make a tree of three million.
	maxNodes = 500_000
	// maxSource is how much of a page is looked at, without the files that are written
	// into it.
	maxSource = 4 * maxPage
	// maxWord is how long a word may be before it is taken for such a file, a picture in
	// base64 where its address should stand. One would fill the page before its text began.
	maxWord = 8 << 10
	// maxOpen is how many open elements are looked through for the one that an end tag
	// ends: as many as the parser lets stand in one another.
	maxOpen = 512
)

// ours begins the name of an element that this package writes in place of the writer's,
// where the parser has rules for that one which would lose its text.
const ours = "our-"

// page is a page as the parser gets it: the writer's own tags in their order, without
// those that the copy has no use for. Which element stands in which is for the parser to
// say, as it does for a browser.
type page struct {
	r      *reader
	out    strings.Builder
	styles styles
	base   origin // where its links begin, by its <base> element
	based  bool   // whether there was one, of which only the first counts
	left   int    // how many bytes of its text were not read
	broken string // why it is read more simply than a browser reads it, if it is

	starts []*start                    // the start tags in it, equal ones once
	places map[string]int              // where each stands in them
	plain  map[string]*start           // the ones without attributes, by their names
	whole  map[string][]html.Attribute // what every <html> and every <body> says

	open   []opened // the elements that are open, as far as the tags tell
	drawn  int      // how many of them are around what a drawing holds, that one included
	tables int      // how many of them are tables
	// held is how many elements such as font the parser may still open anew, and room how
	// many it may. The first unsure ones of open began before an end that skipped others.
	held, room, unsure int
}

// start is what this package reads of a start tag. Whatever takes time that grows with the
// tag is worked out here, once: the parser may open one element anew in every paragraph.
type start struct {
	element
	attributes []html.Attribute
	old, own   []declaration // what its attributes set of its style, and what its style does
	link       *link         // where it leads, once that was asked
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
		// Lines of at least sixty signs, with nothing but line ends between them.
		end, next := at, at
		for {
			from := next
			for next < len(page) && (base64Digit(page[next]) >= 0 || strings.IndexByte("=-_%", page[next]) >= 0) {
				next++
			}
			if next-from < 60 {
				break
			}
			end = next
			for next < min(len(page), end+8) && strings.IndexByte(" \t\r\n", page[next]) >= 0 {
				next++
			}
		}
		if end-at > maxWord {
			rest = append(rest, page[copied:at]...)
			copied = end
			if !bytes.HasSuffix(page[:at], []byte("base64,")) {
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
	z := html.NewTokenizer(strings.NewReader(source))
	apart := "" // the element whose text comes next, where that is none of the page's
	for {
		kind := z.Next()
		p.r.tags -= 1 + min(len(p.open), maxOpen)/64
		full := p.r.tags < 0 || p.r.page < 0
		switch kind {
		case html.ErrorToken:
			return
		case html.StartTagToken, html.SelfClosingTagToken:
			apart = p.start(z, kind == html.SelfClosingTagToken, full)
			continue
		case html.EndTagToken:
			if name, _ := z.TagName(); !full {
				p.end(string(name))
			}
		case html.DoctypeToken:
			// By it a table stands in a paragraph, or ends it.
			if p.out.Len() == 0 && len(z.Raw()) < maxLine {
				p.out.Write(z.Raw())
			}
		case html.TextToken:
			text := string(z.Text())
			if apart == "style" && !p.styles.read(text) {
				p.broken = "a page with more style rules than are read"
			}
			if apart != "" && p.drawn == 0 {
				break
			}
			if full {
				p.left += len(text)
				break
			}
			fits := atMost(text, max(0, p.r.page))
			p.left += len(text) - len(fits)
			p.r.page -= len(text)
			p.out.WriteString(html.EscapeString(fits))
		}
		apart = ""
	}
}

// start reads a start tag. It returns the name of an element whose text is not the page's:
// a style, or one that no mail program shows.
func (p *page) start(z *html.Tokenizer, closed, full bool) (apart string) {
	word, more := z.TagName()
	name := string(word)
	if name == "image" { // which is one of the two names that browsers know a picture by
		name = "img"
	}
	var attributes []html.Attribute
	media := ""
	for more {
		var key, value []byte
		key, value, more = z.TagAttr()
		k := string(key)
		if k == "media" {
			media = string(value)
		}
		if isRead(k) && !slices.ContainsFunc(attributes, func(a html.Attribute) bool { return a.Key == k }) {
			attributes = append(attributes, html.Attribute{Key: k, Val: string(value)})
		}
	}
	// Only in a drawing does a tag such as <style/> end what it begins.
	closed = closed && (p.drawn > 0 || name == "svg" || name == "math")
	if closed || name == "noscript" { // no mail program runs scripts, so what stands in one shows
		z.NextIsNotRawText()
	}
	switch name {
	case "script", "title", "style":
		if apart = name; name == "style" && !forScreen(media) {
			apart = "script"
		}
		if p.drawn == 0 {
			return apart
		}
		// There a browser may take what follows for text or for tags. It is read as
		// both: as what it is anywhere else, and as text that nobody sees.
	case "html", "body":
		for _, a := range attributes {
			if !slices.ContainsFunc(p.whole[name], func(b html.Attribute) bool { return a.Key == b.Key }) {
				p.whole[name] = append(p.whole[name], a)
			}
		}
		return ""
	case "base":
		for _, a := range attributes {
			if a.Key == "href" && !p.based {
				p.base, p.based = originOf(a.Val), true
			}
		}
		return ""
	case "basefont", "bgsound", "col", "embed", "frame", "frameset", "head", "keygen", "link", "meta", "noscript",
		"param", "source", "track", "wbr":
		return ""
	}
	if full {
		return apart
	}
	if strings.HasPrefix(name, ours) {
		name = "x" + name // the writer has no use for ours
	}
	p.imply(name)
	e := opened{name: name, as: writtenAs(name), reopen: isReopened(name)}
	e.cell = p.tables > 0 && (name == "td" || name == "th")
	if e.reopen {
		if p.held++; p.held > p.room {
			e.as, e.reopen, p.broken = ours+name, false, "a page with elements that do not end"
			p.held--
		}
	}
	p.write(e.as, name, attributes)
	switch {
	case name == "area" || name == "br" || name == "hr" || name == "img" || name == "input":
	case closed:
		p.out.WriteString("</" + e.as + ">")
	default:
		p.open = append(p.open, e)
		if name == "table" {
			p.tables++
		}
		if p.drawn == 0 && (name == "svg" || name == "math") {
			p.drawn = len(p.open)
		}
	}
	if closed {
		return ""
	}
	return apart
}

// isRead is whether an attribute can matter to what a person sees.
func isRead(name string) bool {
	switch name {
	case "action", "alt", "bgcolor", "class", "color", "dir", "formaction", "height", "hidden", "href", "id", "open",
		"placeholder", "start", "style", "text", "type", "value", "width":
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

// writtenAs is the name that an element is written with.
func writtenAs(name string) string {
	switch name {
	case "iframe", "math", "noembed", "noframes", "plaintext", "script", "style", "svg", "template", "textarea", "title", "xmp":
		return ours + name
	}
	return name
}

// write writes a start tag. Its attributes stay here, and the tag holds only where: pages
// have the same ones on thousands of tags, and the parser copies what a tag holds.
func (p *page) write(as, name string, attributes []html.Attribute) {
	p.out.WriteByte('<')
	p.out.WriteString(as)
	p.r.page -= len(as) + len("<>")
	if len(attributes) > 0 {
		key := name
		for _, a := range attributes {
			key += "\x00" + a.Key + "\x00" + a.Val
		}
		place, ok := p.places[key]
		if !ok {
			place = len(p.starts)
			p.places[key] = place
			p.starts = append(p.starts, newStart(name, attributes))
			p.r.page -= len(key)
		}
		p.out.WriteString(" n=")
		p.out.WriteString(strconv.Itoa(place))
	}
	p.out.WriteByte('>')
}

// end writes an end tag.
func (p *page) end(name string) {
	switch name {
	case "body", "frameset", "head", "html", "noscript":
		return
	}
	if strings.HasPrefix(name, ours) {
		name = "x" + name
	}
	as := writtenAs(name)
	if at := p.find(func(e opened) bool { return e.name == name }, nil); at >= 0 {
		as = p.open[at].as
		p.close(at)
	}
	p.out.WriteString("</" + as + ">")
	p.r.page -= len(as) + len("</>")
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
		at = p.find(named("td", "th"), named("tr", "table"))
	case "tr":
		at = p.find(named("tr"), named("table"))
	case "li":
		at = p.find(named("li"), named("ul", "ol", "menu", "dir"))
	case "dd", "dt":
		at = p.find(named("dd", "dt"), named("dl"))
	case "option":
		at = p.find(named("option"), named("select"))
	case "p":
		at = p.find(named("p"), func(e opened) bool { return !e.reopen && e.name != "span" })
	}
	if at >= 0 {
		p.close(at)
	}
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
	if at < p.drawn {
		p.drawn = 0
	}
	p.open = p.open[:at]
}

// newStart is a start tag with these attributes.
func newStart(name string, attributes []html.Attribute) *start {
	s := &start{element: element{tag: name}, attributes: attributes}
	for _, a := range attributes {
		switch a.Key {
		case "id":
			s.id = strings.ToLower(strings.TrimSpace(a.Val))
		case "class":
			s.classes = strings.Fields(strings.ToLower(a.Val))
			slices.Sort(s.classes)
		case "style":
			s.own = declarations(withoutComments(a.Val))
		}
		s.old = append(s.old, oldStyle(name, a.Key, a.Val)...)
	}
	s.inside, s.behind = isHistory(s)
	return s
}

// startOf is the start tag of an element of the tree.
func (p *page) startOf(n *html.Node) *start {
	if len(n.Attr) > 0 {
		if place, err := strconv.Atoi(n.Attr[0].Val); err == nil && place < len(p.starts) {
			return p.starts[place]
		}
	}
	s := p.plain[n.Data]
	if s == nil {
		s = newStart(strings.TrimPrefix(n.Data, ours), p.whole[n.Data])
		p.plain[n.Data] = s
	}
	return s
}
