package connection

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/setup"
)

// asked has the module's program look at what the company gave, and keeps what it
// finds.
func (c *Connection) asked(ctx context.Context, p Pass) ([]integration.Finding, error) {
	var answer *ask.CompanyAnswer
	err := c.keeping(ctx, p, func(keep ask.Keeper) (err error) {
		answer, err = p.Asker.Company(ctx, keep)
		return err
	})
	if err != nil {
		return nil, err
	}
	return c.found(answer, p.Now), nil
}

// registered has the module's program see to it that the vendor sends its events here.
//
// ONE WITHOUT AN ANSWER IS A FINDING, where the same at the company's check ends the
// look: the agents' own accounts, which come after this, need no webhook.
func (c *Connection) registered(ctx context.Context, p Pass) ([]integration.Finding, error) {
	var (
		answer  *ask.WebhookAnswer
		stopped string // why there is none
	)
	err := c.keeping(ctx, p, func(keep ask.Keeper) (err error) {
		answer, err = p.Asker.KeepWebhook(ctx, p.PublicURL+c.Inbound(""), keep)
		if run, ok := errors.AsType[*host.RunError](err); ok {
			answer, stopped, err = nil, unstopped(run.Why), nil
		}
		return err
	})
	subject := "integrations." + c.Name
	switch {
	case err != nil:
		return nil, err
	case answer == nil:
		return []integration.Finding{{
			Kind: integration.FindingIngressPending, Subject: subject, Title: "Webhook not settled",
			Detail: "The " + c.Module.Title + " module could not see to it that events arrive: " + stopped,
			Remedy: "Wait for the next try, or check again",
		}}, nil
	}
	var findings []integration.Finding
	if r := answer.Refused; r != nil {
		findings = append(findings, integration.Finding{
			Kind: integration.FindingIngressBlocked, Subject: subject, Title: "Webhook refused",
			Detail: unstopped(r.Said), Remedy: c.todo(r.Remedy), ActionURL: r.URL,
		})
	}
	return append(findings, c.seen(answer.Found)...), nil
}

// Unregister has the module's program take the webhook away that it registered at
// address, where it did. A connection whose setup nobody finished has none.
func (c *Connection) Unregister(ctx context.Context, asker *ask.Asker, read Lookup, address string) error {
	if !c.Made || !c.Registers() || c.unfinished(read) {
		return nil
	}
	if asker == nil {
		return fmt.Errorf("%s: nothing here asks the module's program to take its webhook away", c.Name)
	}
	answer, err := asker.RemoveWebhook(ctx, address)
	if err != nil {
		return err
	}
	if r := answer.Refused; r != nil {
		return fmt.Errorf("%s: its webhook is still there: %s. %s", c.Name, unstopped(r.Said), c.todo(r.Remedy))
	}
	return nil
}

// Registers reports whether the module's program gives the vendor the address, so that
// nobody has to.
func (c *Connection) Registers() bool {
	return c.Module.Webhook != nil && c.Module.Webhook.Register == module.ByProgram
}

// keeping asks something whose answer may bring values to keep, and seals them where p
// may write. What asks has no keeper where p only looks.
func (c *Connection) keeping(ctx context.Context, p Pass, asks func(keep ask.Keeper) error) error {
	if p.Asker == nil {
		return fmt.Errorf("%s: this look has nothing to ask the module's program with", c.Name)
	}
	var (
		keep    ask.Keeper
		changed atomic.Bool
	)
	if p.Seal != nil {
		keep = func(ctx context.Context, agent, name, value string) error {
			wrote, err := c.record(ctx, p.Seal, agent, name, value)
			if wrote {
				changed.Store(true)
			}
			return err
		}
	}
	err := asks(keep)
	if changed.Load() {
		// What is sealed by now is there for good, whatever came of the question.
		err = errors.Join(err, p.Seal.Flush(ctx))
	}
	return err
}

// found is what a program's answer leaves for a person to do.
func (c *Connection) found(answer *ask.CompanyAnswer, now time.Time) []integration.Finding {
	connection := "integrations." + c.Name
	findings := c.expiring(answer.Ends, now)
	if r := answer.Refused; r != nil {
		findings = append(findings, integration.Finding{
			Kind: integration.FindingCredentialRejected, Subject: connection, Title: "Setup refused",
			Detail: unstopped(r.Said),
			Remedy: cmp.Or(unstopped(r.Remedy), "Check each answer against "+c.Module.Title), ActionURL: r.URL,
		})
	}
	return append(findings, c.seen(answer.Found)...)
}

// seen is what a program found that somebody has to see to.
func (c *Connection) seen(found []ask.Found) []integration.Finding {
	var findings []integration.Finding
	for _, f := range found {
		subject := "integrations." + c.Name
		if f.About != "" {
			subject = c.path("settings", f.About)
		}
		findings = append(findings, integration.Finding{
			Kind: f.Kind, Subject: subject, Title: unstopped(f.Title), Detail: unstopped(f.Said),
			Remedy: c.todo(f.Remedy), ActionURL: f.URL,
		})
	}
	return findings
}

