package connection

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/setup"
)

// Means is what a look at values that nobody saved yet is made with, beside them.
type Means struct {
	// Asker makes what asks the program of c's module, which finds a value in stored and
	// has its requests sent by sender.
	Asker func(c *Connection, sender *call.Caller, stored Stored) (*ask.Asker, error)

	SignedIn SignedIn
}

// SignedIn is how the company's sign-in stands at the connection of that name, as it was
// saved ([call.Options.SignIn]).
type SignedIn = func(ctx context.Context, connection string) (*call.SignIn, error)

// Stored is what stands in a place, as [call.Options] and [ask.Options] take it.
type Stored = func(ctx context.Context, agent, place string) (any, bool, error)

// Probe tests what stands in agent's form, or in the company's where none is
// named, stored or not, by making the module's check with it.
func (c *Connection) Probe(agent string, read Lookup, by Means) setup.Probe {
	return func(ctx context.Context, check setup.Check) (setup.Verdict, error) {
		if !slices.ContainsFunc(c.tested(agent, c.checked(agent)), func(t trial) bool { return t.on.Name == check.Field }) {
			return setup.Verdict{}, setup.NotCheckable(c.Name, check.Field)
		}
		return c.try(ctx, agent, check.Value, read, by)
	}
}

// Vet is what the vendor makes of what a person pasted for agent to sign in with,
// asked before any of it is kept, and the setting it is about. value is each setting's,
// pasted or stored.
//
// WHAT IS REFUSED IS NOT KEPT, since what is kept goes into the agent's box, whatever
// the next sync finds out about it. It is "" where there is nothing to ask: nothing
// pasted signs the agent in, or it still lacks a part, and has nothing of the
// connection's in its box until that is there. Nor is anything asked that a value which
// works once would be used up for: that is for the sync, which keeps the next one.
func (c *Connection) Vet(
	ctx context.Context, agent string, pasted map[string]string, value func(string) string, read Lookup, by Means,
) (string, setup.Verdict, error) {
	of := vendor{c}
	field := ""
	for _, s := range of.provedBy() {
		if pasted[s.Name] != "" {
			field = s.Name
		}
	}
	if field == "" || len(of.forAgents().Unanswered(c.typedIn(value, read))) > 0 || c.Module.UsesUp(of.forAgents().Check) {
		return "", setup.Verdict{}, nil
	}
	verdict, err := c.try(ctx, agent, value, read, by)
	return field, verdict, err
}

// typedIn is an agent's answers as value has them.
func (c *Connection) typedIn(value func(string) string, read Lookup) map[string]any {
	out := map[string]any{}
	settings := vendor{c}.forAgents().Settings
	for i := range settings {
		s := &settings[i]
		v := value(s.Name)
		switch {
		case v == "":
		case s.Kind == module.SettingSecret:
			out[s.Name] = v
		default:
			if answer, ok := resolved(typed(s, v), read); ok {
				out[s.Name] = answer
			}
		}
	}
	return out
}

// signsInAs is who signs in with what value has for agent already, "" for nobody: another
// agent, or the company itself. A key they only share a part of, such as an account's
// beside a user's own, is no one's alone.
func (c *Connection) signsInAs(agent string, value func(string) string, read Lookup) string {
	mine := map[string]string{}
	for _, s := range (vendor{c}).provedBy() {
		if v := value(s.Name); v != "" {
			mine[s.Name] = v
		}
	}
	if len(mine) == 0 {
		return ""
	}
	company := map[string]bool{}
	for at := c; at != nil; at = at.Base {
		for _, s := range at.Module.Company.Settings {
			if v, ok := at.stored(read, "", "company."+s.Name); ok && s.Kind == module.SettingSecret {
				text, _ := v.(string)
				company[text] = true
			}
		}
	}
	companys := true
	for _, v := range mine {
		companys = companys && company[v]
	}
	if companys {
		return "the company's own setup"
	}
	agents := c.agents()
	for _, other := range slices.Sorted(maps.Keys(agents)) {
		same := other != agent
		for name, v := range mine {
			theirs, _ := c.stored(read, other, "agent."+name)
			same = same && theirs == v
		}
		if same {
			return agents[other].name
		}
	}
	return ""
}

