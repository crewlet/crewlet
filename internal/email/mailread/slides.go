package mailread

import (
	"maps"
	"slices"
	"strconv"
)

// showSlides writes what stands on the slides of a presentation, in their order. What the
// pattern behind them has on it is not read.
func (o *officeFile) showSlides(s *sheet) (whole string) {
	w := &officeText{sheet: s, o: o}
	var slides []string
	o.read(o.main, func(x *officeXML) {
		x.each(func(*officeTag) {
			x.each(func(e *officeTag) {
				switch e.name {
				case "sldSz":
					w.wide, w.high = e.number("cx", 0), e.number("cy", 0)
				case "sldIdLst":
					x.each(func(e *officeTag) { slides = append(slides, o.uses.byID[e.used()].target) })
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
		w.show(slide, officeLook{})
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
