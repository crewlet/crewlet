package mailread

import (
	"cmp"
	"errors"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// maxPDFTree is how deep the tree of pages is read, which is as deep as Chrome goes.
const maxPDFTree = 1_024

// showPDF writes what the pages of a PDF show, and says how many of them that are. It fails
// where none of them says anything that can be read.
func (s *sheet) showPDF(data []byte) (end string, err error) {
	f, err := s.r.openPDF(data)
	if err != nil {
		return "", err
	}
	f.readLayers()
	// Programs show as many pages as the tree says that it has, whatever stands in it.
	all, counted := integer(f.get(f.pages()["Count"]))
	counted = counted && all > 0
	pages, read, said := 0, 0, 0
	var missed error
	unnamed, pictures := false, false
	f.eachPage(f.pages(), nil, 0, func(page pdfDict) {
		if pages++; read < pages-1 || s.isFull() {
			return
		}
		p := f.readPage(page, counted && pages > all)
		p.judge()
		lines := p.lines()
		if f.r.work < 0 || errors.Is(p.missed, unreadLong) {
			return // nobody can tell what of it is hidden, so none of it is shown
		}
		read++
		if missed == nil {
			missed = p.missed
		}
		pictures = pictures || p.picture > 0
		if s.showPDFPage(p, lines, read) > 0 {
			said++
		} else {
			unnamed = unnamed || slices.ContainsFunc(p.runs, func(r pdfRun) bool { return r.unknown > 0 })
		}
	})
	if counted {
		pages = max(pages, all)
	}
	switch {
	case f.unclear:
		return "", unreadTwice
	case pages == 0:
		return "", unreadBroken
	case read == 0:
		return "", unreadLong
	case said == 0 && missed != nil:
		return "", missed
	case said == 0 && unnamed:
		return "", unreadLetters
	case said == 0 && pictures:
		return "", unreadPictures
	case said == 0:
		return "", unreadEmpty
	case read < pages:
		end = "the first " + strconv.Itoa(read) + " of whose " + strconv.Itoa(pages) + " pages stand below"
	default:
		end = whose(pages, "page")
	}
	switch {
	case missed != nil && pages == 1:
		end += ", as far as it could be read"
	case missed != nil:
		end += ", as far as they could be read"
	}
	return end, nil
}

// eachPage goes through the tree of pages, in which a page has from the nodes above it what
// it does not say itself. One that can't be found is nil.
func (f *pdfFile) eachPage(node, above pdfDict, depth int, do func(page pdfDict)) {
	if !f.r.spend(100) {
		return
	}
	if node == nil || depth == maxPDFTree {
		do(nil)
		return
	}
	page := pdfDict{}
	for _, name := range []pdfName{"Resources", "MediaBox", "CropBox"} {
		if page[name] = node[name]; page[name] == nil {
			page[name] = above[name]
		}
	}
	kids, ok := f.get(node["Kids"]).([]any)
	if !ok {
		page["Contents"], page["Annots"] = node["Contents"], node["Annots"]
		do(page)
		return
	}
	for _, kid := range kids {
		if f.r.work < 0 {
			return
		}
		f.eachPage(f.dict(kid), page, depth+1, do)
	}
}

// readPage reads what a page shows. beyond is whether it stands behind the last one that a
// program shows.
func (f *pdfFile) readPage(page pdfDict, beyond bool) *pdfPage {
	p := &pdfPage{f: f, named: f.dict(page["Resources"]), box: rect{0, 0, 612, 792}} // a letter, where it does not say
	if page == nil {
		p.miss(unreadBroken)
	}
	if beyond {
		p.hidden++
	}
	if n := numbers(f.list(page["MediaBox"]), 4); n != nil && !rectOf(n).isEmpty() {
		p.box = rectOf(n)
	}
	if n := numbers(f.list(page["CropBox"]), 4); n != nil && !rectOf(n).and(p.box).isEmpty() {
		p.box = rectOf(n).and(p.box)
	}
	var data []byte
	parts := f.list(page["Contents"])
	if s := f.stream(page["Contents"]); s != nil {
		parts = []any{s}
	}
	for _, v := range parts {
		if s, ok := v.(*pdfStream); ok {
			more, err := f.unpack(s)
			if err != nil {
				p.miss(err)
			}
			data = append(append(data, more...), '\n')
		}
	}
	notes := f.list(page["Annots"])
	p.readLinks(notes)
	p.run(data, p.named, firstPDFLook(unmoved, p.box))
	p.readNotes(notes)
	return p
}

// pdfLink is a part of a page that opens an address.
type pdfLink struct {
	rect
	to    *link
	words strings.Builder
	last  int // the last line with one of its words, counted from 1
}

// The flags of a note that nobody sees (table 165).
const pdfUnseen = 1<<1 | 1<<5

// readLinks reads which parts of a page open something: links, and the buttons of a form.
func (p *pdfPage) readLinks(notes []any) {
	f := p.f
	for _, v := range notes {
		note, _ := v.(pdfDict)
		if note["A"] == nil && note["AA"] == nil {
			continue
		}
		if !f.r.spend(2_500) { // the names of hosts are dear
			return
		}
		if flags, _ := integer(f.get(note["F"])); flags&pdfUnseen != 0 || f.isOff(note["OC"]) {
			continue
		}
		box := numbers(f.list(note["Rect"]), 4)
		if to := f.opens(note); box != nil && to.address != "" {
			p.links = append(p.links, pdfLink{rect: rectOf(box), to: f.r.linkTo(to)})
		}
	}
}

// linkAt is the link at a place, counted from 1, or 0. Of two the one on top counts.
func (p *pdfPage) linkAt(place point) int {
	p.f.r.spend(len(p.links) / 2)
	for i := len(p.links) - 1; i >= 0; i-- {
		if p.links[i].has(place) {
			return i + 1
		}
	}
	return 0
}

// readNotes reads what else was put on a page later: the fields of a form, and what people
// wrote beside its text.
func (p *pdfPage) readNotes(notes []any) {
	f := p.f
	fresh, _ := f.get(f.dict(f.dict(f.trailer["Root"])["AcroForm"])["NeedAppearances"]).(bool)
	for _, v := range notes {
		note, _ := v.(pdfDict)
		box := numbers(f.list(note["Rect"]), 4)
		if !f.r.spend(100) {
			return
		}
		if box == nil {
			continue
		}
		flags, _ := integer(f.get(note["F"]))
		unseen := flags&pdfUnseen != 0 || f.isOff(note["OC"])
		if unseen {
			p.hidden++
		}
		switch kind := f.name(note["Subtype"]); kind {
		case "Popup":
		case "Link":
			p.paintNote(note, rectOf(box))
		case "FreeText", "Widget":
			text := f.fieldText(note)
			if kind == "FreeText" {
				text = f.words(note["Contents"])
			}
			if fresh && text != "" || !p.paintNote(note, rectOf(box)) {
				p.write(text, rectOf(box))
			}
		default:
			p.paintNote(note, rectOf(box))
			if text := f.words(note["Contents"]); text != "" && !unseen {
				p.remarks = append(p.remarks, text)
			}
		}
		if unseen {
			p.hidden--
		}
	}
}

// words is the text that v stands for, as a person reads it.
func (f *pdfFile) words(v any) string {
	text, _ := f.get(v).(pdfString)
	if !f.r.spend(4 * len(text)) { // many notes can share one, and an address is read more than once
		return ""
	}
	return text.words()
}

// opens is where a note leads: to an address, to a file, or to a script.
func (f *pdfFile) opens(note pdfDict) target {
	act, clicks := f.dict(note["A"]), f.dict(note["AA"])
	for _, when := range []pdfName{"U", "D"} { // when the mouse goes up on a button, or down
		if act == nil {
			act = f.dict(clicks[when])
		}
	}
	switch f.name(act["S"]) {
	case "URI":
		return targetOf(originOf(f.words(f.dict(f.dict(f.trailer["Root"])["URI"])["Base"])), f.words(act["URI"]))
	case "Launch", "GoToR", "GoToE", "SubmitForm":
		file := f.get(act["F"])
		if d, ok := file.(pdfDict); ok {
			if file = f.get(d["UF"]); file == nil {
				file = f.get(d["F"])
			}
		}
		if name := f.words(file); name != "" {
			if to := targetOf(origin{}, name); to.host != "" {
				return to
			}
			return target{address: "file:" + name}
		}
	case "JavaScript":
		return targetOf(origin{}, "javascript:"+f.words(act["JS"]))
	}
	return target{}
}

// fieldText is what stands in a field of a form that a person writes in, which it may have
// from the field that it is a part of.
func (f *pdfFile) fieldText(note pdfDict) string {
	var kind pdfName
	var value any
	for d, depth := note, 0; d != nil && depth < maxPDFDepth; d, depth = f.dict(d["Parent"]), depth+1 {
		if kind == "" {
			kind = f.name(d["FT"])
		}
		if value == nil {
			value = f.get(d["V"])
		}
	}
	if kind != "Tx" && kind != "Ch" {
		return ""
	}
	return f.words(value)
}

// paintNote paints a note as it says that it looks, and returns whether it says so. Its own
// page is stretched to the place that it has on this one (algorithm 8). One without a size is
// only moved there, and one that doesn't say which of its looks it has now is off: that is what
// Chrome does.
func (p *pdfPage) paintNote(note pdfDict, box rect) bool {
	f := p.f
	look := f.get(f.dict(note["AP"])["N"])
	if states, ok := look.(pdfDict); ok {
		state := cmp.Or(f.name(note["AS"]), f.name(note["V"]))
		if look = f.get(states[state]); look == nil {
			look = f.get(states["Off"])
		}
	}
	s, ok := look.(*pdfStream)
	if !ok {
		return false
	}
	own := rect{}
	if n := numbers(f.list(s.dict["BBox"]), 4); n != nil {
		own = rectOf(n)
	}
	if m := numbers(f.list(s.dict["Matrix"]), 6); m != nil {
		own = own.moved(matrixOf(m))
	}
	stretch := func(length, own float64) float64 {
		if own < 0.001 {
			return 1
		}
		return length / own
	}
	wide, high := stretch(box.right-box.left, own.right-own.left), stretch(box.high-box.low, own.high-own.low)
	place := matrix{wide, 0, 0, high, box.left - own.left*wide, box.low - own.low*high}
	p.paintForm(s, nil, firstPDFLook(place, p.box))
	return true
}

// write puts a text on the page that says only where it is to stand, each of its lines
// below the one before.
func (p *pdfPage) write(text string, box rect) {
	const size, high = 10, 12
	at := point{box.left, box.low + 3}
	lines := strings.Split(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(text), "\n")
	if len(lines) > 1 {
		at.y = box.high - high
	}
	for _, line := range lines {
		letters := utf8.RuneCountInString(line)
		run := pdfRun{
			text: line, from: at, to: point{at.x + float64(letters)*size/2, at.y}, along: point{1, 0}, size: size, letters: letters,
			color: black, painted: len(p.areas),
		}
		if p.hidden > 0 {
			run.way = SignNotShown
		}
		if letters > 0 {
			p.put(run)
		}
		at.y -= high
	}
}

// showPDFPage writes a page whose runs stand on these lines, and returns how much text it
// has that can be read.
func (s *sheet) showPDFPage(p *pdfPage, lines []*pdfLine, number int) (text int) {
	name := "page " + strconv.Itoa(number)
	seen, unseen, unnamed := 0, 0, 0
	for _, run := range p.runs {
		switch run.way {
		case "":
			seen += run.letters
			unnamed += run.unknown
		case SignTransparent, SignCovered:
			unseen += run.letters
		}
	}
	switch {
	case p.picture > scanned && 10*seen < unseen:
		// A page that was scanned, whose text a program read from the picture.
		s.r.sign(SignCovered, 1, "a page that is a picture with a text behind it")
		name += ", which is a picture with a text behind it that nobody sees"
		for i := range p.runs {
			if way := &p.runs[i].way; *way == SignTransparent || *way == SignCovered {
				*way = ""
			}
		}
	case 2*unnamed > seen:
		name += ", which does not say what its letters are"
		lines = nil
	case seen == 0 && p.missed != nil:
		name += ", which could not be read"
	case p.missed != nil:
		name += ", of which not all could be read"
	case seen == 0 && p.picture > 0:
		name += ", which shows only a picture"
	case seen == 0:
		name += ", which shows no text"
	}
	s.gap = true
	s.mark(name)
	s.newline()
	from := s.length
	s.showPDFLines(p, lines)
	for _, words := range p.remarks {
		s.comment(words)
		s.newline()
	}
	s.end()
	return s.length - from
}

// showPDFLines writes the lines of a page.
func (s *sheet) showPDFLines(p *pdfPage, lines []*pdfLine) {
	for i, l := range lines {
		for _, run := range l.runs {
			if link := p.runs[run].link; link > 0 {
				p.links[link-1].last = i + 1
			}
		}
	}
	for i, l := range lines {
		if s.isFull() { // it is only counted, since the copy has no room for it
			for _, run := range l.runs {
				s.left += len(p.runs[run].text)
			}
			continue
		}
		if i > 0 && !l.isBelow(lines[i-1]) {
			s.gap = true
		}
		s.showPDFLine(p, l, i+1)
		s.newline()
	}
	// The links that have no words: pictures, and buttons.
	for at := range p.links {
		if link := &p.links[at]; link.last == 0 {
			if mark := s.linkMark(link.to, ""); mark != "" {
				s.blank = true
				s.put(mark)
			}
		}
	}
	s.newline()
}

// showPDFLine writes the line of a page that has a number, piece by piece: what is seen
// and stands in one link, or is hidden in one way.
func (s *sheet) showPDFLine(p *pdfPage, l *pdfLine, number int) {
	var b strings.Builder
	was := &p.runs[l.runs[0]]
	end := func() {
		text := asRead(b.String())
		b.Reset()
		s.say(text, was.way)
		if was.way != "" || was.link == 0 {
			return
		}
		link := &p.links[was.link-1]
		link.words.WriteString(text + " ")
		if link.last == number {
			link.last = -1
			s.leads(link.to, link.words.String(), len(s.lines))
			s.blank = strings.HasSuffix(text, " ")
		}
	}
	seen := -1 // which of the runs so far was the last one that is
	for at, i := range l.runs {
		run := &p.runs[i]
		if run.way != was.way || run.link != was.link {
			end()
		}
		before := at - 1
		if run.way == "" { // what is hidden leaves a gap
			before, seen = seen, at
		}
		if before >= 0 {
			switch gap := p.startOf(l, at) - p.endOf(l, before); {
			case gap > l.size*wideGap:
				b.WriteString(" | ")
			case gap > l.size*smallGap:
				b.WriteString(" ")
			}
		}
		b.WriteString(run.text)
		was = run
	}
	end()
}
