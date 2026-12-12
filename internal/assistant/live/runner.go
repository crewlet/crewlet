package live

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/incarnation"
)

// Leases is the coordination store as the fleet holds this process's runner
// lease in it and reads every other's ([coord.ClassAssistantRunner]; the
// package doc, "Across a fleet"). An error is a store that could not say,
// which is never read as a runner gone.
type Leases interface {
	TryAcquire(ctx context.Context, resource string, opts coord.AcquireOptions) (*coord.Lease, coord.Refusal, error)
	Renew(ctx context.Context, resource, owner string, epoch int64, ttl time.Duration) (bool, error)
	Release(ctx context.Context, resource, owner string, epoch int64) (bool, error)
	ListLive(ctx context.Context, class coord.Class) ([]coord.Lease, error)
	Get(ctx context.Context, resource string) (*coord.Lease, error)
}

// runnerLease is this process's runner lease: claimed as its fleet starts,
// renewed every TTL / [coord.KeptRenewals], claimed again at a new epoch once
// it lapses, and released as the fleet closes, which is after the service has
// ended every turn it ran. A drain gives presence up and keeps this, so a turn
// on a draining node is never read as gone while it runs.
//
// Its TTL is the deployment's seat lease TTL (FleetOptions.LeaseTTL), capped
// at [coord.MaxDutyTTL], as the taker lease's is: a crashed process's turns
// read as gone as soon as its seats move. Four renewals a TTL survive one
// unanswered renewal ([coord.KeptRenewals]).
type runnerLease struct {
	leases   Leases
	holder   string
	resource string
	ttl      time.Duration
	every    time.Duration
	log      *slog.Logger

	// end stops the renewals, and done says they have stopped.
	end  context.CancelFunc
	done chan struct{}

	// epoch is the tenure held, 0 for none; only the renewals and the
	// release write it, the release once the renewals have stopped.
	epoch int64
	// failing is whether the last beat went unanswered or unclaimed, so an
	// outage is warned of once, as it starts, and told once as it ends,
	// never at every beat. Only the renewals touch it.
	failing bool
}

// claimRunner claims holder's runner lease and starts its renewals. The claim
// is made before it returns, bounded by one renewal interval: a fleet whose
// runner lease is not held does not serve, since a silent stop of a turn it
// ran would then read as gone.
func claimRunner(ctx context.Context, leases Leases, holder string, ttl time.Duration,
	log *slog.Logger) (*runnerLease, error) {

	ttl = min(ttl, coord.MaxDutyTTL)
	r := &runnerLease{leases: leases, holder: holder, resource: coord.AssistantRunnerResource(holder),
		ttl: ttl, every: ttl / coord.KeptRenewals, log: log, done: make(chan struct{})}
	if err := r.claim(ctx); err != nil {
		return nil, err
	}
	life, end := context.WithCancel(context.WithoutCancel(ctx))
	r.end = end
	go r.hold(life)
	return r, nil
}

// claim asks for a tenure, bounded by one interval.
func (r *runnerLease) claim(ctx context.Context) error {
	call, cancel := context.WithTimeout(ctx, r.every)
	defer cancel()
	lease, refused, err := r.leases.TryAcquire(call, r.resource, coord.AcquireOptions{
		// UNGATED: a runner lease says nothing about holding a seat, and a
		// turn runs through a rolling upgrade (coord.ClassAssistantRunner).
		Owner: r.holder, TTL: r.ttl, Ungated: true,
	})
	switch {
	case err != nil:
		return fmt.Errorf("live: claim this process's runner lease %s: %w", r.resource, err)
	case lease == nil:
		return fmt.Errorf("live: the coordination store refused this process's runner lease %s (%s)",
			r.resource, refused)
	}
	r.epoch = lease.Epoch
	return nil
}

// hold renews the lease every interval, or claims it again where it lapsed,
// until ctx ends.
func (r *runnerLease) hold(ctx context.Context) {
	defer close(r.done)
	tick := time.NewTicker(r.every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if ctx.Err() == nil {
				r.beat(ctx)
			}
		}
	}
}

// beat renews the tenure held, or claims one where none is. A renewal the
// store refuses is a lapsed lease, claimed again in the same beat; an
// unanswered call changes nothing, and the next beat asks again.
func (r *runnerLease) beat(ctx context.Context) {
	if r.epoch != 0 {
		call, cancel := context.WithTimeout(ctx, r.every)
		renewed, err := r.leases.Renew(call, r.resource, r.holder, r.epoch, r.ttl)
		cancel()
		switch {
		case err == nil && renewed:
			r.recovered(ctx)
			return
		case ctx.Err() != nil:
			return
		case err != nil:
			r.failed(ctx, "assistant_runner_lease_unanswered", err,
				"the coordination store did not answer this process's runner lease renewal; "+
					"once it lapses a peer's unanswered stop or replay of a turn here reads it gone")
			return
		}
		r.log.WarnContext(ctx, "assistant_runner_lease_lost", "runner", r.holder,
			"detail", "this process's runner lease lapsed before it was renewed, so a peer may have "+
				"closed a turn running here interrupted; the lease is claimed again")
		r.epoch = 0
	}
	switch err := r.claim(ctx); {
	case err == nil:
		r.recovered(ctx)
	case ctx.Err() == nil:
		r.failed(ctx, "assistant_runner_lease_unclaimed", err, "the next beat claims it again")
	}
}

// failed warns of a beat that went unanswered or unclaimed, the first of an
// outage only.
func (r *runnerLease) failed(ctx context.Context, msg string, err error, detail string) {
	if !r.failing {
		r.log.WarnContext(ctx, msg, "runner", r.holder, "error", err, "detail", detail)
	}
	r.failing = true
}

// recovered tells the end of an outage, once.
func (r *runnerLease) recovered(ctx context.Context) {
	if r.failing {
		r.log.InfoContext(ctx, "assistant_runner_lease_recovered", "runner", r.holder,
			"detail", "this process's runner lease is held again")
	}
	r.failing = false
}

// release stops the renewals and gives the tenure back, bounded by one
// interval; an unanswered release lapses on the TTL, as a crash does.
func (r *runnerLease) release(ctx context.Context) error {
	r.end()
	<-r.done
	if r.epoch == 0 {
		return nil
	}
	call, cancel := context.WithTimeout(context.WithoutCancel(ctx), r.every)
	defer cancel()
	if _, err := r.leases.Release(call, r.resource, r.holder, r.epoch); err != nil {
		return fmt.Errorf("live: release this process's runner lease %s: %w", r.resource, err)
	}
	r.epoch = 0
	return nil
}

// runnerHeld is whether process holds its runner lease, by the store's word.
func runnerHeld(ctx context.Context, leases Leases, process string) (bool, error) {
	lease, err := leases.Get(ctx, coord.AssistantRunnerResource(process))
	return lease != nil && lease.Owner == process, err
}

// runners is every node a process holding a runner lease runs on now: the
// nodes whose turns may be running, a draining node's among them.
func runners(ctx context.Context, leases Leases) (map[string]bool, error) {
	live, err := leases.ListLive(ctx, coord.ClassAssistantRunner)
	if err != nil {
		return nil, err
	}
	nodes := make(map[string]bool, len(live))
	for _, l := range live {
		owner, _ := coord.ClassAssistantRunner.Name(l.Resource)
		if node, _, ok := incarnation.Split(owner); ok {
			nodes[node] = true
		}
	}
	return nodes, nil
}
