package ask

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/module"
)

// checkWithin bounds a check, which a watch makes again and again and a person's plan
// waits for.
const checkWithin = time.Minute

// CheckQuestion asks for one reading of one of the definition's checks.
type CheckQuestion struct {
	Question
	Check string `json:"check"`

	// Args are held to the definition's list already, and those that are bound to
	// what the company has.
	Args map[string]string `json:"args"`

	// Agents are those to look as, for a program that does ([module.Program.AsAgents]).
	Agents []Agent `json:"agents,omitempty"`
}

// CheckAnswer is one reading.
type CheckAnswer struct {
	// Values are the definition's fields that have one, by name. None at all says
	// that there is nothing there.
	Values map[string]string `json:"values" untrusted:"name"`

	// Pending says that what was read is not settled yet.
	Pending bool `json:"pending,omitempty"`

	// Refused is why nothing was read.
	Refused *Refused `json:"refused,omitempty"`

	of *module.Probe
}

// Check has the program make check c with args.
func (a *Asker) Check(ctx context.Context, c *module.Probe, args map[string]string) (*CheckAnswer, error) {
	asked, err := a.question(ctx, DoCheck, checkWithin)
	if err != nil {
		return nil, err
	}
	may, as, _, err := a.looks(ctx, checkWithin)
	if err != nil {
		return nil, err
	}
	if args == nil {
		args = map[string]string{}
	}
	answer := &CheckAnswer{of: c}
	if err := a.ask(ctx, DoCheck, may, CheckQuestion{Question: asked, Check: c.Name, Args: args, Agents: as}, answer); err != nil {
		return nil, err
	}
	if answer.Refused != nil {
		return nil, answer.Refused
	}
	return answer, nil
}

func (c *CheckAnswer) judge(*module.Definition) error {
	if c.Refused != nil {
		return c.Refused.judge()
	}
	for _, name := range slices.Sorted(maps.Keys(c.Values)) {
		if !slices.ContainsFunc(c.of.Fields, func(f module.Kept) bool { return f.Name == name }) {
			return fmt.Errorf("reads %q, which is no field of %s", Said(name), c.of.Name)
		}
		// A VALUE IS NEVER CUT: a condition would be held to half of it.
		if v := c.Values[name]; v == "" || said(v, maxFact) != v {
			return fmt.Errorf("has no value of one line and %d characters under %q", maxFact, name)
		}
	}
	return nil
}

// HoldsQuestion asks whether the company's credential may make a check, or any of the
// agents' where the program looks as them.
type HoldsQuestion struct {
	Question
	Check  string  `json:"check"`
	Agents []Agent `json:"agents,omitempty"`
}

// HoldsAnswer is that it may. A refusal is a no.
type HoldsAnswer struct {
	Holds   bool     `json:"holds"`
	Refused *Refused `json:"refused,omitempty"`
}

// Holds has the program say whether what it looks with may make check c. NOBODY TO LOOK AS
// is a no.
func (a *Asker) Holds(ctx context.Context, c *module.Probe) (bool, error) {
	asked, err := a.question(ctx, DoHolds, checkWithin)
	if err != nil {
		return false, err
	}
	may, as, _, err := a.looks(ctx, checkWithin)
	if errors.Is(err, ErrNobody) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	answer := &HoldsAnswer{}
	if err := a.ask(ctx, DoHolds, may, HoldsQuestion{Question: asked, Check: c.Name, Agents: as}, answer); err != nil {
		return false, err
	}
	return answer.Holds && answer.Refused == nil, nil
}

func (h *HoldsAnswer) judge(*module.Definition) error {
	if h.Refused != nil {
		return h.Refused.judge()
	}
	return nil
}
