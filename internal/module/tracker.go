package module

import (
	"slices"
	"strings"
)

// Tracker is what an app that keeps the company's work does for the engine, beside waking
// agents by its events. THE ENGINE KEEPS NO COPY of what is there: an agent reads and
// writes it with its own tools.
type Tracker struct {
	// Projects is that the program says which projects there are.
	Projects bool

	// Items is the address of an item's page, by how its people write one in `{key}`.
	// Only links are drawn by it.
	Items Template
}

// placeKey is the place of a tracker's item in its address.
const placeKey = "key"

func (a at) tracker() *Tracker {
	t := &Tracker{}
	a.object(keys{
		"by": func(v at) {
			t.Projects = oneOf(v, Bys) != ""
			v.asks()
		},
		"items": func(v at) { t.Items = v.companyPage("item", placeKey) },
	})
	if !t.Projects && t.Items.IsZero() {
		a.fail("says nothing of the work there: write by: program, items, or both")
	}
	a.r.tracker = a
	return t
}

// companyPage reads the address of the page of one thing at the app, by the place that says
// which, and by those that may stand in it too. IT NAMES SOMETHING OF THE COMPANY'S: a link
// that anybody's at the vendor fits would be drawn as one of the company's own.
func (a at) companyPage(thing, which string, may ...string) Template {
	return a.ownPage(thing, spot{half: companyHalf}, which, may...)
}

// ownPage is [at.companyPage] with what else may stand in the address.
func (a at) ownPage(thing string, s spot, which string, may ...string) Template {
	s.own = append([]string{which}, may...)
	t := a.pageAddress(s)
	if t.IsZero() {
		return t
	}
	if strings.Contains(t.String(), "?") {
		a.fail("has a query, and only a path is read off an address")
		return t
	}
	road, others := strings.Split(t.String(), "/"), len(t.Places())
	for _, own := range s.own {
		place := "{" + own + "}"
		stands := strings.Count(t.String(), place)
		if others -= stands; stands == 0 && own != which {
			continue
		}
		if stands != 1 || !slices.Contains(road, place) {
			a.fail("needs %s once, alone between two slashes", place)
			return t
		}
	}
	if others == 0 {
		a.fail("is the same for every customer of the app's, so anybody's %s would look like one of the company's: "+
			"write the address with its site or workspace in it, or leave %[1]ss out", thing)
	}
	return t
}

// Forms are how links to the items' pages are drawn, and base is what all their addresses
// begin with. None for a file without their address, or before the settings that it names
// have their answers.
func (t *Tracker) Forms(values Values) (base string, forms []Form) {
	return pageForms(t.Items, values, "{"+placeKey+"}")
}

func pageForms(address Template, values Values, shown string) (base string, forms []Form) {
	if address.IsZero() {
		return "", nil
	}
	open, err := address.open(values)
	if err != nil {
		return "", nil
	}
	base, _, _ = strings.Cut(open, "{")
	return strings.TrimRight(base, "/"), []Form{{Address: open, Shown: shown}}
}

// settleTracker holds that work there reaches somebody: the engine asks for none of it.
func (r *reader) settleTracker(d *Definition) {
	if d.Jobs.Tracker == nil {
		return
	}
	if d.Webhook == nil || !slices.ContainsFunc(d.Webhook.Events, func(e Event) bool { return !e.Work.ID.IsZero() }) {
		r.tracker.fail("keeps the company's work, and no event says which item it is about: add work to one")
	}
}
