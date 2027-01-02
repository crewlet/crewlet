package mailread

import (
	"maps"
	"math"
	"slices"
	"strconv"
)

// showSlides writes what stands on the slides of a presentation, in their order. The words that
// their layouts and their masters put on them are not read.
func (o *officeFile) showSlides(s *sheet) (whole string) {
	w := &officeText{sheet: s, o: o, uses: o.uses}
	o.shades = make([][]colorStep, 1)
	d := &slideDeck{officeText: w, size: everywhere, parts: map[string]*slidePart{}, themes: map[string]*officeTheme{}, theme: o.uses.first("theme")}
	var slides []string
	o.read(o.main, func(x *officeXML) {
		w.x = x
		x.each(func(*officeTag) {
			x.each(func(e *officeTag) {
				switch e.name {
				case "sldSz":
					d.size = rect{right: e.number("cx", math.Inf(1)), high: e.number("cy", math.Inf(1))}
				case "sldIdLst":
					x.each(func(e *officeTag) { slides = append(slides, o.uses.part(e.used())) })
				case "defaultTextStyle":
					d.usual = w.levels()
				}
			})
		})
	})
	for i, slide := range slides {
		if s.isFull() {
			break
		}
		s.end()
		s.gap = true
		s.mark("slide " + strconv.Itoa(i+1))
		s.newline()
		w.slide = d.open(slide)
		w.show(slide, officeLook{})
		w.slide = nil
		w.showUsed(slide, officeLook{}, "diagramData", "chart")
		uses := o.usesOf(slide)
		notes := o.texts(uses.first("notesSlide"), "notes", "")
		maps.Copy(notes, o.texts(uses.first("comments"), "cm", "idx"))
		for _, note := range slices.Sorted(maps.Keys(notes)) {
			s.comment(notes[note])
			s.newline()
		}
	}
	return whose(len(slides), "slide")
}
