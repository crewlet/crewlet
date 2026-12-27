package mailread

import (
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

// maxPDFPages is how many pages are read of one PDF. A book has as many.
const maxPDFPages = 1_000

// showPDF writes what the pages of a PDF show, and says what it is. It fails where none of
// them says anything that can be read.
func (s *sheet) showPDF(data []byte) (about string, err error) {
	f, err := s.r.openPDF(data)
	if err != nil {
		return "", err
	}
	f.readLayers()
	pages, read, said, unnamed := 0, 0, 0, 0
	f.eachPage(f.pages(), nil, 0, func(page pdfDict) {
		if pages++; f.r.work < 0 || f.r.page < 0 || read == maxPDFPages {
			return
		}
		read++
		p := f.readPage(page)
		text := s.showPDFPage(p, read)
		if f.r.page -= text; text > 0 {
			said++
		} else if len(p.runs) > 0 {
			unnamed++
		}
	})
	s.end()
	if all, ok := integer(f.get(f.pages()["Count"])); ok && f.r.work < 0 {
		pages = max(pages, all) // the rest of them was not even counted
	}
	switch {
	case read == 0:
		return "", unreadBroken
	case said == 0 && unnamed > 0:
		return "", unreadLetters
	case said == 0:
		return "", unreadPictures
	case read < pages:
		return "a document of " + strconv.Itoa(pages) + " pages, the first " + strconv.Itoa(read) + " of which stand below", nil
	case pages == 1:
		return "a document of one page, whose text stands below", nil
	}
	return "a document of " + strconv.Itoa(pages) + " pages, whose text stands below", nil
}

// eachPage goes through the tree of pages, in which a page has from the nodes above it what
// it does not say itself.
func (f *pdfFile) eachPage(node, above pdfDict, depth int, do func(page pdfDict)) {
	f.r.work -= 100
	if node == nil || depth > maxPDFDepth || f.r.work < 0 {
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
		f.eachPage(f.dict(kid), page, depth+1, do)
	}
}

// readPage reads what a page shows.
func (f *pdfFile) readPage(page pdfDict) *pdfPage {
	p := &pdfPage{f: f, box: rect{0, 0, 612, 792}} // a letter, where it does not say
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
		if s, ok := v.(*pdfStream); ok && len(data) < maxPDFStream {
			more, _ := f.unpack(s)
			data = append(append(data, more...), '\n')
		}
	}
	p.run(data, f.dict(page["Resources"]), firstPDFLook(unmoved, p.box))
	p.late = len(p.runs)
	p.readNotes(f.list(page["Annots"]))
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

// readNotes reads what was put on a page later: links, the fields of a form, and what
// people wrote beside its text.
func (p *pdfPage) readNotes(notes []any) {
	f := p.f
	fresh, _ := f.get(f.dict(f.dict(f.trailer["Root"])["AcroForm"])["NeedAppearances"]).(bool)
	for _, v := range notes {
		note, _ := v.(pdfDict)
		box := numbers(f.list(note["Rect"]), 4)
		if box == nil {
			continue
		}
		flags, _ := integer(f.get(note["F"]))
		unseen := flags&pdfUnseen != 0 || f.isOff(note["OC"])
		if unseen {
			p.hidden++
		}
		switch kind := f.name(note["Subtype"]); kind {
		case "Link":
			if to := f.opens(note); to.address != "" && !unseen {
				p.links = append(p.links, pdfLink{rect: rectOf(box), to: f.r.linkTo(to)})
			}
		case "Popup":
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
	return text.words()
}

// opens is where a note leads: to an address, to a file, or to a script.
func (f *pdfFile) opens(note pdfDict) target {
	act := f.dict(note["A"])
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
// page is stretched to the place that it has on this one (algorithm 8).
func (p *pdfPage) paintNote(note pdfDict, box rect) bool {
	f := p.f
	look := f.get(f.dict(note["AP"])["N"])
	if states, ok := look.(pdfDict); ok {
		look = f.get(states[f.name(note["AS"])])
	}
	s, ok := look.(*pdfStream)
	if !ok {
		return false
	}
	own := rectOf(numbers(f.list(s.dict["BBox"]), 4))
	if m := numbers(f.list(s.dict["Matrix"]), 6); m != nil {
		own = own.moved(matrixOf(m))
	}
	if own.isEmpty() || box.isEmpty() || math.IsInf(own.size(), 0) {
		return true
	}
	wide, high := (box.right-box.left)/(own.right-own.left), (box.high-box.low)/(own.high-own.low)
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
			p.runs = append(p.runs, run)
		}
		at.y -= high
	}
}

// showPDFPage writes a page, and returns how much text of it a person sees and can be read.
func (s *sheet) showPDFPage(p *pdfPage, number int) (text int) {
	p.judge()
	name := "page " + strconv.Itoa(number)
	seen, unseen, unnamed := 0, 0, 0
	for i := range p.runs {
		run := &p.runs[i]
		if run.way == "" {
			seen += run.letters
			unnamed += run.unknown
		} else if run.way == SignTransparent || run.way == SignCovered {
			unseen += run.letters
		}
		p.f.r.work -= len(p.links)
		for at := range p.links {
			if p.links[at].has(run.middle()) {
				run.link = at + 1
			}
		}
	}
	lines := p.lines()
	switch {
	case p.picture > 0.5 && 10*seen < unseen:
		// A page that was scanned, whose text a program read from the picture.
		s.r.sign(SignCovered, 1, "a page that is a picture with a text behind it")
		name += ", which is a picture. Below stands the text that was put behind it, which nobody sees"
		for i := range p.runs {
			if way := &p.runs[i].way; *way == SignTransparent || *way == SignCovered {
				*way = ""
			}
		}
	case 2*unnamed > seen:
		s.mark(name + ", which can't be read: the file does not say what its letters are")
		s.newline()
		return 0
	case seen == 0 && p.picture > 0:
		name += ", which has no text, only a picture"
	case seen == 0:
		name += ", which has no text"
	}
	s.gap = true
	s.mark(name)
	s.newline()
	before := len(s.lines)
	s.showPDFLines(p, lines)
	for _, remark := range p.remarks {
		s.mark("remark: " + s.r.name(remark, maxAlt))
		s.newline()
	}
	for _, l := range s.lines[before:] {
		text += len(l.text)
	}
	return text
}

// middle is the middle of a run, a little above its line.
func (r *pdfRun) middle() point {
	return point{(r.from.x+r.to.x)/2 - r.along.y*r.size/3, (r.from.y+r.to.y)/2 + r.along.x*r.size/3}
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
		if was.way != "" {
			s.conceal(was.way, text)
			return
		}
		seen, tagged := s.r.clean(text)
		s.words(seen)
		s.hide(SignTagLetters, tagged)
		if was.link == 0 {
			return
		}
		link := &p.links[was.link-1]
		link.words.WriteString(seen + " ")
		if link.last == number {
			link.last = -1
			s.leads(link.to, link.words.String(), len(s.lines))
		}
	}
	for at, i := range l.runs {
		run := &p.runs[i]
		if run.way != was.way || run.link != was.link {
			end()
		}
		if at > 0 {
			switch gap := p.startOf(l, at) - p.endOf(l, at-1); {
			case gap > l.size*2.5:
				b.WriteString(" | ")
			case gap > l.size*0.17:
				b.WriteString(" ")
			}
		}
		b.WriteString(run.text)
		was = run
	}
	end()
}
