package ask

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/module"
)

// optionsWithin bounds reading what may be chosen, which somebody waits for with a
// form open.
const optionsWithin = time.Minute

// OptionsQuestion asks what an agent can be given.
type OptionsQuestion struct {
	Question

	// Agents are those to look as, for a program that does ([module.Program.AsAgents]).
	Agents []Agent `json:"agents,omitempty"`
}

// OptionsAnswer is what an agent can be given now.
type OptionsAnswer struct {
	// Own is why no agent can get an account of its own now, where the company may choose
	// ([module.Definition.CompanyOr]), and nil where one can.
	Own *Closed `json:"own,omitempty"`

	// Levels are the ones that can't be given, where the file has the levels, and
	// all of them, least first, where the program lists them.
	Levels []LevelOffer `json:"levels,omitempty"`

	// Permissions are the ones that can't be given, of those the file has.
	Permissions []PermissionOffer `json:"permissions,omitempty"`

	Scope *ScopeOffer `json:"scope,omitempty"`

	// Grants is every permission there is to give beside a level, and GrantScope
	// what one may name. None is what the scope has.
	Grants     []GrantOffer `json:"grants,omitempty"`
	GrantScope []string     `json:"grant_scope,omitempty"`

	// Spend is the accounts whose spending the company may limit, where the file has spend.
	Spend []SpendAccount `json:"spend,omitempty"`

	// Where is the page a person acts on at the vendor, and VendorAccount what the
	// company is called there.
	Where         string `json:"where,omitempty" untrusted:"name"`
	VendorAccount string `json:"vendor_account,omitempty" untrusted:"name"`

	// Refused is why the vendor won't say, which is the error then.
	Refused *Refused `json:"refused,omitempty"`
}

// LevelOffer is one level.
type LevelOffer struct {
	Value string `json:"value"`

	// Label, Note and Administers are for a level the program lists.
	Label       string `json:"label,omitempty" untrusted:"name"`
	Note        string `json:"note,omitempty" untrusted:"fence"`
	Administers bool   `json:"administers,omitempty"`

	Closed *Closed `json:"closed,omitempty"`
}

// PermissionOffer is one permission that can't be given.
type PermissionOffer struct {
	Value  string  `json:"value"`
	Closed *Closed `json:"closed"`
}

// Closed is why something can't be given yet, and what opens it.
type Closed struct {
	Why string `json:"why" untrusted:"fence"`
	Fix string `json:"fix,omitempty" untrusted:"fence"`
	URL string `json:"url,omitempty" untrusted:"name"`
}

// ScopeOffer is what an agent can be narrowed to.
type ScopeOffer struct {
	Entries []Entry `json:"entries,omitempty"`

	// Open says that others may be named as well.
	Open bool `json:"open,omitempty"`

	// WhyNot is why they could not be listed.
	WhyNot string `json:"why_not,omitempty" untrusted:"fence"`
}

// Entry is one of them.
type Entry struct {
	Value  string `json:"value"`
	Label  string `json:"label,omitempty" untrusted:"name"`
	Detail string `json:"detail,omitempty" untrusted:"name"`
	Group  string `json:"group,omitempty" untrusted:"name"`
}

// GrantOffer is one permission.
type GrantOffer struct {
	Value string `json:"value"`
	Label string `json:"label,omitempty" untrusted:"name"`
	Group string `json:"group,omitempty" untrusted:"name"`

	// Account says that it holds for the whole connection and takes no entry.
	Account bool `json:"account,omitempty"`

	// Reads says that it changes nothing. One that does not say so is taken for one
	// that does.
	Reads bool `json:"reads,omitempty"`

	// InLevel is the least level that has it already.
	InLevel string  `json:"in_level,omitempty"`
	Closed  *Closed `json:"closed,omitempty"`
	Note    string  `json:"note,omitempty" untrusted:"fence"`

	// AtMostHours is the longest it may be given for, and 0 for as long as is wanted.
	AtMostHours int `json:"at_most_hours,omitempty"`
}

// Offer has the program say what an agent can be given now. A vendor that won't say is
// a [*Refused], and [ErrNobody] or [ErrUnread] is that there is nobody to look as, now or yet.
//
// WHERE ONE AGENT'S ACCOUNT COULD NOT BE READ, the scope may have more than is listed.
func (a *Asker) Offer(ctx context.Context) (*OptionsAnswer, error) {
	may, as, all, err := a.looks(ctx, ShareOf(ctx, optionsWithin))
	if err != nil {
		return nil, err
	}
	question, err := a.question(ctx, DoOptions, may.within)
	if err != nil {
		return nil, err
	}
	asked := OptionsQuestion{Question: question, Agents: as}
	answer := &OptionsAnswer{}
	if err := a.ask(ctx, DoOptions, may, asked, answer); err != nil {
		return nil, err
	}
	if answer.Refused != nil {
		return nil, answer.Refused
	}
	if answer.Scope != nil && !all {
		answer.Scope.Open = true
	}
	return answer, nil
}

