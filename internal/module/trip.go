package module

import (
	"net/url"
	"slices"
)

// Trip is one way a person is sent to the vendor and back for an agent's account: to make
// an app there from what the program wrote, or to approve one. A step of a change waits
// for it by its name. The program says where it leads as somebody sets out, and is asked
// what came of it as they are back.
type Trip struct {
	Name string

	// Label is its button's ("Install on GitHub").
	Label string
}

// maxTrips is how many steps a change has, each of which may wait for one.
const maxTrips = maxChangeSteps

func (a at) trip(name string) Trip {
	t := Trip{Name: name}
	a.object(keys{
		"by": func(v at) {
			if oneOf(v, Bys) == ByProgram {
				v.asks(companyHalf, agentHalf)
			}
		},
		"label": func(v at) { t.Label = v.phrase(maxLabel) },
	}, "by", "label")
	return t
}

// Trips are the ways to the vendor and back, none for most modules.
func (d *Definition) Trips() []Trip {
	if d.Agent == nil || d.Agent.Access == nil {
		return nil
	}
	return d.Agent.Access.Trips
}

// Trip is the one of that name, and false where the module has none.
func (d *Definition) Trip(name string) (Trip, bool) {
	trips := d.Trips()
	if i := slices.IndexFunc(trips, func(t Trip) bool { return t.Name == name }); i >= 0 {
		return trips[i], true
	}
	return Trip{}, false
}

// Leads reports whether a person may be sent to u: to a host the module sends requests to
// or one of its pages', with the company's answers in it. Whoever installed the module
// agreed to both ([Definition.PageHosts]).
func (d *Definition) Leads(u *url.URL, values Values) (bool, error) {
	_, leads, _, err := among(slices.Concat(d.Hosts, d.PageHosts()), u, values)
	return leads, err
}
