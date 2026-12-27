package deliver

import (
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/codehost"
	"github.com/crewlet/crewlet/internal/module"
)

// Reading is what one delivery says, by the event it is. An empty field is one
// the message does not have.
type Reading struct {
	Event *module.Event

	// Agent is the one whose own address it came to, empty for the company's.
	Agent string

	// ID tells the delivery from a repeat of itself.
	ID string

	// At is when it happened by the vendor's clock, zero where the message
	// does not say.
	At time.Time

	// By is the account that acted.
	By string

	About string
	Title string
	Link  string

	Text   string
	Writer string

	// Work is the item it is about, zero where the message names none.
	Work WorkItem

	Facts  []Fact
	Answer *Answer

	doc module.Doc
}

// WorkItem is the ticket, issue or task a delivery is about, as
// [module.WorkItem] says where each stands.
type WorkItem struct{ ID, Key, Project string }

// Fact is one pair of [module.Event.Facts] the message has a value for.
type Fact struct {
	Name  string
	Value string
}

// Answer is the module's tool that answers here, and the arguments the message
// has a value for.
type Answer struct {
	With string
	Args []Fact
}

// Read is what d says, which came to agent's own address, or to the company's where none is
// named. It is false for a delivery that is none of w's events there: a vendor sends more
// than a module has a use for.
func Read(w *module.Webhook, agent string, d module.Doc) (Reading, bool) {
	i := slices.IndexFunc(w.Events, func(e module.Event) bool { return comesTo(e.Address, agent) && e.When.Holds(d) })
	if i < 0 {
		return Reading{}, false
	}
	e := &w.Events[i]
	says := func(v module.Value) string {
		s, _ := v.Read(d)
		return s
	}
	r := Reading{
		Event: e, Agent: agent, ID: says(w.ID), At: instant(w.At, d), By: says(e.By), About: says(e.About),
		Title: says(e.Title), Link: says(e.Link), Text: says(e.Text), Writer: says(e.Writer),
		doc: d,
	}
	// BY ITS ID OR NOT AT ALL: a move or a rename changes a key, and one item would
	// be charged as two.
	if id := says(e.Work.ID); id != "" {
		r.Work = WorkItem{ID: id, Key: says(e.Work.Key), Project: says(e.Work.Project)}
	}
	for _, f := range e.Facts {
		if v := says(f.Value); v != "" {
			r.Facts = append(r.Facts, Fact{Name: f.Name, Value: v})
		}
	}
	if e.Answer != nil {
		r.Answer = &Answer{With: e.Answer.With}
		for _, g := range e.Answer.Args {
			if v := says(g.From); v != "" {
				r.Answer.Args = append(r.Answer.Args, Fact{Name: g.Name, Value: v})
			}
		}
	}
	return r, true
}

// Settled is the change at the code host that the delivery says was merged or closed, and
// false for one that says so of none. Without a time of the change's own it was when the
// delivery says that it happened.
func (r Reading) Settled() (codehost.Settled, bool) {
	s := r.Event.Tells.Change
	if s == nil {
		return codehost.Settled{}, false
	}
	address, ok := s.Address.Read(r.doc)
	at := instant(s.At, r.doc)
	if at.IsZero() {
		at = r.At
	}
	return codehost.Settled{Address: address, State: codehost.State(s.State), At: at}, ok
}

// comesTo reports whether what is taken at only, or anywhere where that is empty, is taken
// at the address of agent, or of the company where none is named.
func comesTo(only module.Address, agent string) bool {
	return only == "" || only == module.AddressOf(agent)
}

// ID is what tells d from a repeat of itself, and empty where it does not say.
func ID(w *module.Webhook, d module.Doc) string {
	id, _ := w.ID.Read(d)
	return id
}

// instant reads a moment, zero for one that is not there or is none.
func instant(v module.Value, d module.Doc) time.Time {
	text, _ := v.Read(d)
	at, _ := module.Moment(text)
	return at
}
