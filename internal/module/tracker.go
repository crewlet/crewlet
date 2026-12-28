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
		"items": func(v at) { t.Items = v.itemAddress() },
	})
	if !t.Projects && t.Items.IsZero() {
		a.fail("says nothing of the work there: write by: program, items, or both")
	}
	a.r.tracker = a
	return t
}

// itemAddress reads the address of an item's page. IT NAMES SOMETHING OF THE COMPANY'S: a
// link that anybody's item at the vendor fits would be drawn as one of the company's own.
func (a at) itemAddress() Template {
	t := a.pageAddress(spot{half: companyHalf, own: []string{placeKey}})
	const place = "{" + placeKey + "}"
	switch {
	case t.IsZero():
	case strings.Contains(t.String(), "?"):
		a.fail("has a query, and only a path is read off an address")
	case strings.Count(t.String(), place) != 1 || !slices.Contains(strings.Split(t.String(), "/"), place):
		a.fail("needs %s once, alone between two slashes", place)
	case len(t.Places()) == 1:
		a.fail("is the same for every customer of the app's, so anybody's item would look like one of the company's: " +
			"write the address with its site or workspace in it, or leave items out")
	}
	return t
}

// Forms are how links to the items' pages are drawn, and base is what all their addresses
// begin with. None for a file without their address, or before the settings that it names
// have their answers.
func (t *Tracker) Forms(values Values) (base string, forms []Form) {
	if t.Items.IsZero() {
		return "", nil
	}
	address, err := t.Items.open(values)
	if err != nil {
		return "", nil
	}
	base, _, _ = strings.Cut(address, "{")
	return strings.TrimRight(base, "/"), []Form{{Address: address, Shown: "{" + placeKey + "}"}}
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
