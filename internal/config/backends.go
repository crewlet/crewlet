package config

import (
	"slices"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/words"
)

// TrackerConnection is the connection whose app is the company's tracker, and false for a
// company that keeps its work in a tracker of the engine's own or nowhere.
//
// NAMED AND NEVER FOUND, as the wiki and the chat are: an app may be connected for its tools
// alone, beside the engine's own, and an update of a module that takes a job up must not move
// the company's work, its pages or its people.
func (c *Company) TrackerConnection() (string, bool) {
	b := c.Tracker.Backend
	return string(b), b != "" && !b.Own()
}

// KnowledgeConnection is the connection whose app holds the company's pages, named as
// [Company.TrackerConnection] is, and false for a company that keeps them in a knowledge
// base of the engine's own or nowhere.
func (c *Company) KnowledgeConnection() (string, bool) {
	b := c.Knowledge.Backend
	return string(b), b != "" && !b.Own()
}

// ChatConnection is the connection whose app the company talks on, named as
// [Company.TrackerConnection] is, and false for a company on Chatlet or on no chat.
func (c *Company) ChatConnection() (string, bool) {
	b := c.Chat.Backend
	return string(b), b != "" && !b.Own()
}

// VendorChat is the connection of [Company.ChatConnection] with what a person calls it.
func (c *Company) VendorChat() (VendorApp, bool) {
	name, named := c.ChatConnection()
	if !named {
		return VendorApp{}, false
	}
	return c.vendorApp(name), true
}

// VendorKnowledge is the connection of [Company.KnowledgeConnection] with what a person
// calls it.
func (c *Company) VendorKnowledge() (VendorApp, bool) {
	name, named := c.KnowledgeConnection()
	if !named {
		return VendorApp{}, false
	}
	return c.vendorApp(name), true
}

// VendorTracker is the connection of [Company.TrackerConnection] with what a person calls it.
func (c *Company) VendorTracker() (VendorApp, bool) {
	name, named := c.TrackerConnection()
	if !named {
		return VendorApp{}, false
	}
	return c.vendorApp(name), true
}

// VendorApp is somebody else's app that does a job of the company's: its chat, its tracker
// or its knowledge base.
type VendorApp struct {
	// Name is the app's own, which its wakes and what its tools deliver are
	// filed under: a connection's where it is one. Title is how a sentence
	// names it to a person.
	Name, Title string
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

// Use is a job a connection's app does for the company, in a sentence, and the setting that
// gives it one.
type Use struct {
	As      string `json:"as"`
	Setting string `json:"setting"`
}

// uses is each job a company gives one app: whether a module's app can do it, and which
// connection has it.
var uses = []struct {
	Use
	can func(*module.Definition) bool
	has func(*Company) (string, bool)
}{
	{Use{"work tracker", "tracker.backend"}, keepsWork, (*Company).TrackerConnection},
	{Use{"knowledge base", "knowledge.backend"}, keepsPages, (*Company).KnowledgeConnection},
	{Use{"chat", "chat.backend"}, talks, (*Company).ChatConnection},
}

// UsesOf is what the company uses the connection of that name for. One that is used can't
// go: the setting would name nothing.
func (c *Company) UsesOf(connection string) []Use {
	var out []Use
	for _, u := range uses {
		if name, on := u.has(c); on && name == connection {
			out = append(out, u.Use)
		}
	}
	return out
}

// UsesLeft is what else the company could use that connection for: the jobs of d, its module,
// that it has not given to it.
func (c *Company) UsesLeft(connection string, d *module.Definition) []Use {
	var out []Use
	for _, u := range uses {
		if name, on := u.has(c); u.can(d) && (!on || name != connection) {
			out = append(out, u.Use)
		}
	}
	return out
}

// keepsWork reports a module whose app can be a company's tracker, keepsPages one whose app
// can be its knowledge base, and talks one whose app can be its chat.
func keepsWork(d *module.Definition) bool  { return d.Jobs.Tracker != nil }
func keepsPages(d *module.Definition) bool { return d.Jobs.Knowledge != nil }
func talks(d *module.Definition) bool      { return d.Jobs.Chat != nil }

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
	instead := "Write " + words.Or(own) + ", since the company is connected to no app that " + job
	if able := c.ableTo(does); len(able) > 0 {
		instead = "Write " + words.Or(own) + ", or name a connection to an app that " + job + ": " + words.Or(able)
	}
	if read {
		p.addSaying(at, ErrConflict, d.Title+" is no app that "+job+".",
			"%s is a connection to %s, which is no app that %s. %s", name, d.Title, job, instead)
		return
	}
	p.addSaying(at, ErrUnknownValue, "This company is not connected to anything called "+name+".",
		"%q is no connection of the company's. %s", name, instead)
}
