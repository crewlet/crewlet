package deliver

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/codehost"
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

	// By is the account that acted, and ByName what its owner goes by at the vendor, which
	// they chose.
	By     string
	ByName string `untrusted:"name"`

	// About is what it belongs to, and Chat where in the app's chat it stands, nil
	// for what is no message there.
	About string
	Chat  *Place

	Title string `untrusted:"name"`
	Link  string `untrusted:"name"`

	Text   string `untrusted:"fence"`
	Writer string

	// Comment is what a comment is on, and nil for an event that is none.
	Comment *Comment

	// Work is the item it is about, zero where the message names none.
	Work WorkItem

	Facts  []Fact
	Commit string
	Answer *Answer

	doc module.Doc
}

// WorkItem is the ticket, issue or task a delivery is about, as
// [module.WorkItem] says where each stands.
type WorkItem struct{ ID, Key, Project string }

// Place is where in the app's chat a message stands, as [module.ChatPlace] says.
type Place struct {
	Channel, Message string

	// Thread is the message that this one is a reply under, and empty for one that is
	// under none. Threaded says that the app has threads.
	Thread   string
	Threaded bool

	Direct bool
}

// Conversation is what the message belongs to: its thread, which it begins itself where it
// is under no other, and the whole channel where that is direct or has no threads.
func (p Place) Conversation() string {
	if p.Direct {
		return p.Channel
	}
	return p.inChannel(p.Anchor())
}

// Batch is what the message is handled together with, which is its conversation but in a
// direct channel's thread: messages under two of them are answered in two places.
func (p Place) Batch() string {
	if p.Thread != "" {
		return p.inChannel(p.Thread)
	}
	return p.Conversation()
}

// Anchor is what an answer goes under: the message that this one is under, or this one,
// and the channel itself where the app has no threads.
func (p Place) Anchor() string {
	if !p.Threaded {
		return p.Channel
	}
	return cmp.Or(p.Thread, p.Message)
}

func (p Place) inChannel(anchor string) string {
	if anchor == p.Channel {
		return p.Channel
	}
	return p.Channel + ":" + anchor
}

// Fact is one pair of [module.Event.Facts] the message has a value for.
type Fact struct {
	Name  string
	Value string `untrusted:"name"`
}

// Comment is the part of its thing that a comment is on, empty for the whole, and whether it is
// on one that the message doesn't name.
type Comment struct {
	Part    string `untrusted:"name"`
	Unnamed bool
}

// Answer is the module's tool that answers here, and the arguments the message
// has a value for.
type Answer struct {
	With string
	Args []Fact
}

// Find is which of w's events d is, by its place in the file, and false for a delivery that
// is none of them: a vendor sends more than a module has a use for.
func Find(w *module.Webhook, d module.Doc) (int, bool) {
	i := slices.IndexFunc(w.Events, func(e module.Event) bool { return e.When.Holds(d) })
	return i, i >= 0
}

// Read is what d says, and false for a delivery that is none of w's events ([Find]).
func Read(w *module.Webhook, d module.Doc) (Reading, bool) {
	i, ok := Find(w, d)
	if !ok {
		return Reading{}, false
	}
	e := &w.Events[i]
	says := func(v module.Value) string {
		s, _ := v.Read(d)
		return s
	}
	r := Reading{
		Event: e, ID: says(w.ID), At: instant(w.At, d), By: says(e.By), ByName: says(e.ByName),
		About: says(e.About), Title: says(e.Title), Link: says(e.Link), Text: says(e.Text),
		Writer: says(e.Writer), Commit: says(e.Commit), doc: d,
	}
	if e.Chat != nil {
		if r.Chat = placeOf(e.Chat, says); r.Chat != nil {
			r.About = r.Chat.Conversation()
		}
	}
	if c := e.Comment; c != nil {
		r.Comment = &Comment{Part: says(c.Part), Unnamed: len(c.Unnamed) > 0 && c.Unnamed.Holds(d)}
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

// placeOf is where the message stands, and nil where it does not say its channel or its own
// id: it is then a message of no conversation. ONE THAT IS UNDER ITSELF IS UNDER NONE, as an
// app writes that begins a thread with its first reply.
func placeOf(c *module.ChatPlace, says func(module.Value) string) *Place {
	p := &Place{Channel: says(c.Channel), Message: says(c.Message), Thread: says(c.Thread),
		Threaded: !c.Thread.IsZero(), Direct: c.Direct}
	if p.Channel == "" || p.Message == "" {
		return nil
	}
	if p.Thread == p.Message {
		p.Thread = ""
	}
	return p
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

// Page is the page of the company's wiki that the delivery says is another than it was, with
// the key of its space where it says that, and false for one that says so of none.
func (r Reading) Page() (id, space string, ok bool) {
	w := r.Event.Tells.Page
	if w == nil {
		return "", "", false
	}
	id, ok = w.ID.Read(r.doc)
	space, _ = w.Space.Read(r.doc)
	return id, space, ok && id != ""
}

// In reports whether the event is about the space of that key: it says so of the page it
// tells of, or wakes whoever has that space.
func (r Reading) In(space string) bool {
	if space == "" {
		return false
	}
	is := func(key string) bool { return strings.EqualFold(strings.TrimSpace(key), space) }
	if _, of, told := r.Page(); told && is(of) {
		return true
	}
	return slices.ContainsFunc(r.Event.For, func(a module.Audience) bool { return slices.ContainsFunc(a.Space.All(r.doc), is) })
}

// ID is what tells d from a repeat of itself, and empty where it does not say.
func ID(w *module.Webhook, d module.Doc) string {
	id, _ := w.ID.Read(d)
	return id
}

// instant reads a moment, zero for one that is not there or is none. A DATE ALONE IS NONE: read as
// one it is the midnight before whatever happened on that day.
func instant(v module.Value, d module.Doc) time.Time {
	text, _ := v.Read(d)
	if _, err := time.Parse(time.DateOnly, strings.TrimSpace(text)); err == nil {
		return time.Time{}
	}
	at, _ := module.Moment(text)
	return at
}
