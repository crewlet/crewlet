package mailread

import "cmp"

// showChart writes the words of a chart that lies on what is behind l, and then those of the boxes
// that somebody drew into it. Only its titles stand on something that is known: any other word can
// be a label on a bar as well as beside it, and a box that is not filled can lie on either.
func (w *officeText) showChart(part string, l officeLook) {
	w.titles = w.readTitles(part, l.ground())
	l.behind = &pattern
	w.show(part, l)
	w.titles = nil
	w.showUsed(part, l, "chartUserShapes")
}

// readTitles finds what each title of a chart stands on, by where its tag ends in the part: what
// fills the title, or else what fills the chart. It leaves out one that was moved, or that may lie
// over the bars, and all of them where the chart brings a theme of its own, which is not read.
func (w *officeText) readTitles(part string, behind *color) map[int64]*color {
	titles, x, uses := map[int64]*color{}, w.x, w.uses
	w.uses = w.o.usesOf(part)
	defer func() { w.x, w.uses = x, uses }()
	if behind == nil || w.uses.first("themeOverride") != "" {
		return titles
	}
	var fill *color
	usual := "bg1"
	w.o.read(part, func(x *officeXML) {
		w.x = x
		filled := func() (fill *color) {
			x.each(func(e *officeTag) { fill = cmp.Or(w.fillOf(e), fill) })
			return fill
		}
		var look func(e *officeTag)
		look = func(e *officeTag) {
			switch e.name {
			case "title":
				tag, own, isMoved := x.at, &color{}, false
				x.each(func(e *officeTag) {
					switch e.name {
					case "spPr":
						own = cmp.Or(filled(), own)
					case "overlay":
						isMoved = isMoved || isOn(e.attr("val"))
					case "layout": // which has something in it where somebody chose the place
						x.each(func(*officeTag) { isMoved = true })
					}
				})
				w.r.spend(workKept)
				if !isMoved {
					titles[tag] = own
				}
			case "ser": // its numbers, which are most of a chart
				x.leave(e)
			default:
				x.each(look)
			}
		}
		x.each(func(*officeTag) {
			x.each(func(e *officeTag) {
				switch e.name {
				case "style":
					// What fills a chart that doesn't say so itself goes by this number (LibreOffice's
					// oox/source/drawingml/chart/objectformatter.cxx). From 101 on they are the same once more.
					switch style := int(e.number("val", 2)) % 100; {
					case style > 40:
						usual = "dk1"
					case style > 32:
						usual = "lt1"
					}
				case "spPr":
					fill = filled()
				case "chart":
					x.each(look)
				}
			})
		})
	})
	ground := cmp.Or(fill, w.o.themed(usual)).on(behind)
	for tag, own := range titles {
		titles[tag] = own.on(ground)
	}
	return titles
}
