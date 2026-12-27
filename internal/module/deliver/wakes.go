package deliver

import (
	"slices"

	"github.com/crewlet/crewlet/internal/module"
)

// Agent is one agent of the company as the vendor knows it.
type Agent struct {
	Handle string

	// IDs are every id its account acts and is named under, and Name is what
	// a mention of it holds. Both are empty for an agent with no account
	// there, which can still be named by its handle.
	IDs  []string
	Name string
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

	// Account is an account as Agents have it, for a vendor to whom two that differ
	// in case alone are one. Nil where case tells them apart.
	Account func(id string) string

	// ProjectLead and SpaceLead are the handle of whoever has this project, or this
	// page space, in the company, and empty where nobody does or two could be meant.
	ProjectLead, SpaceLead func(key string) string

	// HasAddress reports whether an agent has an address of its own at the vendor. Nil is
	// nobody, for a webhook that is the company's alone.
	HasAddress func(handle string) bool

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

	// Because is why it reaches this agent, in the definition's words, and
	// Waits says that somebody waits for its answer.
	Because string
	Waits   bool

	// Joins says that this event brings the agent into the conversation, so
	// that later ones reach it as a follower. Being the one an address
	// belongs to does not: every message of a channel would.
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

// Wakes is whom the event names and this delivery reaches, in the order of its
// entries, each agent once and with the first reason. The agent that acted is among
// them where an entry names it: whether its own act is news to it is for the caller,
// which knows [module.Event.TellAuthor] and records why an agent was not woken.
func (r Reading) Wakes(c Company) []Wake {
	var out []Wake
	for _, a := range r.Event.For {
		if a.Otherwise && len(out) > 0 {
			continue
		}
		for _, w := range r.named(a, c) {
			if !slices.ContainsFunc(out, func(had Wake) bool { return had.Handle == w.Handle }) {
				w.Because = a.Because
				out = append(out, w)
			}
		}
	}
	// LAST, or an entry that counts only where nobody was named would count at every
	// address but that of the one who was.
	return slices.DeleteFunc(out, func(w Wake) bool { return !r.reaches(w.Handle, c) })
}

// reaches reports whether this delivery is the one that wakes an agent the event names.
//
// THE VENDOR SENDS A COPY TO EACH ADDRESS that listens for an event. If every copy woke all
// whom the event names, an agent would be woken as often as there are others beside it. One
// that its own address is not sent, the file has read at the company's alone.
func (r Reading) reaches(handle string, c Company) bool {
	if r.Agent != "" {
		return handle == r.Agent
	}
	return r.Event.Address == module.AddressCompany || c.HasAddress == nil || !c.HasAddress(handle)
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
				add(handle, a.Waits, true)
			}
		}
	}
	switch {
	case !a.Account.IsZero():
		before := c.accounts(a.Except.Values(r.doc))
		// In the order the message names them, so the same delivery wakes in
		// the same order on every node.
		for _, id := range c.accounts(a.Account.All(r.doc)) {
			if id == "" || slices.Contains(before, id) {
				continue
			}
			for _, g := range c.Agents {
				if slices.Contains(g.IDs, id) {
					add(g.Handle, a.Waits, true)
				}
			}
		}
	case !a.Mention.IsZero():
		texts, before := folded(a.Mention.All(r.doc)), folded(a.Except.Values(r.doc))
		for _, g := range c.Agents {
			as, ok := mentionOf(a.As, g, c.Setting)
			in := func(text string) bool { return mentions(text, as) }
			if ok && slices.ContainsFunc(texts, in) && !slices.ContainsFunc(before, in) {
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
		if known(r.Agent) {
			add(r.Agent, a.Waits, false)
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
