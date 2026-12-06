package engine

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/github"
	"github.com/crewlet/crewlet/internal/gitlab"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/outside"
	"github.com/crewlet/crewlet/internal/redeliver"
)

// StartWebhookEdge begins what a node owes its vendors while its edge
// serves: the edge's heartbeat, and one catch-up asking GitHub and GitLab to
// redeliver what failed while it was away (ADR-0193). Call it once the node
// serves; [Engine.Drain] ends it first. Once, and never on a draining node.
func (e *Engine) StartWebhookEdge(ctx context.Context) {
	e.edge.mu.Lock()
	defer e.edge.mu.Unlock()
	if e.edge.cancel != nil || e.shuttingDown.Load() {
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	e.edge.cancel, e.edge.done = cancel, done
	fleet := e.backends.Fleet
	go func() {
		defer close(done)
		var beats sync.WaitGroup
		beats.Go(func() { redeliver.Heartbeat(ctx, fleet) })
		catchUp := redeliver.CatchUp{Targets: e.catchUpTargets, Memory: fleet, Claims: fleet}
		catchUp.Run(ctx)
		beats.Wait()
	}()
}

// webhookEdge is the work [Engine.StartWebhookEdge] began.
type webhookEdge struct {
	mu     sync.Mutex
	cancel context.CancelFunc
	done   <-chan struct{}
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
	if company == nil || e.webhookBase == "" {
		return nil
	}
	env := e.resolver()
	integrations := company.Config.Integrations
	var out []redeliver.Target
	if cfg := integrations.GitHub; cfg != nil && cfg.Enabled {
		out = append(out, e.githubCatchUp(ctx, company, cfg, env)...)
	}
	if cfg := integrations.GitLab; cfg != nil && cfg.Enabled {
		out = append(out, e.gitlabCatchUp(ctx, cfg, env)...)
	}
	return out
}

// githubPace spaces asks of GitHub's REST API, far inside its secondary
// limit on requests that write.
const githubPace = time.Second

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
			out = append(out, &githubHook{
				name: hook.String(),
				list: func(ctx context.Context, since time.Time) ([]github.Delivery, error) {
					return client.HookDeliveries(ctx, hook, since)
				},
				ask: func(ctx context.Context, id int64) error {
					return client.RedeliverHook(ctx, hook, id)
				},
			})
		}
	}
	apiBase, _ := cfg.Bases(env.LookupOK)
	for _, seat := range e.githubSeatApps(company, env) {
		if seat.Off || seat.AppID == 0 || seat.Key == "" {
			continue
		}
		app, err := github.NewAppClient(seat.AppID, seat.Key, apiBase, time.Now)
		if err != nil {
			log.Warn("webhook_catchup_unreadable", "vendor", "github", "seat", seat.Handle, "error", err)
			continue
		}
		// ONLY A HOOK DELIVERING HERE: a redelivery goes wherever the app's
		// hook points now, and one a person pointed elsewhere is not ours.
		url, err := app.HookURL(ctx)
		if err != nil {
			log.Warn("webhook_catchup_unreadable", "vendor", "github", "seat", seat.Handle, "error", err)
			continue
		}
		if url != github.SeatHookTarget(e.webhookBase, seat.Handle) {
			continue
		}
		out = append(out, &githubHook{
			name: "app " + strconv.FormatInt(seat.AppID, 10) + " hook",
			list: app.HookDeliveries,
			ask:  app.RedeliverHook,
		})
	}
	return out
}

// githubHook is one GitHub hook, an app's own or an organization's or a
// repository's, as a catch-up target.
type githubHook struct {
	name string
	list func(ctx context.Context, since time.Time) ([]github.Delivery, error)
	ask  func(ctx context.Context, id int64) error
}

func (h *githubHook) Name() string        { return "github " + h.name }
func (h *githubHook) Pace() time.Duration { return githubPace }

// Synchronous is false: GitHub accepts a redelivery and sends it later.
func (h *githubHook) Synchronous() bool { return false }

// Wake is never needed: GitHub does not switch a hook off for failing.
func (h *githubHook) Wake(context.Context) (bool, error) { return false, nil }

func (h *githubHook) Failed(ctx context.Context) ([]redeliver.Failure, error) {
	deliveries, err := h.list(ctx, time.Now().Add(-github.DeliveryHorizon))
	if err != nil {
		return nil, err
	}
	attempts := make([]redeliver.Attempt, 0, len(deliveries))
	for _, d := range deliveries {
		attempts = append(attempts, redeliver.Attempt{
			ID: d.GUID, Attempt: d.ID, At: d.DeliveredAt,
			Status: d.StatusCode, Redelivery: d.Redelivery,
		})
	}
	return redeliver.Pending("github", attempts), nil
}

func (h *githubHook) Redeliver(ctx context.Context, f redeliver.Failure) error {
	return h.ask(ctx, f.Attempt)
}

// gitlabPace spaces resends of one group's hooks: GitLab allows five a
// minute for every hook of a group or project, and a margin keeps a clock
// skew from spending the sixth.
const gitlabPace = 13 * time.Second

