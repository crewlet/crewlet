package connection

import (
	"context"
	"errors"
	"slices"

	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/words"
)

// Items are how links to the items of an app that keeps work are drawn
// ([module.Tracker.Forms]), and none for any other.
func (c *Connection) Items(read Lookup) (base string, forms []module.Form) {
	if c.Module.Jobs.Tracker == nil {
		return "", nil
	}
	return c.Module.Jobs.Tracker.Forms(c.values(read, ""))
}

// lacking has the module's program say which projects of the company's chart its tracker
// does not have. Work in one with a typo in its key reaches nobody, and nothing else says so.
//
// A PROGRAM THAT FAILED IS A FINDING OF ITS OWN, and never a missing project, which is
// somebody's to put right in the chart. Nothing else that a pass does needs the projects.
func (c *Connection) lacking(ctx context.Context, p Pass) ([]integration.Finding, error) {
	job := c.Module.Jobs.Tracker
	if job == nil || !job.Projects || len(p.Projects) == 0 {
		return nil, nil
	}
	keys := make([]string, len(p.Projects))
	for i, declared := range p.Projects {
		keys[i] = declared.Scope
	}
	missing, err := p.Asker.Lacking(ctx, keys)
	if run, ok := errors.AsType[*host.RunError](err); ok {
		return []integration.Finding{{
			Kind: integration.FindingIngressPending, Subject: c.subject(""), Title: "Projects not checked",
			Detail: "The " + c.Module.Title + " module could not say which of the company's projects are there: " + unstopped(run.Why),
			Remedy: "Wait for the next try, or check again",
		}}, nil
	}
	if refused, ok := errors.AsType[*ask.Refused](err); ok {
		return []integration.Finding{{
			Kind: integration.FindingIngressBlocked, Subject: c.subject(""), Title: "Projects can't be read",
			Detail: unstopped(refused.Said), Remedy: c.todo(refused.Remedy), ActionURL: refused.URL,
		}}, nil
	}
	if err != nil {
		return nil, err
	}
	var findings []integration.Finding
	for _, declared := range p.Projects {
		if slices.Contains(missing, declared.Scope) {
			findings = append(findings, c.unknownProject(declared))
		}
	}
	return findings, nil
}

// namedOwners is how many of those that have a project a finding names.
const namedOwners = 3

// unknownProject says BOTH THINGS IT MAY BE: most trackers answer the same for a project
// that is not there and for one that they don't show.
func (c *Connection) unknownProject(d org.Declared) integration.Finding {
	return integration.Finding{
		Kind: integration.FindingIngressBlocked, Subject: d.Scope, Title: "No project " + d.Scope,
		Detail: c.Module.Title + " shows Crewlet no project " + d.Scope + ", which the company has at " +
			words.AndMore(d.By, namedOwners) + ", so work there reaches nobody",
		Remedy: "Correct the project's key, or give Crewlet access to it at " + c.Module.Title,
	}
}
