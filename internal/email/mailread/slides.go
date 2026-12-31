package mailread

import (
	"maps"
	"math"
	"slices"
	"strconv"
)

// showSlides writes what stands on the slides of a presentation, in their order. What the
// pattern behind them has on it is not read.
func (o *officeFile) showSlides(s *sheet) (whole string) {
	w := &officeText{sheet: s, o: o}
	var slides []string
	size := everywhere
	o.read(o.main, func(x *officeXML) {
		x.each(func(*officeTag) {
			x.each(func(e *officeTag) {
				switch e.name {
				case "sldSz":
					size = rect{right: e.number("cx", math.Inf(1)), high: e.number("cy", math.Inf(1))}
				case "sldIdLst":
					x.each(func(e *officeTag) { slides = append(slides, o.uses.part(e.used())) })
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
		w.unseen = w.unseenOn(slide, size)
		w.show(slide, officeLook{})
		w.unseen = nil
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

// unseenOn finds the things on a slide that nobody sees where they lie, by how far in its part
// their tags end: those beside the slide, and the texts behind a picture or a box. A later
// thing lies over those before it, for as long as nothing comes and goes there.
func (w *officeText) unseenOn(slide string, size rect) map[int64]SignKind {
	var all []drawnThing
	moving := false
	w.uses = w.o.usesOf(slide)
	w.o.read(slide, func(x *officeXML) {
		w.x = x
		in := unmoved
		var look func(e *officeTag)
		look = func(e *officeTag) {
			switch e.name {
			case "sp", "pic", "graphicFrame":
				all = append(all, w.thing(e, in))
			case "grpSp":
				around := in
				x.each(func(e *officeTag) {
					if e.name != "grpSpPr" {
						look(e)
						return
					}
					x.each(func(e *officeTag) {
						if e.name == "a:xfrm" {
							_, group := w.placed()
							in = group.then(around)
						}
					})
				})
				in = around
			case "spTgt": // of an animation
				moving = true
			default:
				x.each(look)
			}
		}
		x.each(look)
	})
	unseen := map[int64]SignKind{}
	const point = 12_700
	for i, t := range all {
		if at := t.place; at.left >= size.right || at.low >= size.high || at.left < 0 && at.right <= 0 || at.low < 0 && at.high <= 0 {
			unseen[t.tag] = SignOffPage
		}
		if !t.covers || moving {
			continue
		}
		if !w.r.spend(i) {
			break
		}
		cover := rect{t.place.left - point, t.place.low - point, t.place.right + point, t.place.high + point}
		for _, below := range all[:i] {
			if seen := below.place.and(size); !below.picture && unseen[below.tag] == "" && cover.and(seen) == seen {
				unseen[below.tag] = SignCovered
			}
		}
	}
	return unseen
}
