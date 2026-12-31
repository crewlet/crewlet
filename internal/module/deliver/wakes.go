package deliver

import (
	"slices"

	"github.com/crewlet/crewlet/internal/module"
)

// Agent is one agent of the company as the vendor knows it.
type Agent struct {
	Handle string

	// IDs are every id its account acts and is named under, and Name its name
	// there. A mention holds one or the other. Both are empty for an agent
	// with no account there, which can still be named by its handle.
	IDs  []string
	Name string

	// On says that its account can be used now, as the last sync saw it. One may be known
	// before a person has let it in. Lost is one that could be used and no longer can, since
	// somebody turned it off there: what it alone shows is then unread, and not gone.
	On, Lost bool
}

// Follower is an agent that is in a conversation already.
type Follower struct {
	Handle string

	// Awaited says that it is there because somebody waited for its answer,
	// and not because it only spoke.
	Awaited bool
}

// Company is what the message cannot say.
type Company struct {
	Agents []Agent

	// People are the accounts that the company's people have there, as each wrote theirs
	// down. An event wakes none of them, but one that names a person is no orphan
	// ([module.Audience.Otherwise]).
	People []string

	// Account is an account as Agents and People have it, for a vendor to whom two that
	// differ in case alone are one. Nil where case tells them apart.
	Account func(id string) string

	// ProjectLead and SpaceLead are the handle of whoever has this project, or this
	// page space, in the company, and empty where nobody does or two could be meant.
	ProjectLead, SpaceLead func(key string) string

	// Addressee is the agent whose own address the delivery came to, empty
	// for the company's.
	Addressee string

	// Followers are the agents in this conversation, which only an event
	// that asks for them needs ([Reading.AsksFollowers]).
	Followers []Follower

	// Setting is a value of the company's (`company.triage`), and false for
	// one nobody filled in.
	Setting func(place string) (string, bool)
}

// Wake is one agent an event wakes.
type Wake struct {
	Handle string

	// Entry is which of the event's entries names it, by its place in the file.
	Entry int

	// Because is why it reaches this agent, in the definition's words, and
	// Waits says that somebody waits for its answer.
	Because string
	Waits   bool

	// Joins says that this event brings the agent into the conversation, so
	// that later ones reach it as a follower. Being the one an address
	// belongs to does not: every message of a channel would. Nor does having
	// the project or the page space: such an entry is for want of somebody
	// nearer, and a lead who hands the thing on would hear all that is done to it.
	Joins bool
}

// AsksFollowers reports whether any of the event's entries wakes those who
// are in the conversation already.
func (r Reading) AsksFollowers() bool {
	return slices.ContainsFunc(r.Event.For, func(a module.Audience) bool { return a.Followers })
}

// Actor is the agent that acted, and false where it was nobody of the
// company's or the vendor does not say.
func (r Reading) Actor(c Company) (string, bool) {
	by := c.account(r.By)
	for _, a := range c.Agents {
		if by != "" && slices.Contains(a.IDs, by) {
			return a.Handle, true
		}
	}
	return "", false
}

// account is id as the company's agents have theirs.
func (c Company) account(id string) string {
	if c.Account == nil {
		return id
	}
	return c.Account(id)
}

func (c Company) accounts(ids []string) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = c.account(id)
	}
	return out
}

// Wakes is whom the event names, in the order of its entries, each agent once
// and with the first reason, and at an agent's own address that agent alone. The
// agent that acted is among them where an entry names it: whether its own act is
// news to it is for the caller, which knows [module.Event.TellAuthor] and records
// why an agent was not woken.
func (r Reading) Wakes(c Company) []Wake {
	var out []Wake
	for i, a := range r.Event.For {
		if a.Otherwise && (len(out) > 0 || r.namesPerson(r.Event.For[:i], c)) {
			continue
		}
		for _, w := range r.named(a, c) {
			if !slices.ContainsFunc(out, func(had Wake) bool { return had.Handle == w.Handle }) {
				w.Because, w.Entry = a.Because, i
				out = append(out, w)
			}
		}
	}
	// LAST, or an entry that counts only where nobody was named would count at every
	// address but that of the one who was.
	return slices.DeleteFunc(out, func(w Wake) bool { return c.Addressee != "" && w.Handle != c.Addressee })
}