func (o *OptionsAnswer) judge(d *module.Definition) error {
	if o.Refused != nil {
		return o.Refused.judge()
	}
	switch {
	case len(o.Levels) > maxOf || len(o.GrantScope) > maxOf || !names(o.GrantScope):
		return fmt.Errorf("has more than %d of something, or an entry for a grant that is no name", maxOf)
	case len(o.Grants) > maxOffered:
		return fmt.Errorf("offers more than %d grants", maxOffered)
	}
	if o.Own != nil && d.CompanyOr() == "" {
		return errors.New("says that no agent can have its own account now, and the definition leaves no choice of that")
	}
	if err := o.Own.judge(); err != nil {
		return err
	}
	if err := o.judgeLevels(d); err != nil {
		return err
	}
	if err := o.judgePermissions(d); err != nil {
		return err
	}
	if o.Scope != nil {
		if d.Reach() == nil {
			return errors.New("has a scope, and the definition has none")
		}
		if err := o.Scope.judge(); err != nil {
			return err
		}
	}
	if err := o.judgeSpend(d); err != nil {
		return err
	}
	if len(o.Grants) > 0 && d.Grantable() == nil {
		return errors.New("has grants, and the definition has none")
	}
	given := map[string]bool{}
	for i := range o.Grants {
		g := &o.Grants[i]
		switch {
		case !isWord(g.Value) || given[g.Value]:
			return fmt.Errorf("has a grant called %q, which is no name or there twice", said(g.Value, maxTitle))
		case g.AtMostHours < 0:
			return fmt.Errorf("gives %q for less than no time", g.Value)
		case g.InLevel != "" && !o.has(d, g.InLevel):
			return fmt.Errorf("has %q in the level %q, which there is not", g.Value, said(g.InLevel, maxTitle))
		}
		given[g.Value] = true
		g.Label, g.Group, g.Note = said(g.Label, maxFact), said(g.Group, maxTitle), said(g.Note, maxSaid)
		if err := g.Closed.judge(); err != nil {
			return err
		}
	}
	o.Where, o.VendorAccount = link(o.Where), said(o.VendorAccount, maxFact)
	return nil
}

func (o *OptionsAnswer) judgeLevels(d *module.Definition) error {
	seen := map[string]bool{}
	for i := range o.Levels {
		l := &o.Levels[i]
		if !levelOf(d, l.Value) || seen[l.Value] {
			return fmt.Errorf("has the level %q, which is none of the definition's or there twice", said(l.Value, maxTitle))
		}
		seen[l.Value] = true
		if l.Label, l.Note = said(l.Label, maxFact), said(l.Note, maxSaid); l.Label == "" {
			l.Label = l.Value
		}
		if err := l.Closed.judge(); err != nil {
			return err
		}
	}
	return nil
}

func (o *OptionsAnswer) judgePermissions(d *module.Definition) error {
	seen := map[string]bool{}
	for _, p := range o.Permissions {
		if _, there := d.Permission(p.Value); !there || seen[p.Value] {
			return fmt.Errorf("has the permission %q, which is none of the definition's or there twice", said(p.Value, maxTitle))
		}
		seen[p.Value] = true
		if p.Closed == nil {
			return fmt.Errorf("lists the permission %q and does not say why it can't be given", p.Value)
		}
		if err := p.Closed.judge(); err != nil {
			return err
		}
	}
	return nil
}

// has reports a level there is.
func (o *OptionsAnswer) has(d *module.Definition, level string) bool {
	if !d.ListsLevels() {
		return levelOf(d, level)
	}
	for _, l := range o.Levels {
		if l.Value == level {
			return true
		}
	}
	return false
}

func (s *ScopeOffer) judge() error {
	if len(s.Entries) > maxOf {
		// NEVER CUT: an entry that is not listed is one an agent may not have.
		return fmt.Errorf("lists more than %d entries: say open, and list the likeliest", maxOf)
	}
	seen := map[string]bool{}
	for i := range s.Entries {
		e := &s.Entries[i]
		if !isWord(e.Value) || seen[e.Value] {
			return fmt.Errorf("lists %q, which is no name or there twice", said(e.Value, maxTitle))
		}
		seen[e.Value] = true
		e.Label, e.Detail, e.Group = said(e.Label, maxFact), said(e.Detail, maxFact), said(e.Group, maxTitle)
	}
	s.WhyNot = said(s.WhyNot, maxSaid)
	return nil
}

func (c *Closed) judge() error {
	if c == nil {
		return nil
	}
	if c.Why, c.Fix, c.URL = said(c.Why, maxSaid), said(c.Fix, maxSaid), link(c.URL); c.Why == "" {
		return errors.New("closes something and does not say why")
	}
	return nil
}
