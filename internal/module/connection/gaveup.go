package connection

import (
	"context"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/redeliver"
)

// Edge is what the fleet remembers of its webhooks: when no node of its took any, and when
// each address last did.
type Edge interface {
	redeliver.EdgeClock
	redeliver.AppMemory
}

// GaveUp is which of c's addresses the vendor may have stopped sending events to: those
// that took none since no node was there for as long as the vendor bears it. A module whose
// vendor never stops has none.
func (c *Connection) GaveUp(ctx context.Context, read Lookup, edge Edge) ([]integration.Finding, error) {
	if c.Module.Webhook == nil || c.Module.Webhook.GivesUp == nil {
		return nil, nil
	}
	gives := c.Module.Webhook.GivesUp
	away, quiet, err := redeliver.QuietApps(ctx, edge, edge, c.Name, gives.After, c.reached(read))
	if err != nil || len(quiet) == 0 {
		return nil, err
	}
	stopped := func(whose string) integration.Finding {
		return integration.Finding{
			Kind: integration.FindingDeliveriesMissed, Title: c.Module.Title + " may have stopped sending events",
			Detail: "No node took webhooks from " + away.From.Shown().Format(time.RFC3339) + " to " + away.Until.Shown().Format(time.RFC3339) +
				", and " + c.Module.Title + " sent none" + whose + " since. It stops sending them once they fail for that long",
			Remedy: unstopped(gives.Remedy),
		}
	}
	var out []integration.Finding
	if quiet[0] == "" {
		f := stopped("")
		f.Subject = c.subject("")
		out, quiet = append(out, f), quiet[1:]
	}
	if len(quiet) > 0 {
		f := stopped(" to " + integration.Count(len(quiet), "agent"))
		f.Subjects = quiet
		out = append(out, f)
	}
	return out, nil
}

// reached is whose addresses the vendor has events for now, "" for the company's and first:
// those where a delivery could be proven, of the agents that are on and have what they sign
// in with.
func (c *Connection) reached(read Lookup) []string {
	return slices.DeleteFunc(c.Proven(read), func(agent string) bool {
		return agent != "" && (!c.HasOwn(agent) || !(vendor{c}).signsIn(agent, read))
	})
}
