package engine

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/outside"
	"github.com/crewlet/crewlet/internal/redeliver"
)

// StartWebhookEdge begins what a node owes its vendors while its edge
// serves: the edge's heartbeat at once, and, once ready reports the node's
// own readiness verdict true, one catch-up asking each vendor that can to
// send again what failed while it was away (ADR-0193). Call it once the
// listeners serve; [Engine.Drain] ends it first. Once, and never on a
// draining node.
func (e *Engine) StartWebhookEdge(ctx context.Context, ready func(context.Context) bool) {
	e.edge.mu.Lock()
	defer e.edge.mu.Unlock()
	if e.edge.cancel != nil || e.shuttingDown.Load() {
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	e.edge.cancel, e.edge.done = cancel, done
	fleet := e.backends.Fleet
	targets := e.edge.targets
	if targets == nil {
		targets = e.catchUpTargets
	}
	go func() {
		defer close(done)
		var beats sync.WaitGroup
		beats.Go(func() { redeliver.Heartbeat(ctx, fleet) })
		if awaitReady(ctx, ready) {
			catchUp := redeliver.CatchUp{Targets: targets, Memory: fleet, Claims: fleet, Edge: fleet}
			catchUp.Run(ctx)
		}
		beats.Wait()
	}()
}

// webhookEdge is the work [Engine.StartWebhookEdge] began.
type webhookEdge struct {
	mu     sync.Mutex
	cancel context.CancelFunc
	done   <-chan struct{}
	// targets lists the catch-up's hooks; nil reads the company's
	// ([Engine.catchUpTargets]).
	targets func(ctx context.Context) []redeliver.Target
}

// readyPoll is how often a node not yet ready asks again.
const readyPoll = 5 * time.Second

// awaitReady returns true once ready holds, false when ctx ends first.
func awaitReady(ctx context.Context, ready func(context.Context) bool) bool {
	ticker := time.NewTicker(readyPoll)
	defer ticker.Stop()
	for !ready(ctx) {
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
		}
	}
	return ctx.Err() == nil
}

// stopWebhookEdge ends the edge's work and waits for it to return.
func (e *Engine) stopWebhookEdge() {
	e.edge.mu.Lock()
	cancel, done := e.edge.cancel, e.edge.done
	e.edge.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	<-done
}

// catchUpTargets is every hook of this company's that holds deliveries for
// this engine, read from the company as it is now. A vendor that cannot be
// read is logged and skipped; the next start reads it again.
func (e *Engine) catchUpTargets(context.Context) []redeliver.Target {
	company := e.Company()
	switch {
	case company == nil:
		log.Info("webhook_catchup_skipped", "detail", "no company revision is active on this node")
		return nil
	case e.webhookBase == "":
		log.Info("webhook_catchup_skipped", "detail", "no public base names where vendors deliver")
		return nil
	}
	return e.moduleCatchUp(company)
}

// moduleCatchUp is each address of a connection whose module says that its app keeps what
// was not taken, asked through the module's program.
func (e *Engine) moduleCatchUp(company *Company) []redeliver.Target {
	seal := func() (connection.Sealer, error) {
		sink, err := e.sealer(loopActor())
		if err != nil {
			return nil, err // and never a sink that is nil, which would pass for one
		}
		return sink, nil
	}
	var out []redeliver.Target
	for _, conn := range connectionsTo(company.Config, func(d *module.Definition) bool {
		return d.Webhook != nil && d.Webhook.Missed != nil
	}) {
		by, err := e.moduleSender(conn)
		if err != nil {
			log.Warn("webhook_catchup_unreadable", "vendor", conn.Name, "error", err)
			continue
		}
		out = append(out, conn.Missed(by.asker, e.LookupSecret, seal, func(agent string) string { return e.inboundAddress(conn, agent) })...)
	}
	return out
}

// slackDeliveriesMissed reports the agents' Slack apps that took no event
// since the fleet's edge came back from an hour or more in which no node
// served: Slack switches off the events of an app whose deliveries failed
// for an hour, and only a person switches them back on (ADR-0193).
func (e *Engine) slackDeliveriesMissed(ctx context.Context) []integration.Finding {
	handles := slices.Sorted(maps.Keys(e.WebhookSecrets().Slack))
	if len(handles) == 0 {
		return nil
	}
	fleet := e.backends.Fleet
	away, quiet, err := redeliver.QuietApps(ctx, fleet, fleet, "slack", coord.EdgeAwayThreshold, handles)
	if err != nil {
		// Advisory, so a store that cannot be read reports nothing this pass.
		log.Warn("slack_quiet_apps_unreadable", "error", err)
		return nil
	}
	if len(quiet) == 0 {
		return nil
	}
	return []integration.Finding{{
		Kind:     integration.FindingDeliveriesMissed,
		Subjects: quiet,
		Title:    "Slack may have switched events off",
		Detail: fmt.Sprintf("No node took webhooks from %s to %s, and %s took no event since. "+
			"Slack switches off the events of an app whose deliveries fail for an hour",
			away.From.Shown().Format(time.RFC3339), away.Until.Shown().Format(time.RFC3339),
			integration.Count(len(quiet), "agent app")),
		Remedy: "Open each app's Event Subscriptions page in Slack and switch events back on " +
			"where Slack shows them off",
		ActionURL: outside.SlackAppsURL,
	}}
}
