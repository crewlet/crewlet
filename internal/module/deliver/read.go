package deliver

import (
	"slices"
	"strconv"
	"time"

	"github.com/crewlet/crewlet/internal/module"
)

// Reading is what one delivery says, by the event it is. An empty field is one
// the message does not have.
type Reading struct {
	Event *module.Event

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

	Facts  []Fact
	Answer *Answer

	doc module.Doc
}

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

// Read is what d says, and false for a delivery that is none of w's events: a
// vendor sends more than a module has a use for.
func Read(w *module.Webhook, d module.Doc) (Reading, bool) {
	i := slices.IndexFunc(w.Events, func(e module.Event) bool { return e.When.Holds(d) })
	if i < 0 {
		return Reading{}, false
	}
	e := &w.Events[i]
	says := func(v module.Value) string {
		s, _ := v.Read(d)
		return s
	}
	r := Reading{
		Event: e, ID: says(w.ID), At: instant(w.At, d), By: says(e.By), About: says(e.About),
		Title: says(e.Title), Link: says(e.Link), Text: says(e.Text), Writer: says(e.Writer),
		doc: d,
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

// ID is what tells d from a repeat of itself, and empty where it does not say.
func ID(w *module.Webhook, d module.Doc) string {
	id, _ := w.ID.Read(d)
	return id
}

// instant reads a moment, zero for one that is not there or is none.
func instant(i *module.Instant, d module.Doc) time.Time {
	if i == nil {
		return time.Time{}
	}
	text, ok := i.From.First(d)
	if !ok {
		return time.Time{}
	}
	if i.Unit == module.InstantRFC3339 {
		at, err := time.Parse(time.RFC3339, text)
		if err != nil {
			return time.Time{}
		}
		return at.UTC()
	}
	n, err := strconv.ParseInt(text, 10, 64)
	switch {
	case err != nil || n <= 0:
		return time.Time{}
	case i.Unit == module.InstantUnixMS:
		return time.UnixMilli(n).UTC()
	}
	return time.Unix(n, 0).UTC()
}