// todo is what a program has somebody do about something it found, where it says that.
func (c *Connection) todo(remedy string) string {
	return cmp.Or(unstopped(remedy), "Look at "+c.Module.Title)
}

// unstopped is a program's sentence as a finding has it, without its full stop.
func unstopped(s string) string { return strings.TrimRight(s, ". ") }

// tried is what a program's look at the form says to the person who asked for it.
func (c *Connection) tried(answer *ask.CompanyAnswer, err error) (setup.Verdict, error) {
	app := c.Module.Title
	if err != nil {
		return c.untold(err)
	}
	if answer.Refused != nil {
		return c.untold(answer.Refused)
	}
	var details []setup.Detail
	for _, f := range answer.Facts {
		details = append(details, setup.Fact{Label: f.Label, Value: unstopped(f.Value)})
	}
	if !answer.Ends.IsZero() {
		details = append(details, setup.Expiry(answer.Ends, time.Now())...)
	}
	for _, f := range answer.Found {
		details = append(details, setup.Warning{Title: unstopped(f.Said) + ".", Action: c.todo(f.Remedy) + "."})
	}
	return setup.Works("Works. "+app+" accepts it.", details...), nil
}

// untold is a run that came to no answer, or to the program's word that the vendor won't.
func (c *Connection) untold(err error) (setup.Verdict, error) {
	if refused, ok := errors.AsType[*ask.Refused](err); ok {
		return c.no(refused), nil
	}
	run, ok := errors.AsType[*host.RunError](err)
	if !ok {
		return setup.Verdict{}, err
	}
	whose := "Error"
	if run.Reason == host.Failed {
		whose = "The module said"
	}
	return c.undecided(setup.Fact{Label: whose, Value: unstopped(run.Why)}), nil
}

func (c *Connection) undecided(why setup.Fact) setup.Verdict {
	return setup.Unreachable("The "+c.Module.Title+" module could not say whether this works.", why)
}

// no is a program's word that the vendor won't.
func (c *Connection) no(r *ask.Refused) setup.Verdict {
	details := []setup.Detail{setup.Fact{Label: "The module said", Value: unstopped(r.Said)}}
	if r.Remedy != "" {
		details = append(details, setup.Warning{Action: unstopped(r.Remedy) + "."})
	}
	return setup.Refused(c.Module.Title+" does not work with this.", details...)
}

// triedAs is [Connection.tried] for the form of an agent, of whose account the program
// said seen and who is to have want there.
func (c *Connection) triedAs(seen *ask.Seen, err error, want seataccess.Desired) (setup.Verdict, error) {
	app := c.Module.Title
	switch {
	case err != nil:
		return c.untold(err)
	case seen.Refused != nil:
		return c.untold(seen.Refused)
	case seen.Failed != "":
		return c.undecided(setup.Fact{Label: "The module said", Value: unstopped(seen.Failed)}), nil
	case !seen.There:
		return setup.Refused(app + " has no account for this."), nil
	case !seen.On:
		return setup.Refused(app+" has turned this account off.", setup.Warning{Action: "Turn it on there, then test again."}), nil
	}
	if no, other := c.other(seataccess.Desired{Level: seen.Level, Scope: seen.Scope, Grants: grantsOf(seen.Access)}, want); other {
		return no, nil
	}
	details := []setup.Detail{setup.Fact{Label: "Signs in as", Value: cmp.Or(seen.Name, seen.ID)}}
	if !seen.Ends.IsZero() {
		details = append(details, setup.Expiry(seen.Ends, time.Now())...)
	}
	return setup.Works("Works. "+app+" accepts it.", details...), nil
}

// other refuses an account that may do something else at the vendor than its agent is to
// have there.
func (c *Connection) other(has, want seataccess.Desired) (setup.Verdict, bool) {
	v := vendor{c}
	var said string
	switch {
	case v.hasLevels() && has.Level == "":
		said = "Its account has no level that Crewlet knows, and you chose " + v.levelNamed(want.Level) + "."
	case v.hasLevels() && !want.SameLevel(has):
		said = "Its account has the level " + v.levelNamed(has.Level) + ", and you chose " + v.levelNamed(want.Level) + "."
	case c.Module.Reach() != nil && !want.SameScope(has), c.Module.Grantable() != nil && !seataccess.SameGrants(want.Grants, has.Grants):
		said = "Its account may do something else than you chose here."
	default:
		return setup.Verdict{}, false
	}
	return setup.Refused(said, setup.Warning{Action: "Change that at " + c.Module.Title + ", or choose here what it has there."}), true
}
