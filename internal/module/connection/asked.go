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
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/setup"
)

// asked has the module's program look at what the company gave, and keeps what it
// finds.
func (c *Connection) asked(ctx context.Context, p Pass) ([]integration.Finding, error) {
	if p.Asker == nil {
		return nil, fmt.Errorf("%s: this look has nothing to ask the module's program with", c.Name)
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
	answer, err := p.Asker.Company(ctx, keep)
	if changed.Load() {
		// What is sealed by now is there for good, whatever came of the question.
		err = errors.Join(err, p.Seal.Flush(ctx))
	}
	if err != nil {
		return nil, err
	}
	return c.found(answer, p.Now), nil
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
	for _, f := range answer.Found {
		subject := connection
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

// triedAs is [Connection.tried] for the form of the one agent asked about, which the
// program says the account of.
func (c *Connection) triedAs(all map[string]*ask.Seen, err error) (setup.Verdict, error) {
	app := c.Module.Title
	if err != nil {
		return c.untold(err)
	}
	for _, seen := range all {
		switch {
		case seen.Refused != nil:
			return c.untold(seen.Refused)
		case seen.Failed != "":
			return c.undecided(setup.Fact{Label: "The module said", Value: unstopped(seen.Failed)}), nil
		case !seen.There:
			return setup.Refused(app + " has no account for this."), nil
		case !seen.On:
			return setup.Refused(app+" has turned this account off.", setup.Warning{Action: "Turn it on there, then test again."}), nil
		}
		details := []setup.Detail{setup.Fact{Label: "Signs in as", Value: cmp.Or(seen.Name, seen.ID)}}
		if !seen.Ends.IsZero() {
			details = append(details, setup.Expiry(seen.Ends, time.Now())...)
		}
		return setup.Works("Works. "+app+" accepts it.", details...), nil
	}
	return setup.Verdict{}, fmt.Errorf("%s: nobody was asked about", c.Name)
}