// typedOver is what stands in each place, with half's settings as value has them.
func (c *Connection) typedOver(half string, value func(string) string, read Lookup) Stored {
	return func(_ context.Context, agent, place string) (any, bool, error) {
		setting, _ := c.Module.Find(place)
		if setting == nil || !strings.HasPrefix(place, half) {
			v, ok := c.stored(read, agent, place)
			return v, ok, nil
		}
		v := value(setting.Name)
		if of, _ := setting.OfUnits(c.unitsName); v == "" && of != nil {
			return of, true, nil
		}
		if v == "" || setting.Kind == module.SettingSecret {
			return v, v != "", nil
		}
		answer, ok := resolved(typed(setting, v), read)
		return answer, ok, nil
	}
}

// readyWait is how long somebody at a form hears nothing while this node compiles the
// program that answers them, which takes two to five seconds and once on each node. After
// that the form says what it waits for, and asks again (a [host.RunError] for [host.NotReady]).
// The check has the rest of its ten seconds.
const readyWait = 2 * time.Second

// ready waits until asker's program can be asked, for a person who waits too. A program that
// never can be is for the question itself, which meets the same and has the words for it.
func ready(ctx context.Context, asker *ask.Asker) error {
	ctx, cancel := context.WithTimeout(ctx, readyWait)
	defer cancel()
	if err := asker.Ready(ctx); host.Unready(err) {
		return err
	}
	return nil
}

// try makes the check of agent's form, or of the company's, with what value has.
//
// THE COMPANY'S FORM IS NEVER TRIED WITH WHO SIGNED IN THERE. What is typed may name another
// app or address by now, and what the vendor gave the company is not sent to that.
func (c *Connection) try(ctx context.Context, agent string, value func(string) string, read Lookup, by Means) (setup.Verdict, error) {
	party, half := c.party(agent)
	if agent != "" {
		if who := c.signsInAs(agent, value, read); who != "" {
			return setup.Refused("This is what "+who+" signs in to "+c.Module.Title+" with.",
				setup.Warning{Action: "Paste what an account of its own signs in with."}), nil
		}
	}
	typedIn := c.typedOver(half, value, read)
	signedIn := by.SignedIn
	if agent == "" && signedIn != nil {
		signedIn = func(ctx context.Context, connection string) (*call.SignIn, error) {
			if connection == c.Name {
				return nil, nil
			}
			return by.SignedIn(ctx, connection)
		}
	}
	sender, err := c.caller(read, typedIn, signedIn)
	if err != nil {
		return setup.Verdict{}, err
	}
	who := c.agents()[agent]
	if party.Check.Asks() {
		asker, fault := by.Asker(c, sender, typedIn)
		if fault == nil {
			fault = ready(ctx, asker)
		}
		if fault != nil {
			return setup.Verdict{}, fault
		}
		if agent != "" {
			seen, no := asker.Account(ctx, ask.Member{Agent: ask.Agent{Handle: agent}, On: true, Access: accessOf(who.want)})
			return c.triedAs(agent, seen, no, value, read)
		}
		return c.tried(asker.Company(ctx, nil))
	}
	answer, err := sender.Send(ctx, &party.Check.Request, call.For{Agent: agent})
	if err != nil {
		return c.verdict(half, err)
	}
	if !party.Check.Level.IsZero() {
		held, _ := c.Module.Agent.Access.Held(party.Check.Level.Values(answer.Doc))
		if no, other := c.other(seataccess.Desired{Level: held.Value}, who.want); other {
			return no, nil
		}
	}
	var facts []setup.Detail
	if of := party.Check.Account; of != nil && !of.Name.IsZero() {
		name, _ := of.Name.First(answer.Doc)
		facts = append(facts, setup.Fact{Label: "Signs in as", Value: name})
	}
	if ends, ok := expiry(party.Check, answer, time.Now()); ok {
		facts = append(facts, setup.Expiry(ends, time.Now())...)
	}
	return setup.Works("Works. "+c.Module.Title+" accepts it.", facts...), nil
}

