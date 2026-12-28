package ask

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/module"
)

// Access is what an agent may do at the vendor, or does hold there. A part the
// definition has none of is left out.
type Access struct {
	Level string `json:"level,omitempty"`

	// Permissions are those it is given one by one, by the definition's key. One that
	// is not there is one it has no access to.
	Permissions map[string]module.PermissionLevel `json:"permissions,omitempty"`

	// Scope is what it is narrowed to. None is what the definition's scope calls
	// empty.
	Scope []string `json:"scope,omitempty"`

	// Grants are the permissions beside its level.
	Grants []Grant `json:"grants,omitempty"`
}

// Grant is one permission, where Scope says or, with none, wherever it can hold.
type Grant struct {
	Permission string   `json:"permission"`
	Scope      []string `json:"scope,omitempty"`
}

// Account is who an agent is at the vendor.
type Account struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`

	// Also are other ids the vendor's events name it by.
	Also []string `json:"also,omitempty"`
}

// Credential is what the program last made for an agent.
type Credential struct {
	// ID is the vendor's for it, as [ChangeAnswer.Made] said.
	ID    string    `json:"id,omitempty"`
	Since time.Time `json:"since,omitzero"`
}

// Member is an agent as a question about its account has it: what the company
// wants, and what the engine knows.
type Member struct {
	Agent

	// On and Access are what the company document says.
	On bool `json:"on"`
	Access

	// Account is the one the engine recorded, nil where it knows of none.
	Account    *Account    `json:"account,omitempty"`
	Credential *Credential `json:"credential,omitempty"`

	// Applied is what was last given to it, which tells a change somebody made at
	// the vendor from one made here.
	Applied *Access `json:"applied,omitempty"`

	// Beside is where else among the module's products the agent is, or still has an
	// account the engine keeps.
	Beside []Beside `json:"beside,omitempty"`

	// Tried is when a create went out that nobody knows the end of. The program
	// then looks for an account with the mark it puts on its own. Nothing is taken
	// for the agent's by its name alone.
	Tried time.Time `json:"tried,omitzero"`
}

// Beside is another product of the module's, or the module itself, that rests on the same
// connection as the one that is asked about, or is that.
//
// THEY MAY SHARE ONE ACCOUNT of an agent's at the vendor: the first that is turned on makes
// it and the others find it. So it is turned off only where the agent is on at none of
// them, and deleted only where there are none.
type Beside struct {
	Name string `json:"name"` // the product's, or the module's own
	On   bool   `json:"on"`
}

// The bounds of what an answer says of an account, which its record has to hold.
const (
	maxID     = 256
	maxOf     = 500 // the entries of a scope, and what may be chosen
	maxGrants = 100

	// maxOffered is how many grants may be offered. AWS writes some 1,060 policies that an
	// agent may be given (December 2026), and more with each service, so this is twice that.
	maxOffered = 2000
	maxAlso    = 8
)

// judge holds a to what the definition has.
func (a *Access) judge(d *module.Definition) error {
	switch {
	case a.Level != "" && !levelOf(d, a.Level):
		return fmt.Errorf("has the level %q, which is none of the definition's", said(a.Level, maxTitle))
	case !permitted(d, a.Permissions):
		return errors.New("has a permission that is none of the definition's, or holds one at a level it does not have")
	case len(a.Scope) > 0 && d.Reach() == nil:
		return errors.New("has a scope, and the definition has none")
	case len(a.Grants) > 0 && d.Grantable() == nil:
		return errors.New("has grants, and the definition has none")
	case len(a.Scope) > maxOf || len(a.Grants) > maxGrants:
		return fmt.Errorf("has more than %d entries in its scope, or more than %d grants", maxOf, maxGrants)
	case !names(a.Scope):
		return errors.New("has an entry in its scope that is no name")
	}
	for _, g := range a.Grants {
		if !isWord(g.Permission) || len(g.Scope) > maxOf || !names(g.Scope) {
			return errors.New("has a grant without a permission's name, or with an entry that is none")
		}
	}
	return nil
}

// levelOf reports a level the definition has, or could have where the program lists
// them.
func levelOf(d *module.Definition, level string) bool {
	if d.ListsLevels() {
		return isWord(level)
	}
	return slices.ContainsFunc(d.Levels(), func(l module.Level) bool { return l.Value == level })
}

// permitted reports permissions the definition has, each at a level it has.
func permitted(d *module.Definition, held map[string]module.PermissionLevel) bool {
	for key, level := range held {
		if p, there := d.Permission(key); !there || !p.Offers(level) {
			return false
		}
	}
	return true
}

// isWord reports an id or a name of the vendor's as the engine keeps it: one line, and
// nothing nobody sees.
func isWord(s string) bool { return s != "" && len(s) <= maxID && said(s, maxID) == s }

func names(all []string) bool {
	return !slices.ContainsFunc(all, func(s string) bool { return !isWord(s) })
}

// shareOf is most, or half of what is left until ctx ends where that is less. What a
// pass asks first must not cost it the time to change anything.
func shareOf(ctx context.Context, most time.Duration) time.Duration {
	if end, ok := ctx.Deadline(); ok {
		return min(most, max(time.Until(end)/2, time.Second))
	}
	return most
}

// member adds what a question says of every agent to m.
func (a *Asker) member(ctx context.Context, m Member) (Member, error) {
	who, err := a.agent(ctx, m.Handle)
	if err != nil {
		return Member{}, err
	}
	if who.Name == "" {
		who.Name = m.Name // it left the company
	}
	m.Agent = who
	return m, nil
}
