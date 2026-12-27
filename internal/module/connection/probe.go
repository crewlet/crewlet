package connection

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/setup"
)

// Asks makes what asks the program of c's module, which finds a value in stored and
// has its requests sent by sender.
type Asks func(c *Connection, sender *call.Caller, stored Stored) (*ask.Asker, error)

// Stored is what stands in a place, as [call.Options] and [ask.Options] take it.
type Stored = func(ctx context.Context, agent, place string) (any, bool, error)

// Probe tests what stands in agent's form, or in the company's where none is
// named, stored or not, by making the module's check with it. asks is for one
// that its program makes.
func (c *Connection) Probe(agent string, read Lookup, asks Asks) setup.Probe {
	party, half := c.party(agent)
	return func(ctx context.Context, check setup.Check) (setup.Verdict, error) {
		if !slices.ContainsFunc(tested(c.checked(agent)), func(s *module.Setting) bool { return s.Name == check.Field }) {
			return setup.Verdict{}, setup.NotCheckable(c.Name, check.Field)
		}
		typedIn := func(_ context.Context, agent, place string) (any, bool, error) {
			setting, _ := c.Module.Find(place)
			if setting == nil || !strings.HasPrefix(place, half) {
				v, ok := c.stored(read, agent, place)
				return v, ok, nil
			}
			v := check.Value(setting.Name)
			if v == "" || setting.Kind == module.SettingSecret {
				return v, v != "", nil
			}
			answer, ok := resolved(typed(setting, v), read)
			return answer, ok, nil
		}
		sender, err := call.New(call.Options{Definition: c.Module, Connection: c.Name, Stored: typedIn})
		if err != nil {
			return setup.Verdict{}, err
		}
		if party.Check.Asks() {
			asker, fault := asks(c, sender, typedIn)
			if fault != nil {
				return setup.Verdict{}, fault
			}
			if agent != "" {
				return c.triedAs(asker.Accounts(ctx, []ask.Member{{Agent: ask.Agent{Handle: agent}, On: true}}))
			}
			return c.tried(asker.Company(ctx, nil))
		}
		answer, err := sender.Send(ctx, &party.Check.Request, call.For{Agent: agent})
		if err != nil {
			return c.verdict(half, err)
		}
		var facts []setup.Detail
		if of := party.Check.Account; of != nil && !of.Name.IsZero() {
			who, _ := of.Name.First(answer.Doc)
			facts = append(facts, setup.Fact{Label: "Signs in as", Value: who})
		}
		if ends, ok := expiry(party.Check, answer, time.Now()); ok {
			facts = append(facts, setup.Expiry(ends, time.Now())...)
		}
		return setup.Works("Works. "+c.Module.Title+" accepts it.", facts...), nil
	}
}

// verdict is what a check that was not answered with a yes says to the person
// who asked for it on the form of half.
func (c *Connection) verdict(half string, err error) (setup.Verdict, error) {
	app := c.Module.Title
	if missing, ok := errors.AsType[*module.Missing](err); ok {
		setting, keep := c.Module.Find(missing.Place)
		switch {
		case !strings.HasPrefix(missing.Place, half):
			return setup.Verdict{}, setup.Unusable("Finish the company's own setup of " + app + " first.")
		case setting != nil:
			return setup.Verdict{}, setup.Unusable("Fill in " + setting.Label + " first.")
		case keep != nil && keep.Make != "":
			return setup.Unchecked("Crewlet makes a part of this when you save, and tests it then."), nil
		}
		return setup.Verdict{}, err
	}
	no, ok := errors.AsType[*call.Error](err)
	if !ok {
		return setup.Verdict{}, err
	}
	said := setup.SaidBy(app, no.Says)
	if no.Status == 0 && (no.Outcome == module.Down || no.Outcome == module.Wrong) {
		return setup.Judge(setup.Failure{App: app, Err: &url.Error{Op: no.Method, URL: no.Address, Err: no.Err}}, ""), nil
	}
	switch no.Outcome {
	case module.Refused:
		return setup.Refused(app+" refused it.", said), nil
	case module.Forbidden:
		return setup.Refused(app+" knows it, and it may not do what Crewlet needs.", said), nil
	case module.Gone, module.Wrong:
		return setup.Refused(app+" does not know what this asks for.", said,
			setup.Warning{Action: "Check the other answers, then test again."}), nil
	case module.Busy:
		return setup.Unreachable(app+" asks to wait, so it could not say whether this works.", said), nil
	default:
		return setup.Unreachable(app+" could not answer, so it could not say whether this works.", said), nil
	}
}

// expiry is when the credentials a check was made with end, where its answer
// says so.
func expiry(check *module.Check, answer *call.Answer, now time.Time) (time.Time, bool) {
	if check.Expires.IsZero() {
		return time.Time{}, false
	}
	said, _ := check.Expires.First(answer.Doc)
	if strings.TrimSpace(said) == "" {
		return time.Time{}, false
	}
	return module.Ends(said, now)
}
