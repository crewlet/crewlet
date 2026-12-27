package mailread

import "strings"

// pdfPaint is how the numbers of a color are read (ISO 32000-1, section 8.6).
type pdfPaint struct {
	parts int       // 1 for a gray, 3 for red, green and blue, 4 for the inks of a printer, else 0
	spot  bool      // whether they count an ink that only a printer knows. None of it is white
	base  *pdfPaint // of a color that is a place in a table, how that is read
	table string
}

// ink is what something is painted in.
type ink struct {
	color
	known bool // or whether it is a pattern, or a color that only a printer knows
}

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

// paintOf reads a color space, which a page has a name for or which stands in the file.
func (f *pdfFile) paintOf(v any, named pdfDict, depth int) pdfPaint {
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
		if own := f.dict(named["ColorSpace"])[name]; own != nil {
			return f.paintOf(own, nil, depth+1)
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
		return pdfPaint{parts: n}
	case pdfName("CalGray"), pdfName("CalRGB"):
		return f.paintOf(list[0], nil, depth+1)
	case pdfName("Separation"), pdfName("DeviceN"):
		return pdfPaint{spot: true}
	case pdfName("Indexed"), pdfName("I"):
		if len(list) < 4 {
			return pdfPaint{}
		}
		base := f.paintOf(list[1], named, depth+1)
		p := pdfPaint{base: &base}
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

// ink is the color that operands set.
func (p *pdfPaint) ink(operands []any) ink {
	var n []float64
	for _, v := range operands {
		part, ok := v.(float64)
		if !ok { // the name of a pattern
			return ink{}
		}
		n = append(n, min(max(part, 0), 255))
	}
	switch {
	case p.spot:
		for _, part := range n {
			if part > 1-0.98 {
				return ink{}
			}
		}
		return ink{white, true}
	case p.base != nil && len(n) == 1:
		var parts []any
		for i := range p.base.parts {
			if at := int(n[0])*p.base.parts + i; at < len(p.table) {
				parts = append(parts, float64(p.table[at])/255)
			}
		}
		return p.base.ink(parts)
	case p.parts != len(n):
		return ink{}
	}
	for i := range n {
		n[i] = min(n[i], 1)
	}
	switch p.parts {
	case 1:
		return ink{color{n[0], n[0], n[0], 1}, true}
	case 3:
		return ink{color{n[0], n[1], n[2], 1}, true}
	case 4:
		return ink{color{(1 - n[0]) * (1 - n[3]), (1 - n[1]) * (1 - n[3]), (1 - n[2]) * (1 - n[3]), 1}, true}
	}
	return ink{}
}

// first is the color that a page has where it names a color space and no color.
func (p *pdfPaint) first() ink {
	switch {
	case p.base != nil:
		return p.ink([]any{0.0})
	case p.parts == 1 || p.parts == 3 || p.parts == 4:
		return ink{black, true}
	}
	return ink{}
}

// layers are the parts of a PDF that can be switched on and off, by whether they are off
// where nobody touched them (section 8.11).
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
