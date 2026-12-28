package config

import (
	"slices"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/words"
)

// TrackerConnection is the connection whose app is the company's tracker, and false for a
// company that keeps its work in a tracker of the engine's own or nowhere.
//
// NAMED AND NEVER FOUND, unlike the chat ([Company.VendorChat]): a tracker may be connected
// for its tools alone, beside Worklet, and an update of a module that takes the job up must
// not move the company's work.
func (c *Company) TrackerConnection() (string, bool) {
	b := c.Tracker.Backend
	return string(b), b != "" && !b.Own()
}

// VendorTracker is the connection of [Company.TrackerConnection] with what a person calls it.
func (c *Company) VendorTracker() (VendorApp, bool) {
	name, named := c.TrackerConnection()
	if !named {
		return VendorApp{}, false
	}
	return c.vendorApp(name), true
}

// vendorApp is the connection of that name: by its name alone where nobody read its module.
func (c *Company) vendorApp(name string) VendorApp {
	if d, read := c.Connected(name); read {
		return VendorApp{Name: name, Title: module.ConnectionName(d.Title, c.ConnectionOf(name), name)}
	}
	return VendorApp{Name: name, Title: name}
}

// ableTo is each connection whose module does a job, by name.
func (c *Company) ableTo(does func(*module.Definition) bool) []string {
	return slices.DeleteFunc(c.Connections(), func(name string) bool {
		d, read := c.Connected(name)
		return !read || !does(d)
	})
}

// NamedBy is each setting that says what the company uses the connection of that name for.
// One that is named can't go: the setting would name nothing.
func (c *Company) NamedBy(connection string) []string {
	var out []string
	if name, on := c.TrackerConnection(); on && name == connection {
		out = append(out, "tracker.backend")
	}
	return out
}

// keepsWork reports a module whose app can be a company's tracker.
func keepsWork(d *module.Definition) bool { return d.Jobs.Tracker != nil }

// judgeNamed holds a setting that names a connection to one whose module does the job. own
// are the setting's other words, and job is the job in a sentence: "keeps work".
//
// A CONNECTION WHOSE MODULE NOBODY READ IS NO FAULT HERE: what it does is not known, and
// its module's own fault says so.
func (c *Company) judgeNamed(p *problems, at Path, name string, own []string, job string, does func(*module.Definition) bool) {
	d, read := c.Connected(name)
	if read && does(d) || !read && c.connects(name) {
		return
	}
	instead := "write " + words.Or(own) + ", since the company is connected to no app that " + job
	if able := c.ableTo(does); len(able) > 0 {
		instead = "write " + words.Or(own) + ", or name a connection to an app that " + job + ": " + words.Or(able)
	}
	if read {
		p.addSaying(at, ErrConflict, d.Title+" is no app that "+job+".",
			"%s is a connection to %s, which is no app that %s; %s", name, d.Title, job, instead)
		return
	}
	p.addSaying(at, ErrUnknownValue, "This company is not connected to anything called "+name+".",
		"%q is no connection of the company's; %s", name, instead)
}
