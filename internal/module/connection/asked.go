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
	if run, ok := errors.AsType[*host.RunError](err); ok {
		whose := "Error"
		if run.Reason == host.Failed {
			whose = "The module said"
		}
		return setup.Unreachable("The "+app+" module could not say whether this works.",
			setup.Fact{Label: whose, Value: unstopped(run.Why)}), nil
	}
	if err != nil {
		return setup.Verdict{}, err
	}
	if r := answer.Refused; r != nil {
		details := []setup.Detail{setup.Fact{Label: "The module said", Value: unstopped(r.Said)}}
		if r.Remedy != "" {
			details = append(details, setup.Warning{Action: unstopped(r.Remedy) + "."})
		}
		return setup.Refused(app+" does not work with this.", details...), nil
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
