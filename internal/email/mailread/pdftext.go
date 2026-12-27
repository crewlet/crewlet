package mailread

import (
	"math"
	"strconv"
	"strings"
)

// maxPDFPages is how many pages are read of one PDF. A book has as many.
const maxPDFPages = 1_000

// showPDF writes what the pages of a PDF show.
func (s *sheet) showPDF(data []byte) (pages int, err error) {
	f, err := s.r.openPDF(data)
	if err != nil {
		return 0, err
	}
	f.readLayers()
	number := 0
	f.eachPage(f.pages(), pdfDict{}, 0, func(page pdfDict) {
		number++
		if f.r.work < 0 {
			return
		}
		s.mark("page " + strconv.Itoa(number))
		s.newline()
		p := f.readPage(page)
		s.showPages(p)
	})
	s.end()
	return number, nil
}

// inherited are what a page has from the node above it, where it says nothing itself.
var inherited = []pdfName{"Resources", "MediaBox", "CropBox"}

// eachPage goes through the tree of pages.
func (f *pdfFile) eachPage(node, above pdfDict, depth int, do func(page pdfDict)) {
	if node == nil || depth > maxPDFDepth || f.r.work < 0 {
		return
	}
	f.r.work -= 100
	own := pdfDict{}
	for _, name := range inherited {
		if own[name] = node[name]; own[name] == nil {
			own[name] = above[name]
		}
	}
	kids, ok := f.get(node["Kids"]).([]any)
	if !ok {
		own["Contents"], own["Annots"], own["UserUnit"] = node["Contents"], node["Annots"], node["UserUnit"]
		do(own)
		return
	}
	for _, kid := range kids {
		f.eachPage(f.dict(kid), own, depth+1, do)
	}
}

// readPage reads what a page shows.
func (f *pdfFile) readPage(page pdfDict) *pdfPage {
	box := rect{0, 0, 612, 792} // a letter, where it does not say
	if n := numbers(f.list(page["MediaBox"]), 4); n != nil {
		box = rectOf(n)
	}
	if n := numbers(f.list(page["CropBox"]), 4); n != nil {
		if cut := box.and(rectOf(n)); !cut.isEmpty() {
			box = cut
		}
	}
	p := &pdfPage{f: f, box: box}
	var data []byte
	if s := f.stream(page["Contents"]); s != nil {
		data, _ = f.unpack(s)
	} else {
		for _, v := range f.list(page["Contents"]) {
			if s, ok := v.(*pdfStream); ok {
				more, _ := f.unpack(s)
				data = append(append(data, more...), '\n')
			}
		}
	}
	p.run(data, f.dict(page["Resources"]), firstPDFLook(unmoved, box))
	return p
}

// showPages writes the runs of a page in their order.
func (s *sheet) showPages(p *pdfPage) {
	var last *pdfRun
	var b strings.Builder
	for i := range p.runs {
		run := &p.runs[i]
		if last != nil {
			dx, dy := run.from.x-last.to.x, run.from.y-last.to.y
			switch {
			case math.Abs(dy) > last.size/2 || dx < -last.size/2:
				s.words(b.String())
				b.Reset()
				s.newline()
			case dx > last.size*2.5:
				b.WriteString(" | ")
			case dx > last.size*0.17:
				b.WriteString(" ")
			}
		}
		b.WriteString(run.text)
		last = run
	}
	s.words(b.String())
	s.newline()
}