// verdict is what a check that was not answered with a yes says to the person
// who asked for it on the form of half.
func (c *Connection) verdict(half string, err error) (setup.Verdict, error) {
	app := c.Module.Title
	if missing, ok := errors.AsType[*module.Missing](err); ok {
		setting, keep := c.Module.Find(missing.Place)
		switch {
		case missing.OfBase():
			return setup.Verdict{}, setup.Unusable("Finish the company's own setup of " + c.Base.Module.Title + " first.")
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
	if no.OfBase {
		return setup.Verdict{}, setup.Unusable("Crewlet can't sign in to " + c.Base.Module.Title + " just now. Check its setup first.")
	}
	if _, over := errors.AsType[*call.Over](err); over || no.SignIn && no.Outcome == module.Refused {
		// WHAT THE PERSON TYPED IS NOT WHAT WAS REFUSED.
		return setup.Verdict{}, setup.Unusable("Sign in to " + app + " again for the company first.")
	}
	said := setup.SaidBy(app, no.Says)
	if no.Unanswered() {
		return c.outOfReach(no, no.Error()), nil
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

// outOfReach is a vendor that gave no answer, whose silence somebody told as said.
func (c *Connection) outOfReach(no *call.Error, said string) setup.Verdict {
	v := setup.Unanswered(c.Module.Title, no.Err)
	v.Said = said
	return v
}

// plainly is a look's fault with what it comes to in a person's words, where the vendor's
// silence is all of it, or an error of the vendor's own.
func (c *Connection) plainly(err error) error {
	no, _ := silence(err)
	bad := failing(err)
	switch {
	case host.Unready(err):
		return &integration.Plain{Says: c.Module.Title + " is still getting ready on this server.", Err: err}
	case bad != nil:
		app := c.Module.Title
		if bad.OfBase {
			app = c.Base.Module.Title
		}
		return &integration.Plain{Says: fmt.Sprintf("%s answered with an error of its own (%d).", app, bad.Status), Err: err, Failing: true}
	case no == nil:
		return err
	case errors.Is(no.Err, context.DeadlineExceeded):
		return &integration.Plain{Says: c.Module.Title + " did not answer in time.", Err: err, Unreached: true}
	}
	return &integration.Plain{Says: setup.Silence(c.Module.Title, no.Err), Err: err, Unreached: true}
}

// told is a fault with what it comes to in a person's words, where the vendor or the module's
// program is at fault. The engine's own stays as it is.
func (c *Connection) told(err error) error {
	err = c.plainly(err)
	if _, plain := errors.AsType[*integration.Plain](err); plain {
		return err
	}
	if run, ok := errors.AsType[*host.RunError](err); ok {
		return &integration.Plain{Says: "The " + c.Module.Title + " module failed: " + unstopped(run.Why) + ".", Err: err}
	}
	no, ok := errors.AsType[*call.Error](err)
	if !ok || no.Outcome != module.Busy {
		return err
	}
	app := c.Module.Title
	if no.OfBase {
		app = c.Base.Module.Title
	}
	return &integration.Plain{Says: quoting(app+" asks to wait", no.Says) + ".", Err: err}
}

// why is how a finding tells that a run came to nothing: that the vendor is out of reach, or
// the run's own word.
func (c *Connection) why(err error, run *host.RunError) string {
	if plain, ok := errors.AsType[*integration.Plain](c.plainly(err)); ok {
		return plain.Says
	}
	return run.Why
}

// silence is the request behind err that the vendor never answered, the engine's own or the
// module's program's, with how whoever made it tells that. It is nil for any other fault.
func silence(err error) (*call.Error, string) {
	if away, ok := errors.AsType[*ask.Unreached](err); ok {
		return away.No, away.Said()
	}
	if no, ok := errors.AsType[*call.Error](err); ok && no.Unanswered() {
		return no, no.Error()
	}
	return nil, ""
}

// failing is the vendor's error of its own behind err, answered to the engine or to the
// module's program, and nil for any other fault.
func failing(err error) *call.Error {
	if bad, ok := errors.AsType[*ask.Failing](err); ok {
		return bad.No
	}
	if no, ok := errors.AsType[*call.Error](err); ok && no.Status != 0 && no.Outcome == module.Down {
		return no
	}
	return nil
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
