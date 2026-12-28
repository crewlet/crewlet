package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/github"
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
func (e *Engine) catchUpTargets(ctx context.Context) []redeliver.Target {
	company := e.Company()
	switch {
	case company == nil:
		log.Info("webhook_catchup_skipped", "detail", "no company revision is active on this node")
		return nil
	case e.webhookBase == "":
		log.Info("webhook_catchup_skipped", "detail", "no public base names where vendors deliver")
		return nil
	}
	env := e.resolver()
	integrations := company.Config.Integrations
	var out []redeliver.Target
	if cfg := integrations.GitHub; cfg != nil && cfg.Enabled {
		out = append(out, e.githubCatchUp(ctx, company, cfg, env)...)
	}
	return append(out, e.moduleCatchUp(company)...)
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

// vendorLimited reads a vendor's refusal for its rate limit as
// [redeliver.RateLimited], so the catch-up rests the credential rather than
// ask on into a longer penalty.
func vendorLimited(err error) error {
	var hub *github.APIError
	if errors.As(err, &hub) && hub.RateLimited {
		return &redeliver.RateLimited{After: hub.RetryAfter, Err: err}
	}
	return err
}

// githubPace spaces asks spent on one GitHub credential, far inside its
// secondary limit on requests that write.
const githubPace = time.Second

// githubTokenCredential names the organization token every organization
// and repository hook is read and asked with.
const githubTokenCredential = "github token"

// githubCatchUp is the organization's and the repositories' hooks this
// engine registered, read with the org token, and each agent's own app hook
// that delivers here.
func (e *Engine) githubCatchUp(ctx context.Context, company *Company, cfg *config.GitHub,
	env *config.Resolver,
) []redeliver.Target {
	var out []redeliver.Target
	client, err := githubReconcileClient(cfg, env)
	if err != nil {
		log.Warn("webhook_catchup_unreadable", "vendor", "github", "error", err)
	}
	if client != nil {
		hooks, err := client.OwnHooks(ctx, cfg.Provisioning, e.webhookBase)
		if err != nil {
			log.Warn("webhook_catchup_unreadable", "vendor", "github", "error", err)
		}
		for _, hook := range hooks {
			out = append(out, githubTokenHook(client, hook))
		}
	}
	apiBase, _ := cfg.Bases(env.LookupOK)
	return append(out, githubAppHooks(ctx, e.githubSeatApps(company, env), apiBase, e.webhookBase)...)
}

// githubTokenHook is an organization's or a repository's hook, read and asked
// with the org token.
func githubTokenHook(client *github.Client, hook github.HookRef) *githubHook {
	return &githubHook{
		name: hook.String(), credential: githubTokenCredential,
		list: func(ctx context.Context, since time.Time) ([]github.Delivery, error) {
			return client.HookDeliveries(ctx, hook, since)
		},
		ask: func(ctx context.Context, id string) error {
			return client.RedeliverHook(ctx, hook, id)
		},
	}
}

// githubAppHooks is each seat's own app hook that delivers to base, each app
// a credential of its own. An app switched off, or whose hook a person
// pointed elsewhere, holds nothing of this engine's: a redelivery goes
// wherever the hook points now.
func githubAppHooks(ctx context.Context, seats []github.SeatApp, apiBase, base string) []redeliver.Target {
	var out []redeliver.Target
	for _, seat := range seats {
		if seat.Off || seat.AppID == 0 || seat.Key == "" {
			continue
		}
		app, err := github.NewAppClient(seat.AppID, seat.Key, apiBase, time.Now)
		if err != nil {
			log.Warn("webhook_catchup_unreadable", "vendor", "github", "seat", seat.Handle, "error", err)
			continue
		}
		url, err := app.HookURL(ctx)
		if err != nil {
			log.Warn("webhook_catchup_unreadable", "vendor", "github", "seat", seat.Handle, "error", err)
			continue
		}
		if url != github.SeatHookTarget(base, seat.Handle) {
			continue
		}
		name := "app " + strconv.FormatInt(seat.AppID, 10)
		out = append(out, &githubHook{
			name: name + " hook", credential: "github " + name,
			list: app.HookDeliveries, ask: app.RedeliverHook,
		})
	}
	return out
}

// githubHook is one GitHub hook, an app's own or an organization's or a
// repository's, as a catch-up target.
type githubHook struct {
	name, credential string
	list             func(ctx context.Context, since time.Time) ([]github.Delivery, error)
	ask              func(ctx context.Context, id string) error
}

func (h *githubHook) Name() string        { return "github " + h.name }
func (h *githubHook) Credential() string  { return h.credential }
func (h *githubHook) Pace() time.Duration { return githubPace }

// Synchronous is false: GitHub accepts a redelivery and sends it later.
func (h *githubHook) Synchronous() bool { return false }

// Wake is never needed: GitHub does not switch a hook off for failing.
func (h *githubHook) Wake(context.Context) (bool, error) { return false, nil }

func (h *githubHook) Failed(ctx context.Context) ([]redeliver.Failure, error) {
	deliveries, err := h.list(ctx, time.Now().Add(-github.DeliveryHorizon))
	if err != nil {
		return nil, vendorLimited(err)
	}
	attempts := make([]redeliver.Attempt, 0, len(deliveries))
	for _, d := range deliveries {
		attempts = append(attempts, redeliver.Attempt{
			ID: d.GUID, Attempt: strconv.FormatInt(d.ID, 10), At: d.DeliveredAt,
			Status: d.StatusCode, Redelivery: d.Redelivery,
		})
	}
	// UNDER NO AGENT'S ADDRESS, an app's too: GitHub gives an event one GUID at every
	// hook, and the edge takes it once, by whichever copy comes first.
	return redeliver.Pending("github", "", attempts), nil
}

func (h *githubHook) Redeliver(ctx context.Context, f redeliver.Failure) error {
	return vendorLimited(h.ask(ctx, f.Attempt))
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
	rec, quiet, err := redeliver.QuietApps(ctx, fleet, fleet, "slack", handles)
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
			rec.AwayFrom.Shown().Format(time.RFC3339), rec.AwayUntil.Shown().Format(time.RFC3339),
			integration.Count(len(quiet), "agent app")),
		Remedy: "Open each app's Event Subscriptions page in Slack and switch events back on " +
			"where Slack shows them off",
		ActionURL: outside.SlackAppsURL,
	}}
}
