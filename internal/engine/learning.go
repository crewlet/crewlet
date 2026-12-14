package engine

import (
	"context"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/learning"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// The learning WRITE side, wired: the episode each finished turn leaves,
// written by the reflect dispatcher on the seat's holder, and the hourly
// retention pass that bounds those rows. No model runs in either: a seat's
// notes are its own to write, with reflect_and_persist.

// buildReflectionWorkers assembles this epoch's reflection workers: the
// episodist alone. One that cannot be built is logged at warn, because a
// company learning nothing is the failure nobody notices.
func (e *Engine) buildReflectionWorkers(c *Company) []learning.Worker {
	if !c.Config.Learning.On() {
		// Learning off is a supported configuration, not a warning.
		return nil
	}
	db := e.backends.Store
	if db == nil {
		log.Warn("learning_write_side_unavailable",
			"reason", "this node has no local store",
			"detail", "no episode will be written, and recall stays empty")
		return nil
	}
	// Its embedder is read at call time ([Engine.embedText]), not captured: a
	// captured one would be current only by the order of two calls in the apply.
	episodist, err := learning.NewEpisodist(learning.NewEpisodes(db),
		learning.EpisodistOptions{Embed: e.embedText})
	if err != nil {
		log.Warn("episodist_unavailable", "error", err,
			"detail", "no episode will be recorded, so recall has nothing to work from")
		return nil
	}
	return []learning.Worker{episodist}
}

// prepareReflection readies the reflect dispatcher for an apply of c and
// returns what points it at c, which the apply calls later ([Engine.Apply]).
// The dispatcher is built once and outlives every apply ([learning.Reflector]):
// at boot, or here on a node whose first company c is, pointing at c already,
// so the returned install does nothing. A failure to build fails the apply as
// it fails a boot: a company without the write side learns nothing while
// nothing says so, and the retry builds it again.
//
// On a running dispatcher it builds c's workers, swaps nothing and never fails:
// the apply installs them once nothing can refuse the revision and its
// credential bundles are restored ([Company.restoreBundles]). Swapped earlier,
// a pass could run signed out, or on a revision a later stage refused.
func (e *Engine) prepareReflection(ctx context.Context, c *Company) (install func(), err error) {
	reflector := e.reflector.Load()
	if reflector == nil {
		if err := e.attachReflection(ctx, c); err != nil {
			return nil, err
		}
		return func() {}, nil
	}
	workers := e.buildReflectionWorkers(c)
	return func() {
		if err := reflector.Reconfigure(c.Org, workers); err != nil {
			// The previous epoch's workers keep serving: a stale org beats
			// not reflecting. An error, not a warn: this is a wiring bug,
			// not the operator's config.
			log.Error("reflection_reconfigure_failed", "error", err)
			return
		}
		if len(workers) == 0 {
			log.Info("learning_write_side_idle",
				"detail", "no learning worker is wired for this revision; "+
					"no episode will be written")
		}
	}, nil
}

// startReflection builds the dispatcher for the company this node booted
// with, once, before the first apply: it lives as long as the process and an
// apply only swaps what runs behind it. A node booted with no company builds
// it on its first apply instead ([Engine.prepareReflection]).
func (e *Engine) startReflection(ctx context.Context) error {
	return e.attachReflection(ctx, e.Company())
}

// attachReflection builds the dispatcher for c. It subscribes nothing: a
// turn's reflection arrives on the seat's own subject, which the node holding
// the seat attaches ([Engine.attachSeatReflection]), so it runs where the
// seat's memory is held and carried. A fleet-wide group would run most of
// them where nothing of the seat is, writing memory nobody reads.
func (e *Engine) attachReflection(_ context.Context, c *Company) error {
	if c == nil || e.backends == nil || e.backends.Queue == nil {
		return nil
	}
	reflector, err := learning.NewReflector(c.Org, e.backends.Queue, e.buildReflectionWorkers(c))
	if err != nil {
		return fmt.Errorf("engine: build the reflect dispatcher: %w", err)
	}
	e.reflector.Store(reflector)
	return nil
}

// attachSeatReflection attaches a seat's reflection subject on the node that
// has just acquired it, as part of the seat's preparation, so a refused attach
// refuses the seat.
//
// After the seat's memory is hydrated: a reflection reads what the seat
// knows, and the wakes retained on the subject are taken as soon as this
// returns. Keyed by the seat's ID, as its inbox is: a durable name outlives
// every record of the seat, and every node derives the id alike from the
// immutable handle.
func (e *Engine) attachSeatReflection(ctx context.Context, seat placement.Seat) error {
	subject, group := topics.AgentReflect(seat.ID), topics.AgentReflectGroup(seat.ID)
	if subject == "" || e.backends == nil || e.backends.Queue == nil {
		return nil
	}
	if err := e.backends.Queue.Subscribe(ctx, subject, group, e.reflectSeatTurn); err != nil {
		return fmt.Errorf("attaching the seat's reflection subject: %w", err)
	}
	return nil
}

// detachSeatReflection lets a released seat's reflection subject go, BEFORE the
// release's last memory flush. Detach does not wait for a reflection already
// running ([queue.EventQueue.Detach] — the fenced release must not), so one
// that finishes after the flush writes rows this node no longer carries, lost
// to the seat's next holder as whatever the flush does not reach is
// ([memoryFlushTimeout]). A seat this node never attached detaches to nothing.
func (e *Engine) detachSeatReflection(ctx context.Context, seat placement.Seat) {
	subject, group := topics.AgentReflect(seat.ID), topics.AgentReflectGroup(seat.ID)
	if subject == "" || e.backends == nil || e.backends.Queue == nil {
		return
	}
	if _, err := e.backends.Queue.Detach(ctx, subject, group); err != nil {
		log.WarnContext(ctx, "seat_reflection_detach_failed", "seat", seat.Handle,
			"agent_id", seat.ID.String(), "error", err)
	}
}

// reflectSeatTurn hands one wake to the dispatcher. Before the first company has
// built one there is nothing to reflect with, and no turn has run either, so a
// wake then is acknowledged and said.
func (e *Engine) reflectSeatTurn(ctx context.Context, ev *events.Event) queue.Result {
	reflector := e.reflector.Load()
	if reflector == nil {
		log.DebugContext(ctx, "reflection_without_dispatcher", "event", ev.ID.String())
		return queue.Ack()
	}
	return reflector.Handle(ctx, ev)
}

// ---- the episode retention pass ------------------------------------- //

// lifecycleOptions projects the episode-lifecycle config onto the pass's
// options, so the learning package imports nothing but the store.
func lifecycleOptions(c config.EpisodeLifecycle) learning.Options {
	return learning.Options{
		MaxEpisodes:       c.MaxRawEpisodesPerAgent,
		NonTerminalMaxAge: days(c.NonTerminalMaxAgeDays),
		ToolFreeMaxAge:    days(c.ToolFreeMaxAgeDays),
	}
}

// days turns a config horizon into a duration. Zero stays zero, which the pass
// reads as its default.
func days(n int) time.Duration {
	if n <= 0 {
		return 0
	}
	return time.Duration(n) * 24 * time.Hour
}

// startLearningBackground arms the hourly episode retention loop, once for the
// life of the process.
//
// ON EVERY NODE WITH A STORE, NEVER A FLEET DUTY: each node keeps the episodes
// of the seats it holds in its own file, so the pass runs on each holder over
// its own seats ([Engine.heldSeats]); one duty node would prune only its copy.
// Armed whatever the company configures: the loop is the process's and its
// pass is the revision's, so every apply hands it its own
// ([Engine.reconfigureRetention]).
func (e *Engine) startLearningBackground(ctx context.Context) {
	if e.backends.Store == nil {
		// The pass deletes from this node's store, so no revision could
		// turn it on here.
		return
	}
	e.learning = learning.NewBackground(learning.BackgroundOptions{
		Lifecycle: e.retentionPass(e.Company()),
		// Read fresh every tick: a captured roster would prune a seat this
		// node has handed on and miss one it has just taken.
		Seats: e.heldSeats,
	})
	// Detached like the node's other loops, so SIGTERM does not end this
	// alone; stopLearning does.
	e.learning.Start(context.WithoutCancel(ctx))
}

// reconfigureRetention hands the retention loop the pass c configures;
// the loop keeps running and keeps its clock ([learning.Background.Reconfigure]).
func (e *Engine) reconfigureRetention(c *Company) {
	if e.learning == nil {
		return
	}
	e.learning.Reconfigure(e.retentionPass(c))
}

// retentionPass is the retention pass one revision configures, or nil for no
// company or one with learning off, which the loop reads as nothing to run.
func (e *Engine) retentionPass(c *Company) *learning.Lifecycle {
	db := e.backends.Store
	if c == nil || db == nil || !c.Config.Learning.On() {
		return nil
	}
	return learning.NewLifecycle(db, lifecycleOptions(c.Config.Learning.EpisodeLifecycle))
}

// stopLearning ends the retention loop, waiting for an in-flight pass. Called
// from [Engine.Stop] before the backends close, since the pass uses the store;
// Start's context is detached, so this is the only thing that ends it.
func (e *Engine) stopLearning() {
	if e.learning == nil {
		return
	}
	e.learning.Stop()
}

// seatRole resolves a seat handle against the CURRENT epoch.
//
// Read fresh, never captured: a caller holding the roster it started with
// would charge a seat's work to a model chain the company has replaced, and
// would answer nil for a seat an apply has just added.
func (e *Engine) seatRole(handle string) *org.Role {
	company := e.Company()
	if company == nil || company.Org == nil {
		return nil
	}
	return company.Org.AgentSeatByHandle(handle)
}

// seatAgentID derives a resolved seat's agent id, or "" when there is none.
//
// Empty for a human seat, which has no agent id at all rather than a zero one,
// and for a node with no active company. The event still carries the handle and
// the role in that case, so a reader loses the promoted column rather than the
// attribution.
func (e *Engine) seatAgentID(seat *org.Role) string {
	company := e.Company()
	if company == nil || company.Org == nil {
		return ""
	}
	id, ok := company.Org.AgentIDFor(seat)
	if !ok {
		return ""
	}
	return id.String()
}
