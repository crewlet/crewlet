package connection

import (
	"context"
	"errors"
	"slices"
	"strings"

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

// scopes are those of one kind that the company names at the app: a tracker's projects, or a
// wiki's page spaces.
type scopes struct {
	what  string // what one is called
	named []org.Declared
	lost  string // what comes of one that is not there

	// lacking asks the module's program which of them the app does not have.
	lacking func(context.Context, []string) ([]string, error)
}

// lacking has the module's program say which of the company's projects and page spaces the
// app does not have. Work in a project with a typo in its key reaches nobody, and nothing
// else says so.
//
// A PROGRAM THAT FAILED IS A FINDING OF ITS OWN, and never something missing, which is
// somebody's to put right in the company. Nothing else that a pass does needs the answer.
func (c *Connection) lacking(ctx context.Context, p Pass) ([]integration.Finding, error) {
	var asked []scopes
	if job := c.Module.Jobs.Tracker; job != nil && job.Projects && len(p.Projects) > 0 {
		asked = append(asked, scopes{what: "project", named: p.Projects, lost: "so work there reaches nobody", lacking: p.Asker.Lacking})
	}
	if c.Module.Jobs.Knowledge != nil && len(p.Spaces) > 0 {
		asked = append(asked, scopes{what: "space", named: p.Spaces, lost: "so no page there is found, and none wakes anybody",
			lacking: p.Asker.LackingSpaces})
	}
	var findings []integration.Finding
	for _, s := range asked {
		found, err := c.lackingOf(ctx, s)
		if err != nil {
			return findings, err
		}
		findings = append(findings, found...)
	}
	return findings, nil
}

func (c *Connection) lackingOf(ctx context.Context, s scopes) ([]integration.Finding, error) {
	keys := make([]string, len(s.named))
	for i, named := range s.named {
		keys[i] = named.Scope
	}
	what := strings.ToUpper(s.what[:1]) + s.what[1:] + "s"
	missing, err := s.lacking(ctx, keys)
	if run, ok := errors.AsType[*host.RunError](err); ok {
		return []integration.Finding{{
			Kind: integration.FindingIngressPending, Subject: c.subject(""), Title: what + " not checked",
			Detail: "The " + c.Module.Title + " module could not say which of the company's " + s.what + "s are there: " + unstopped(c.why(err, run)),
			Remedy: "Wait for the next try, or check again",
		}}, nil
	}
	if refused, ok := errors.AsType[*ask.Refused](err); ok {
		return []integration.Finding{{
			Kind: integration.FindingIngressBlocked, Subject: c.subject(""), Title: what + " can't be read",
			Detail: unstopped(refused.Said), Remedy: c.todo(refused.Remedy), ActionURL: refused.URL,
		}}, nil
	}
	if err != nil {
		return nil, err
	}
	var findings []integration.Finding
	for _, named := range s.named {
		if slices.Contains(missing, named.Scope) {
			findings = append(findings, c.unknown(s, named))
		}
	}
	return findings, nil
}

// namedOwners is how many of those that name a missing scope a finding names.
const namedOwners = 3

// unknown says BOTH THINGS IT MAY BE: most apps answer the same for a project or a space
// that is not there and for one that they don't show.
func (c *Connection) unknown(s scopes, d org.Declared) integration.Finding {
	return integration.Finding{
		Kind: integration.FindingIngressBlocked, Subject: d.Scope, Title: "No " + s.what + " " + d.Scope,
		Detail: c.Module.Title + " shows Crewlet no " + s.what + " " + d.Scope + ", which the company has at " +
			words.AndMore(d.By, namedOwners) + ", " + s.lost,
		Remedy: "Correct the " + s.what + "'s key, or give Crewlet access to it at " + c.Module.Title,
	}
}
