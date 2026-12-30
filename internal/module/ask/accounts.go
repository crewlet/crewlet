package ask

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/module"
)

// accountsWithin bounds reading every agent's account.
const accountsWithin = 90 * time.Second

// AccountsQuestion asks what each of these agents has at the vendor. They are every
// agent with an account, those that left the company included, and every one that is
// to have one.
type AccountsQuestion struct {
	Question
	Agents []Member `json:"agents"`
}

// AccountsAnswer is each agent's, by its handle. One that is left out is one nobody
// read, never one without an account.
type AccountsAnswer struct {
	Agents map[string]*Seen `json:"agents"`

	// Refused is why the vendor says nothing of anybody, which is the error then.
	Refused *Refused `json:"refused,omitempty"`
}

// Seen is what the vendor has for an agent.
type Seen struct {
	// There says that it has an account, and On that this can be used.
	There bool `json:"there"`
	On    bool `json:"on,omitempty"`

	// ID, Name and Also are who it is.
	ID   string   `json:"id,omitempty"`
	Name string   `json:"name,omitempty"`
	Also []string `json:"also,omitempty"`

	// What its credential does carry. Of each permission that is the lower of what is
	// wanted and what the vendor gave.
	Access

	// Ceiling is what the vendor has its app registered with, past which only a person
	// there raises it, and nil where there is no such thing. A permission the definition
	// has not is passed over: somebody may have given it one there.
	Ceiling map[string]module.PermissionLevel `json:"ceiling,omitempty"`

	// Credential is one of [Good] and [Gone], and empty where the vendor can't tell.
	Credential string `json:"credential,omitempty"`

	// Ends is when what it signs in with stops working.
	Ends time.Time `json:"ends,omitzero"`

	// Retired are the credentials the account still has besides the one in use.
	Retired []Retired `json:"retired,omitempty"`

	// Refused is why the vendor won't say, which a person can do something about,
	// and Failed what went wrong otherwise.
	Refused *Refused `json:"refused,omitempty"`
	Failed  string   `json:"failed,omitempty" untrusted:"fence"`

	// Heard is what the run that said so heard of the vendor, of any agent, and empty where
	// it says of none that it is there.
	Heard Heard `json:"-"`
}

// Retired is one credential that is no longer in use.
type Retired struct {
	Label string    `json:"label" untrusted:"name"`
	Since time.Time `json:"since,omitzero"`
}

// What a [Seen.Credential] says.
const (
	// Good is a credential the vendor shows.
	Good = "good"

	// Gone is a vendor that shows none, whatever the engine keeps.
	Gone = "gone"
)

// Accounts has the program read what each member has at the vendor. Each of them is
// in the answer. A vendor that refuses all of it is a [*Refused].
func (a *Asker) Accounts(ctx context.Context, members []Member) (map[string]*Seen, error) {
	return a.accounts(ctx, members, ShareOf(ctx, accountsWithin))
}

// Account is [Asker.Accounts] of one member, for somebody at a form who waits for that alone:
// it has all of their time, and a pass keeps half of its own for what it changes.
func (a *Asker) Account(ctx context.Context, m Member) (*Seen, error) {
	all, err := a.accounts(ctx, []Member{m}, testWithin)
	return all[m.Handle], err
}

func (a *Asker) accounts(ctx context.Context, members []Member, within time.Duration) (map[string]*Seen, error) {
	may := allowed{records: true, within: within}
	asked, err := a.question(ctx, DoAccounts, may.within)
	if err != nil {
		return nil, err
	}
	q := AccountsQuestion{Question: asked, Agents: make([]Member, 0, len(members))}
	for _, m := range members {
		known, err := a.member(ctx, m)
		if err != nil {
			return nil, err
		}
		q.Agents, may.agents = append(q.Agents, known), append(may.agents, m.Handle)
	}
	var answer AccountsAnswer
	may.heard = new(Heard)
	if err := a.ask(ctx, DoAccounts, may, q, &answer); err != nil {
		return nil, err
	}
	if answer.Refused != nil {
		return nil, answer.Refused
	}
	out := make(map[string]*Seen, len(members))
	for _, m := range members {
		if out[m.Handle] = answer.Agents[m.Handle]; out[m.Handle] == nil {
			out[m.Handle] = &Seen{Failed: "the integration's program said nothing about its account"}
		}
		if out[m.Handle].There {
			out[m.Handle].Heard = *may.heard
		}
	}
	return out, nil
}

// judge makes what is wrong with one agent's answer that agent's alone.
func (s *AccountsAnswer) judge(d *module.Definition) error {
	if s.Refused != nil {
		return s.Refused.judge()
	}
	for handle, seen := range s.Agents {
		if seen == nil {
			continue
		}
		if err := seen.judge(d); err != nil {
			s.Agents[handle] = &Seen{Failed: "the integration's program answered with an account that " + err.Error()}
		}
	}
	return nil
}

func (s *Seen) judge(d *module.Definition) error {
	switch {
	case s.Refused != nil:
		if err := s.Refused.judge(); err != nil {
			return err
		}
		*s = Seen{Refused: s.Refused}
		return nil
	case s.Failed != "":
		*s = Seen{Failed: said(s.Failed, maxSaid)}
		return nil
	case !s.There:
		*s = Seen{}
		return nil
	case !isWord(s.ID):
		return errors.New("has no id")
	case len(s.Also) > maxAlso || !names(s.Also):
		return fmt.Errorf("has more than %d other ids, or one that is none", maxAlso)
	case s.Credential != "" && s.Credential != Good && s.Credential != Gone:
		return fmt.Errorf("says its credential is %q, which is neither %s nor %s", said(s.Credential, maxTitle), Good, Gone)
	case len(s.Retired) > maxFound:
		return fmt.Errorf("has more than %d credentials it no longer uses", maxFound)
	}
	s.Name = said(s.Name, maxFact)
	for key, level := range s.Ceiling {
		if _, there := d.Permission(key); !there {
			delete(s.Ceiling, key)
		} else if !level.Valid() {
			return fmt.Errorf("is registered with %q at %q, which is no level", key, said(string(level), maxTitle))
		}
	}
	for i := range s.Retired {
		if s.Retired[i].Label = said(s.Retired[i].Label, maxFact); s.Retired[i].Label == "" {
			return errors.New("has a credential it no longer uses without a label")
		}
	}
	return s.Access.judge(d)
}
