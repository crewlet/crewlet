package module

import "slices"

// Knowledge is what an app that keeps the company's pages does for the engine, beside
// waking agents by its events: its program searches them, and hands over those of the space
// that the company's tool skills are in. THE ENGINE KEEPS NO COPY of a page: an agent reads
// and writes them with its own tools.
type Knowledge struct {
	// Pages is the address of a page, by its `{id}`, and by the key of its `{space}` where
	// that is in it. Only links are drawn by it.
	Pages Template
}

// The places of a page in its address.
const (
	placeSpace = "space"
	placeID    = "id"
)

func (a at) knowledge() *Knowledge {
	k := &Knowledge{}
	a.object(keys{
		"by":    func(v at) { oneOf(v, Bys) },
		"pages": func(v at) { k.Pages = v.companyPage("page", placeID, placeSpace) },
	}, "by")
	a.asks()
	return k
}

// Forms are how links to its pages are drawn, and base is what all their addresses begin
// with. None for a file without their address, or before the settings that it names have
// their answers.
func (k *Knowledge) Forms(values Values) (base string, forms []Form) {
	shown := "page {" + placeID + "}"
	if slices.Contains(k.Pages.Places(), placeSpace) {
		shown = "{" + placeSpace + "} " + shown
	}
	return pageForms(k.Pages, values, shown)
}

// Written is a page of the company's wiki that was written, moved, trashed or brought back:
// ITS ID AND NOTHING OF WHAT BECAME OF IT, since the engine reads it back. Space is the key
// of the one that it is in, and zero where the event does not say: the engine then asks
// about every page.
type Written struct{ ID, Space Value }

func (a at) written() *Written {
	w := &Written{}
	a.object(keys{
		"id":    func(v at) { w.ID = v.value() },
		"space": func(v at) { w.Space = v.value() },
	}, "id")
	a.r.written = append(a.r.written, a)
	return w
}