// gitlabCatchUp is every hook this engine registered on the group and its
// declared projects, read with the group Owner token.
func (e *Engine) gitlabCatchUp(ctx context.Context, cfg *config.GitLab, env *config.Resolver) []redeliver.Target {
	admin := gitlabAdminToken(cfg, env, "")
	if admin == "" || cfg.Provisioning == nil {
		return nil
	}
	client, err := gitlab.NewClient(gitlab.ClientOptions{URL: env.Value(cfg.URL), Token: admin})
	if err != nil {
		log.Warn("webhook_catchup_unreadable", "vendor", "gitlab", "error", err)
		return nil
	}
	group, found, err := client.GroupByPath(ctx, cfg.Provisioning.Group)
	if err != nil || !found {
		log.Warn("webhook_catchup_unreadable", "vendor", "gitlab",
			"group", cfg.Provisioning.Group, "found", found, "error", err)
		return nil
	}
	hooks, err := client.OwnHooks(ctx, group.ID, cfg.Provisioning.Projects, cfg.WebhookNameOrDefault())
	if err != nil {
		log.Warn("webhook_catchup_unreadable", "vendor", "gitlab", "error", err)
		return nil
	}
	out := make([]redeliver.Target, 0, len(hooks))
	for _, hook := range hooks {
		out = append(out, &gitlabHook{client: client, hook: hook, woken: e.noteHookWoken})
	}
	return out
}

// gitlabHook is one GitLab group or project hook as a catch-up target.
type gitlabHook struct {
	client *gitlab.Client
	hook   gitlab.HookRef
	// woken records the hook switched back on, for the pass to report.
	woken func(ctx context.Context, hook gitlab.HookRef, at time.Time)
}

func (h *gitlabHook) Name() string        { return "gitlab " + h.hook.String() }
func (h *gitlabHook) Pace() time.Duration { return gitlabPace }

// Synchronous is true: GitLab answers a resend once the engine has.
func (h *gitlabHook) Synchronous() bool { return true }

func (h *gitlabHook) Wake(ctx context.Context) (bool, error) {
	woke, err := h.client.Wake(ctx, h.hook)
	if woke && err == nil {
		h.woken(ctx, h.hook, time.Now())
	}
	return woke, err
}

func (h *gitlabHook) Failed(ctx context.Context) ([]redeliver.Failure, error) {
	events, err := h.client.FailedHookEvents(ctx, h.hook, time.Now().Add(-gitlab.EventHorizon))
	if err != nil {
		return nil, err
	}
	return redeliver.Pending("gitlab", gitlabAttempts(events)), nil
}

func (h *gitlabHook) Redeliver(ctx context.Context, f redeliver.Failure) error {
	return h.client.ResendHookEvent(ctx, h.hook, f.Attempt)
}

// gitlabAttempts reads GitLab's failed events as attempts. GitLab logs a
// resend as a fresh event under the same delivery id, so every event of an
// id but its oldest was a redelivery.
func gitlabAttempts(events []gitlab.HookEvent) []redeliver.Attempt {
	sorted := slices.Clone(events)
	slices.SortFunc(sorted, func(a, b gitlab.HookEvent) int { return a.CreatedAt.Compare(b.CreatedAt) })
	seen := map[string]bool{}
	out := make([]redeliver.Attempt, 0, len(sorted))
	for _, e := range sorted {
		id := e.DeliveryID()
		out = append(out, redeliver.Attempt{
			ID: id, Attempt: e.ID, At: e.CreatedAt,
			Status: redeliver.ParseStatus(e.ResponseStatus), Redelivery: seen[id],
		})
		seen[id] = true
	}
	return out
}

// slackDeliveriesMissed reports the agents' Slack apps that took no event
// since the fleet's edge came back from an hour or more in which no node
// served: Slack switches off the events of an app whose deliveries failed
// for an hour, and only a person switches them back on (ADR-0193).
func (e *Engine) slackDeliveriesMissed(ctx context.Context, now time.Time) []integration.Finding {
	handles := slices.Sorted(maps.Keys(e.WebhookSecrets().Slack))
	if len(handles) == 0 {
		return nil
	}
	fleet := e.backends.Fleet
	rec, quiet, err := redeliver.QuietApps(ctx, fleet, fleet, "slack", handles, now)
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
			rec.AwayFrom.UTC().Format(time.RFC3339), rec.AwayUntil.UTC().Format(time.RFC3339),
			integration.Count(len(quiet), "agent app")),
		Remedy: "Open each app's Event Subscriptions page in Slack and switch events back on " +
			"where Slack shows them off",
		ActionURL: outside.SlackAppsURL,
	}}
}

// noteHookWoken remembers that a GitLab hook was switched back on at at,
// whether a catch-up or a pass woke it, for [Engine.gitlabWokenFindings].
func (e *Engine) noteHookWoken(ctx context.Context, hook gitlab.HookRef, at time.Time) {
	key := redeliver.WokenKey("gitlab", strconv.Itoa(hook.ID))
	if err := e.backends.Fleet.RememberDelivery(context.WithoutCancel(ctx), key, at); err != nil {
		log.Warn("gitlab_hook_woken_unrecorded", "hook", hook.String(), "error", err)
	}
}

// gitlabWokenFindings reports each of hooks that was switched back on within
// [gitlab.EventHorizon], as long as GitLab keeps the hook's own log of the
// failures that switched it off.
func (e *Engine) gitlabWokenFindings(ctx context.Context, hooks []gitlab.HookRef,
	now time.Time,
) []integration.Finding {
	var out []integration.Finding
	for _, hook := range hooks {
		at, ok, err := e.backends.Fleet.DeliveryTaken(ctx, redeliver.WokenKey("gitlab", strconv.Itoa(hook.ID)))
		if err != nil {
			log.Warn("gitlab_hook_woken_unreadable", "hook", hook.String(), "error", err)
			continue
		}
		if ok && now.Sub(at) < gitlab.EventHorizon {
			out = append(out, gitlab.WokenFinding(hook, at))
		}
	}
	return out
}
