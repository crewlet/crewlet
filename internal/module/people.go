package module

import (
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/vendortext"
)

// People is how the vendor knows a person: the `people` of a definition. Each of
// the company's people can be asked once a connection for their account there, and
// the engine keeps it with their seat. From then on it knows who acted and who
// wrote in an event, where [Event.By] and [Event.Writer] hold that same account,
// and agents know how to name them. A product that says nothing of it goes by its
// module's: one account of a person's is for both ([Definition.KnowsPeople]).
type People struct {
	// Label is what the vendor calls such an account, as a form asks for it, and
	// Hint how a person finds their own.
	Label string
	Hint  vendortext.Text

	// Shape is what an account looks like, whatever its case where IgnoreCase.
	Shape *Shape

	// IgnoreCase says that accounts which differ in case alone are one, an agent's
	// among them.
	IgnoreCase bool

	// Mention is how an agent names a person in what it writes there, its place the
	// account: `<@{id}>`. Zero where the vendor has no way to.
	Mention Template
}

// personPlace is the one place of a [People.Mention].
const personPlace = "id"

// KnowsPeople is how d's vendor knows a person: as d says or, for a product that says
// nothing of it, as its module does. Nil where neither says.
func (d *Definition) KnowsPeople() *People {
	if d.People == nil && d.Base != nil {
		return d.Base.People
	}
	return d.People
}

// MentionAround is the text around each place of the mention, so that joined by a
// person's account it names them. Nil where there is no mention.
func (p *People) MentionAround() []string {
	if p.Mention.IsZero() {
		return nil
	}
	out := []string{""}
	for _, part := range p.Mention.parts {
		if part.place != "" {
			out = append(out, "")
			continue
		}
		out[len(out)-1] += part.words
	}
	return out
}

func (a at) people() *People {
	var p People
	var shape *at
	a.r.people = a
	a.object(keys{
		"label":       func(v at) { p.Label = v.phrase(maxLabel) },
		"hint":        func(v at) { p.Hint = v.words(maxHint, noHalf) },
		"shape":       func(v at) { shape = &v },
		"ignore_case": func(v at) { p.IgnoreCase = v.flag() },
		"mention":     func(v at) { p.Mention = v.personMention() },
	}, "label")
	// AFTER THE FLAG, wherever the file has that: a login typed with a capital is
	// the same account, and a pattern in small letters must not refuse it.
	if shape != nil {
		p.Shape = shape.shapeIn(map[bool]string{true: "(?i)"}[p.IgnoreCase])
	}
	return &p
}

// personMention reads how a person is named: a line that holds their account.
func (a at) personMention() Template {
	t := a.template(maxLabel, spot{own: []string{personPlace}})
	switch {
	case t.IsZero():
	case strings.ContainsFunc(t.String(), Unseen):
		a.fail("holds a character nobody can see")
	case !slices.Contains(t.Places(), personPlace):
		a.fail("names nobody: it needs {%s}, where the person's account goes", personPlace)
	}
	return t
}

// settlePeople refuses accounts that nothing would use, since every person of the
// company is asked for theirs. A module's are used by each product that goes by them.
func (r *reader) settlePeople(d *Definition) {
	if d.People == nil || !d.People.Mention.IsZero() || r.peopleToo || r.namesPeople(d) {
		return
	}
	r.people.fail("asks each person for an account, and nothing uses it: no event names one, and there is no mention")
}

// namesPeople reports whether an event of d's says who acted or who wrote.
func (r *reader) namesPeople(d *Definition) bool {
	return len(r.accounts) > 0 ||
		d.Webhook != nil && slices.ContainsFunc(d.Webhook.Events, func(e Event) bool { return !e.Writer.IsZero() })
}
