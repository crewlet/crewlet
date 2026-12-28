package config

import (
	"maps"
	"reflect"
	"slices"

	"github.com/crewlet/crewlet/internal/envref"
	"github.com/crewlet/crewlet/internal/module"
)

// credentialFaults refuses the credential of a connection whose module has a tool that asks
// an administrator, named anywhere but under `integrations`: from a tool server or a box, an
// agent calls the app with it and nobody is asked, no cap holds and neither does the agent's
// scope. A connection under `integrations` may share it, since the engine makes those calls.
//
// ONLY WHAT c BRINGS and was did not have, as for people's accounts ([Company.contactFaults]):
// a module's next version can bring its first such tool, and a company that has the
// credential elsewhere by then must still be able to take that version, and to write
// anything else after it. Of a place ([placeOf]) that has more of them than before all are
// named, since a list's order doesn't say which is new.
func (c *Company) credentialFaults(was *Company) error {
	held := c.heldCredentials()
	if len(held) == 0 {
		return nil
	}
	stood, now := was.namedOutside(), c.namedOutside()
	var p problems
	for _, variable := range slices.Sorted(maps.Keys(held)) {
		// A connection that this change gives the variable to makes a fault of every place.
		of := held[variable]
		connection, anew := of[0], false
		if i := slices.IndexFunc(of, func(name string) bool { return !was.signedInWith(name, variable, c) }); i >= 0 {
			connection, anew = of[i], true
		}
		d, _ := c.Connected(connection)
		title := module.ConnectionName(d.Title, c.ConnectionOf(connection), connection)
		for _, place := range slices.Sorted(maps.Keys(now[variable])) {
			here := now[variable][place]
			if !anew && len(here) <= len(stood[variable][place]) {
				continue
			}
			for _, path := range here {
				p.add(path, ErrConflict, "${%s} is a credential of %s, where an administrator allows some calls "+
					"before they are made. An agent that has it here makes them unasked: give this place a "+
					"credential of its own, or take it out", variable, title)
			}
		}
	}
	_, index := c.organization()
	return index.locate(p.err())
}

// heldCredentials is each variable that is a credential of a connection whose module has a
// tool that asks an administrator, with those connections: what a secret of its settings
// names, and what the engine keeps for it or for an agent there. A product signs in with
// what it rests on, so that connection's are the product's too. A module this node could
// not read says nothing here.
func (c *Company) heldCredentials() map[string][]string {
	of := map[string][]string{} // the credentials of each connection
	for f := range c.forms(c.Connected) {
		of[f.connection] = append(of[f.connection], keptNames(f)...)
		if f.agent != "" {
			continue
		}
		for _, setting := range f.Settings {
			if text, is := c.Integrations.Connections[f.connection].Settings[setting.Name].(string); is && setting.Kind == module.SettingSecret {
				of[f.connection] = append(of[f.connection], envref.Names(text)...)
			}
		}
	}
	out := map[string][]string{}
	for _, name := range c.Connections() {
		d, read := c.Connected(name)
		if !read || !slices.ContainsFunc(d.Tools, func(t module.Tool) bool { return t.Asks != nil }) {
			continue
		}
		for _, at := range c.signsInWith(name) {
			for _, variable := range of[at] {
				if !slices.Contains(out[variable], name) {
					out[variable] = append(out[variable], name)
				}
			}
		}
	}
	return out
}

// keptNames is the names the engine keeps f's credentials under.
func keptNames(f form) []string {
	var out []string
	for _, k := range f.Keeps {
		if k.Stored() && k.Secret {
			out = append(out, f.space.SecretName(k.Name, f.agent))
		}
	}
	for _, s := range f.Settings {
		if s.Kind == module.SettingSecret && f.agent != "" {
			out = append(out, f.space.SecretName(s.Name, f.agent))
		}
	}
	return out
}

// signsInWith is the connections whose credentials the one of that name signs in with.
func (c *Company) signsInWith(name string) []string {
	if base := c.Integrations.Connections[name].Base; base != "" {
		return []string{name, base}
	}
	return []string{name}
}

// signedInWith reports whether the connection of that name had the variable before the
// change to now: its settings named it, whether or not its module called that a secret, or
// the engine keeps it, which it does under the same name for as long as there is a connection.
func (c *Company) signedInWith(name, variable string, now *Company) bool {
	if c == nil || !c.connects(name) {
		return false
	}
	had := false
	for _, at := range c.signsInWith(name) {
		walkStrings(reflect.ValueOf(c.Integrations.Connections[at].Settings), nil, func(_ Path, text string) {
			had = had || slices.Contains(envref.Names(text), variable)
		})
	}
	if had {
		return true
	}
	for f := range now.forms(now.Connected) {
		if slices.Contains(c.signsInWith(name), f.connection) && slices.Contains(keptNames(f), variable) {
			return true
		}
	}
	return false
}

// namedOutside is where each variable is named outside `integrations`: its paths, by the
// place each is at ([placeOf]).
func (c *Company) namedOutside() map[string]map[string][]Path {
	out := map[string]map[string][]Path{}
	if c == nil {
		return out
	}
	owners := c.placeOwners()
	walkStrings(reflect.ValueOf(c), nil, func(here Path, text string) {
		if len(here) == 0 || here[0] == "integrations" {
			return
		}
		for _, variable := range envref.Names(text) {
			if out[variable] == nil {
				out[variable] = map[string][]Path{}
			}
			place := placeOf(here, owners)
			out[variable][place] = append(out[variable][place], slices.Clone(here))
		}
	})
	return out
}

// placeOwners is each agent and unit of the company by the path it is at.
func (c *Company) placeOwners() map[string]string {
	owners := map[string]string{}
	for unit, at := range c.EachUnit() {
		owners[at.String()] = "units " + unit.IdentityKey()
	}
	for role, at := range c.EachRole() {
		owners[at.String()] = "roles " + role.IdentityKey()
	}
	return owners
}

// placeOf is the place a path is at, the same whatever order the document's lists are in.
//
// WHOSE IT IS COMES FIRST, for an agent or a unit: who has a credential is what the rule is
// about, so one that goes from an agent to another is in a new place, and one whose agent
// moves to another unit is not. An entry of any other list has no name that stays, so its
// position is left out and the places of such a list count together.
func placeOf(here Path, owners map[string]string) string {
	place := ""
	for i := len(here); i > 0; i-- {
		if owner, is := owners[here[:i].String()]; is {
			place, here = owner+" ", here[i:]
			break
		}
	}
	return place + slices.DeleteFunc(slices.Clone(here), func(segment any) bool { _, is := segment.(int); return is }).String()
}
