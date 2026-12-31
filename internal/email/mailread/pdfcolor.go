package mailread

import (
	"math"
	"strings"
)

// pdfPaint is how the numbers of a color are read (ISO 32000-1, section 8.6).
type pdfPaint struct {
	parts int       // how many there are: 1 for a gray, 3 for red, green and blue, 4 for the inks of a printer
	spot  bool      // whether they count inks that only a printer knows. None of them is white
	lab   bool      // whether they say how light it is, and how far from a gray in two directions
	base  *pdfPaint // of a color that is a place in a table, how that is read
	table string
}

// pattern is the color of what is none that this package works out: a pattern, or an ink
// that only a printer knows.
var pattern = color{a: 1, any: true}

// noInk is how much of an ink nobody sees, whatever its color: black in so little of it has a
// contrast of 1.04 to paper.
const noInk = 0.02

// paintBy is how one of the operators reads its numbers that name a color with its space.
func paintBy(word pdfWord) pdfPaint {
	switch word {
	case "g", "G":
		return pdfPaint{parts: 1}
	case "k", "K":
		return pdfPaint{parts: 4}
	}
	return pdfPaint{parts: 3}
}

// paintOf reads a color space, which has a name or stands in the file. Of one that is not known it
// says nothing.
func (f *pdfFile) paintOf(v any, depth int) pdfPaint {
	if depth > 4 { // a table of colors of a profile stands two deep
		return pdfPaint{}
	}
	v = f.get(v)
	if name, ok := v.(pdfName); ok {
		switch name {
		case "DeviceGray", "CalGray", "G":
			return pdfPaint{parts: 1}
		case "DeviceRGB", "CalRGB", "RGB":
			return pdfPaint{parts: 3}
		case "DeviceCMYK", "CMYK":
			return pdfPaint{parts: 4}
		}
		return pdfPaint{}
	}
	list := f.list(v)
	if len(list) < 2 {
		return pdfPaint{}
	}
	switch list[0] {
	case pdfName("ICCBased"):
		n, _ := integer(f.get(f.dict(list[1])["N"]))
		return pdfPaint{parts: min(n, 5)} // there are none with more than 4
	case pdfName("CalGray"), pdfName("CalRGB"):
		return f.paintOf(list[0], depth+1)
	case pdfName("Lab"):
		return pdfPaint{parts: 3, lab: true}
	case pdfName("Separation"):
		return pdfPaint{parts: 1, spot: true}
	case pdfName("DeviceN"):
		names, _ := list[1].([]any)
		return pdfPaint{parts: len(names), spot: true}
	case pdfName("Indexed"), pdfName("I"):
		if len(list) < 4 {
			return pdfPaint{}
		}
		base := f.paintOf(list[1], depth+1)
		p := pdfPaint{parts: 1, base: &base}
		switch table := list[3].(type) {
		case pdfString:
			p.table = string(table)
		case *pdfStream:
			data, _ := f.unpack(table)
			p.table = string(data[:min(len(data), 4<<8)])
		}
		return p
	}
	return pdfPaint{}
}

// color is the one that operands set.
func (p *pdfPaint) color(operands []any) color {
	n := numbers(operands, p.parts)
	if n == nil || len(n) != len(operands) { // such as the name of a pattern
		return pattern
	}
	switch {
	case p.lab && math.Hypot(n[1], n[2]) < 5: // a gray to the eye, and as light as one of a screen
		light := min(max(n[0]/100, 0), 1)
		return color{r: light, g: light, b: light, a: 1}
	case p.lab:
		return pattern
	case p.spot:
		for _, part := range n {
			if part > noInk {
				return pattern
			}
		}
		return white
	case p.base != nil:
		var parts []any
		for i := range p.base.parts {
			if at := int(min(max(n[0], 0), 255))*p.base.parts + i; at < len(p.table) {
				parts = append(parts, float64(p.table[at])/255)
			}
		}
		return p.base.color(parts)
	}
	for i := range n {
		n[i] = min(max(n[i], 0), 1)
	}
	switch p.parts {
	case 1:
		return color{r: n[0], g: n[0], b: n[0], a: 1}
	case 3:
		return color{r: n[0], g: n[1], b: n[2], a: 1}
	case 4:
		return color{r: (1 - n[0]) * (1 - n[3]), g: (1 - n[1]) * (1 - n[3]), b: (1 - n[2]) * (1 - n[3]), a: 1}
	}
	return pattern
}

// first is the color that a page has where it names a color space and no color.
func (p *pdfPaint) first() color {
	switch {
	case p.base != nil:
		return p.color([]any{0.0})
	case !p.spot && (p.parts == 1 || p.parts == 3 || p.parts == 4):
		return black
	}
	return pattern
}

// readLayers finds out which parts of a PDF are off, of those that can be switched on and off, where
// nobody touched them (section 8.11).
func (f *pdfFile) readLayers() {
	all := f.dict(f.dict(f.trailer["Root"])["OCProperties"])
	usual := f.dict(all["D"])
	f.off = map[pdfRef]bool{}
	note := func(v any, off bool) {
		refs, _ := f.get(v).([]any)
		for _, v := range refs {
			if ref, ok := v.(pdfRef); ok {
				f.off[ref] = off
			}
		}
	}
	if f.name(usual["BaseState"]) == "OFF" {
		note(all["OCGs"], true)
	}
	note(usual["ON"], false)
	note(usual["OFF"], true)
}

// isOff is whether what belongs to a layer, or to several, is not shown.
func (f *pdfFile) isOff(v any) bool {
	if ref, ok := v.(pdfRef); ok && f.off[ref] {
		return true
	}
	d := f.dict(v)
	if d["OCGs"] == nil {
		return false
	}
	refs, ok := f.get(d["OCGs"]).([]any)
	if !ok {
		refs = []any{d["OCGs"]}
	}
	f.r.spend(len(refs))
	on, off := 0, 0
	for _, v := range refs {
		if ref, ok := v.(pdfRef); ok && f.off[ref] {
			off++
		} else if ok {
			on++
		}
	}
	if on+off == 0 {
		return false
	}
	policy := string(f.name(d["P"]))
	wanted := on
	if strings.HasSuffix(policy, "Off") {
		wanted = off
	}
	if strings.HasPrefix(policy, "All") {
		return wanted < on+off
	}
	return wanted == 0
}
