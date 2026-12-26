package connection

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/setup"
)

// Probe tests what stands in the form, stored or not, by making the module's
// check with it.
func (c *Connection) Probe(read Lookup) setup.Probe {
	return func(ctx context.Context, check setup.Check) (setup.Verdict, error) {
		if !slices.ContainsFunc(tested(c.checked()), func(s *module.Setting) bool { return s.Name == check.Field }) {
			return setup.Verdict{}, setup.NotCheckable(c.Name, check.Field)
		}
		sender, err := call.New(call.Options{
			Definition: c.Module, Connection: c.Name,
			Stored: func(_ context.Context, agent, place string) (any, bool, error) {
				setting, _ := c.Module.Find(place)
				if setting == nil {
					v, ok := c.stored(read, agent, place)
					return v, ok, nil
				}
				v := check.Value(setting.Name)
				if v == "" || setting.Kind == module.SettingSecret {
					return v, v != "", nil
				}
				answer, ok := resolved(typed(setting, v), read)
				return answer, ok, nil
			},
		})
		if err != nil {
			return setup.Verdict{}, err
		}
		answer, err := sender.Send(ctx, &c.Module.Company.Check.Request, call.For{})
		if err != nil {
			return c.verdict(err)
		}
		var facts []setup.Detail
		if ends, ok := expiry(c.Module.Company.Check, answer, time.Now()); ok {
			facts = setup.Expiry(ends, time.Now())
		}
		return setup.Works("Works. "+c.Module.Title+" accepts it.", facts...), nil
	}
}

// verdict is what a check that was not answered with a yes says to the person
// who asked for it.
func (c *Connection) verdict(err error) (setup.Verdict, error) {
	app := c.Module.Title
	if missing, ok := errors.AsType[*module.Missing](err); ok {
		setting, keep := c.Module.Find(missing.Place)
		switch {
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
