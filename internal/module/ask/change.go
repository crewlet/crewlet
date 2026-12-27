package ask

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/module"
)

const (
	// changeWithin bounds one step.
	changeWithin = time.Minute

	// maxSettles is the longest a vendor may be said to take to apply a change.
	maxSettles = time.Hour
)

// ChangeQuestion has one step of a change made to an agent's account.
type ChangeQuestion struct {
	Question
	Addresses

	// Change is one of [module.Changes], and Step which of its sentences this is,
	// from 0.
	Change string `json:"change"`
	Step   int    `json:"step"`
	Steps  int    `json:"steps"`

	// Agent is as the engine knows it by this step, but with the credential that it had
	// before the change: a later step may have to delete that one.
	Agent Member `json:"agent"`

	// Have is what the last look found, nil where there was no account.
	Have *Seen `json:"have,omitempty"`

	// Before is what the change's earlier steps answered.
	Before []Before `json:"before,omitempty"`
}

// Before is what a step before this one said it did.
type Before struct {
	// ID, Name and Also are the account it made.
	ID   string   `json:"id,omitempty"`
	Name string   `json:"name,omitempty"`
	Also []string `json:"also,omitempty"`

	// Off says that the account can't be used any more, and Gone that it is deleted.
	Off  bool `json:"off,omitempty"`
	Gone bool `json:"gone,omitempty"`

	// Made is the vendor's id for the credential it made, which deletes it later. From
	// then on a request as the agent is signed with that one.
	Made string `json:"made,omitempty"`
}

// ChangeAnswer is what came of the step. An empty one says that it is done.
//
// A CREDENTIAL IS NEVER IN IT. The request that makes one says so, and it is sealed
// before the program reads the vendor's answer.
type ChangeAnswer struct {
	Before

	// Did is what was done, where the step's own sentence does not say it.
	Did string `json:"did,omitempty" untrusted:"fence"`

	// Settles is how long the vendor takes until the change holds, such as "2m".
	Settles string `json:"settles,omitempty"`

	// Dead are the kept values that no longer work, by the definition's names.
	Dead []string `json:"dead,omitempty"`

	// Waits is what a person has to do first.
	Waits *Waits `json:"waits,omitempty"`

	// Refused is why the vendor won't. What was made before it did stands beside it.
	Refused *Refused `json:"refused,omitempty"`

	settles time.Duration
}

// Waits is one thing a person does at the vendor, and where: at an address, or on a trip of
// the definition's, whose button stands beside it.
type Waits struct {
	For  string `json:"for" untrusted:"fence"`
	URL  string `json:"url,omitempty" untrusted:"name"`
	Trip string `json:"trip,omitempty"`
}

// SettlesIn is [ChangeAnswer.Settles].
func (c *ChangeAnswer) SettlesIn() time.Duration { return c.settles }

// Change has the program take the step q says. keep seals what it makes.
func (a *Asker) Change(ctx context.Context, q ChangeQuestion, keep Keeper) (*ChangeAnswer, error) {
	asked, err := a.question(ctx, DoChange, changeWithin)
	if err != nil {
		return nil, err
	}
	q.Question = asked
	if q.Agent, err = a.member(ctx, q.Agent); err != nil {
		return nil, err
	}
	q.Addresses = a.addresses(q.Agent.Handle)
	may := allowed{agents: []string{q.Agent.Handle}, writes: true, records: true, keep: keep, within: changeWithin}
	answer := &ChangeAnswer{}
	if err := a.ask(ctx, DoChange, may, q, answer); err != nil {
		return nil, err
	}
	return answer, nil
}

func (c *ChangeAnswer) judge(d *module.Definition) error {
	switch {
	case c.ID != "" && !isWord(c.ID), len(c.Also) > maxAlso || !names(c.Also), c.Made != "" && !isWord(c.Made):
		return errors.New("has an id that is none")
	case c.Waits != nil && c.Refused != nil:
		return errors.New("waits for a person and is refused at once")
	}
	c.Name, c.Did = said(c.Name, maxFact), said(c.Did, maxSaid)
	for _, name := range c.Dead {
		if _, kept := d.Find("agent." + name); kept == nil || kept.Name != name || kept.By != module.ByProgram {
			return fmt.Errorf("says that %q is dead, which is no value of an agent's the program brings", said(name, maxTitle))
		}
	}
	if c.Settles != "" {
		settles, err := time.ParseDuration(c.Settles)
		if err != nil || settles < 0 || settles > maxSettles {
			return fmt.Errorf("settles in %q, which is no length of time up to %s", said(c.Settles, maxTitle), maxSettles)
		}
		c.settles = settles
	}
	if c.Waits != nil {
		if err := c.Waits.judge(d); err != nil {
			return err
		}
	}
	if c.Refused != nil {
		return c.Refused.judge()
	}
	return nil
}

func (w *Waits) judge(d *module.Definition) error {
	_, known := d.Trip(w.Trip)
	switch {
	case w.Trip != "" && !known:
		return fmt.Errorf("waits for the trip %q, which the definition has not", said(w.Trip, maxTitle))
	case w.Trip != "" && w.URL != "":
		return errors.New("waits for a trip, and sends the person to an address of its own as well")
	}
	if w.For, w.URL = said(w.For, maxSaid), link(w.URL); w.For == "" {
		return errors.New("waits for a person and does not say what for")
	}
	return nil
}
