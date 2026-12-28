package connection

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/crewlet/crewlet/internal/atlas"
	"github.com/crewlet/crewlet/internal/check"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/redact"
)

// Checks are what a plan or a watch may look at through a connection.
type Checks struct {
	Probes check.Probes
	Prober check.Prober

	// Values are what the company named for each argument that is held to it.
	Values map[string][]string
}

// OnAtlas are the connection's own entries on the atlas, by kind and each by what the
// vendor calls it ([module.Definition.Called]).
type OnAtlas map[atlas.Kind][]string

// Checks is what the module's definition lets a plan or a watch look at, asked as the
// company by sender, or by asker where the module's program answers. asker is nil for a
// module without a program.
func (c *Connection) Checks(sender *call.Caller, asker *ask.Asker, read Lookup, on OnAtlas) Checks {
	out := Checks{Prober: &prober{of: c, sender: sender, asker: asker, read: read}, Values: map[string][]string{}}
	for _, p := range c.Module.Checks {
		declared := check.Probe{
			Integration: c.Name, Name: p.Name, Said: p.About, Permission: p.Needs,
			Credential: "the company's own credentials for " + c.Module.Title, Calls: 1,
		}
		if p.By == module.ByProgram && c.Module.Program.AsAgents {
			declared.Credential = "the agents' own accounts at " + c.Module.Title
		}
		for _, f := range p.Fields {
			declared.Fields = append(declared.Fields, f.Name)
		}
		for _, g := range p.Args {
			param := check.ProbeParam{Name: g.Name, Bound: g.Bound(), Optional: g.Optional}
			if g.Shape != nil {
				param.Pattern, param.Says = g.Shape.Pattern, g.Shape.Says
			}
			declared.Params = append(declared.Params, param)
			held := slices.Concat(c.named(read, g.Setting), on[g.Atlas])
			slices.Sort(held)
			if held = slices.Compact(held); len(held) > 0 {
				out.Values[g.Name] = held
			}
		}
		out.Probes = append(out.Probes, declared)
	}
	return out
}

// named is every value the company gave a setting. An item of a list
// that names a variable nobody set is none, and the others still count: a
// request can't be sent with a hole in its list, and here nothing is sent.
func (c *Connection) named(read Lookup, setting string) []string {
	if setting == "" {
		return nil
	}
	v, ok, err := c.Module.Value("company."+setting, func(place string) (any, bool, error) {
		if items, ok := c.answers[setting].([]any); ok && place == "company."+setting {
			var held []any
			for _, item := range items {
				if v, ok := resolved(item, read); ok {
					held = append(held, v)
				}
			}
			return held, len(held) > 0, nil
		}
		v, ok := c.stored(read, "", place)
		return v, ok, nil
	})
	if err != nil || !ok {
		return nil
	}
	items, several := v.([]any)
	if !several {
		items = []any{v}
	}
	var out []string
	for _, item := range items {
		if s, ok := item.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

// prober makes the checks a definition writes down.
type prober struct {
	of     *Connection
	sender *call.Caller
	asker  *ask.Asker
	read   Lookup

	// company is what the company's own check came to, asked once however many
	// checks rest on it.
	company struct {
		once sync.Once
		ok   bool
		err  error
	}
}

var _ check.Prober = (*prober)(nil)

func (p *prober) probe(name string) (*module.Probe, error) {
	i := slices.IndexFunc(p.of.Module.Checks, func(c module.Probe) bool { return c.Name == name })
	if i < 0 {
		return nil, fmt.Errorf("%w: %s has no check %q", check.ErrInvalid, p.of.Name, name)
	}
	return &p.of.Module.Checks[i], nil
}

// Holds asks the vendor whether what the check is made with may make it.
func (p *prober) Holds(ctx context.Context, name string) (bool, error) {
	c, err := p.probe(name)
	if err != nil {
		return false, err
	}
	switch {
	case c.HoldsBy == module.ByProgram:
		return p.asker.Holds(ctx, c)
	case c.Holds != nil:
		return p.yes(ctx, c.Holds)
	}
	p.company.once.Do(func() { p.company.ok, p.company.err = p.works(ctx) })
	return p.company.ok, p.company.err
}

// works reports whether the company's own check passes.
func (p *prober) works(ctx context.Context) (bool, error) {
	own := p.of.Module.Company.Check
	if !own.Asks() {
		return p.yes(ctx, &own.Request)
	}
	if half, err := p.of.unfinished(ctx, p.read, p.sender); err != nil || half {
		return false, err // a program can't tell half a form from one that doesn't work
	}
	answer, err := p.asker.Company(ctx, nil)
	return err == nil && answer.Refused == nil, err
}

// yes reports whether the vendor does what r asks. A credential that may not,
// or that nobody filled in yet, is a no and not a failure.
func (p *prober) yes(ctx context.Context, r *module.Request) (bool, error) {
	_, err := p.sender.Send(ctx, r, call.For{})
	if err == nil {
		return true, nil
	}
	if _, missing := errors.AsType[*module.Missing](err); missing {
		return false, nil
	}
	if no, ok := errors.AsType[*call.Error](err); ok &&
		slices.Contains([]module.Outcome{module.Refused, module.Forbidden, module.Gone}, no.Outcome) {
		return false, nil
	}
	return false, err
}

// Run makes the check once.
func (p *prober) Run(ctx context.Context, name string, target map[string]string) (check.Observation, error) {
	c, err := p.probe(name)
	if err != nil {
		return check.Observation{}, err
	}
	if c.By == module.ByProgram {
		return p.ask(ctx, c, target)
	}
	args := map[string]any{}
	for arg, v := range target {
		args[arg] = v
	}
	answer, err := p.sender.Send(ctx, &c.Request, call.For{Args: args})
	if no, ok := errors.AsType[*call.Error](err); ok && no.Outcome == module.Gone {
		return p.nothing(), nil
	}
	if err != nil {
		return check.Observation{}, err
	}
	return observed(c, target, len(c.Pending) > 0 && c.Pending.Holds(answer.Doc),
		func(f module.Kept) (string, bool) { return f.From.First(answer.Doc) }), nil
}

// ask has the module's program make the check once.
func (p *prober) ask(ctx context.Context, c *module.Probe, target map[string]string) (check.Observation, error) {
	answer, err := p.asker.Check(ctx, c, target)
	if err != nil {
		return check.Observation{}, err
	}
	if len(answer.Values) == 0 && !answer.Pending {
		return p.nothing(), nil
	}
	return observed(c, target, answer.Pending, func(f module.Kept) (string, bool) {
		v, ok := answer.Values[f.Name]
		return v, ok
	}), nil
}

// nothing is that what was asked about is not there. IT IS A READING: what a plan
// waits for may not exist yet.
func (p *prober) nothing() check.Observation {
	return check.Observation{Values: map[string]string{}, Said: p.of.Module.Title + " has nothing there."}
}

// observed is a reading of c, whose fields read has.
func observed(c *module.Probe, target map[string]string, pending bool, read func(module.Kept) (string, bool)) check.Observation {
	out := check.Observation{Values: map[string]string{}, Pending: pending}
	shown := map[string]string{}
	for _, f := range c.Fields {
		v, ok := read(f)
		if !ok || redact.Secrets(v) != v {
			continue
		}
		out.Values[f.Name] = v
		// SOMEBODY'S WORDS ARE NEVER SAID: a condition may be about them, and
		// the sentence a model reads holds a status, an id or a number alone.
		if check.Typed(v) {
			shown[f.Name] = v
		}
	}
	out.Said = c.Say(target, shown)
	return out
}