// Found is what the entry a found in the message where it looks for whom to wake: the
// accounts, those it leaves out aside, or what it says of a project or a page space. Empty
// for an entry that looks nowhere, such as one for an agent of the company's settings.
func (r Reading) Found(a module.Audience, c Company) []string {
	switch {
	case !a.Account.IsZero():
		return r.accountsOf(a, c)
	case !a.Project.IsZero():
		return a.Project.All(r.doc)
	case !a.Space.IsZero():
		return a.Space.All(r.doc)
	}
	return nil
}

// namesPerson reports whether one of the entries names a person of the company's, who has the
// thing then: a lead need not look after it. The one who acted counts as an agent does.
func (r Reading) namesPerson(entries []module.Audience, c Company) bool {
	return slices.ContainsFunc(entries, func(a module.Audience) bool {
		switch {
		case !a.Account.IsZero():
			return slices.ContainsFunc(r.accountsOf(a, c), func(id string) bool { return slices.Contains(c.People, id) })
		case !a.Mention.IsZero():
			mentioned := r.mentionedBy(a, c)
			// THE ONE ACCOUNT THEY WROTE DOWN stands for the id and for the name: which of
			// the two it is, their app's module decided when it asked for it.
			return slices.ContainsFunc(c.People, func(id string) bool { return mentioned(Agent{IDs: []string{id}, Name: id}) })
		}
		return false
	})
}

// accountsOf are the accounts that an entry names, but for those it leaves out, in the order
// the message has them, so the same delivery wakes in the same order on every node.
func (r Reading) accountsOf(a module.Audience, c Company) []string {
	before := c.accounts(a.Except.Values(r.doc))
	return slices.DeleteFunc(c.accounts(a.Account.All(r.doc)), func(id string) bool {
		return id == "" || slices.Contains(before, id)
	})
}

// mentionedBy is whether an entry's text mentions somebody, and the one before it did not.
func (r Reading) mentionedBy(a module.Audience, c Company) func(Agent) bool {
	texts, before := folded(a.Mention.All(r.doc)), folded(a.Except.Values(r.doc))
	return func(g Agent) bool {
		ways := MentionsOf(a.As, g, c.Setting)
		in := func(text string) bool {
			return slices.ContainsFunc(ways, func(as string) bool { return mentions(text, as) })
		}
		return slices.ContainsFunc(texts, in) && !slices.ContainsFunc(before, in)
	}
}

// named is whom one entry names.
func (r Reading) named(a module.Audience, c Company) []Wake {
	var out []Wake
	add := func(handle string, waits, joins bool) {
		out = append(out, Wake{Handle: handle, Waits: waits, Joins: joins})
	}
	known := func(handle string) bool {
		return handle != "" && slices.ContainsFunc(c.Agents, func(g Agent) bool { return g.Handle == handle })
	}
	leads := func(what module.Value, lead func(string) string) {
		if lead == nil {
			return
		}
		for _, key := range what.All(r.doc) {
			if handle := lead(key); known(handle) {
				add(handle, a.Waits, false)
			}
		}
	}
	switch {
	case !a.Account.IsZero():
		for _, id := range r.accountsOf(a, c) {
			for _, g := range c.Agents {
				if slices.Contains(g.IDs, id) {
					add(g.Handle, a.Waits, true)
				}
			}
		}
	case !a.Mention.IsZero():
		mentioned := r.mentionedBy(a, c)
		for _, g := range c.Agents {
			if mentioned(g) {
				add(g.Handle, a.Waits, true)
			}
		}
	case !a.Project.IsZero():
		leads(a.Project, c.ProjectLead)
	case !a.Space.IsZero():
		leads(a.Space, c.SpaceLead)
	case a.Followers:
		for _, f := range c.Followers {
			if known(f.Handle) {
				// One that only spoke here owes nobody an answer. If it did,
				// agents in one conversation would answer each other for ever.
				add(f.Handle, a.Waits && f.Awaited, false)
			}
		}
	case a.Addressee:
		if known(c.Addressee) {
			add(c.Addressee, a.Waits, false)
		}
	case !a.Agent.IsZero():
		place, _ := a.Agent.Only()
		if handle, ok := setting(c, place); ok && known(handle) {
			add(handle, a.Waits, true)
		}
	}
	return out
}

// folded is texts as mentions are looked for in them, once and not once for
// each agent: a text may be megabytes long.
func folded(texts []string) []string {
	out := make([]string, len(texts))
	for i, t := range texts {
		out[i] = fold(t)
	}
	return out
}

func setting(c Company, place string) (string, bool) {
	if c.Setting == nil || place == "" {
		return "", false
	}
	return c.Setting(place)
}
