package engine

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/nodestart"
)

// A NODE THAT STARTS GIVES BACK WHAT ITS LAST PROCESS STILL HOLDS. One that ends well gives up
// its own leases. One that crashed left them standing for their whole time, and nobody takes
// them meanwhile, this node included: its agents would wait three quarters of a minute with the
// node up, and a duty that is looked at once an hour, three hours.
//
// ONLY OF A PROCESS THAT IS GONE FOR CERTAIN ([nodestart.Holder.Gone]): one that runs on works
// under its leases until its next beat, beside whoever took them. ON A BROKER OF ITS OWN each one
// before this is: whoever holds a lease there without being another node held it through this
// node's earlier broker, which ended with it. Anywhere else what nobody can tell lapses, as any
// other node's does.

const (
	// lastHolderWait bounds it: a store that doesn't answer for a third of a seat lease's time is
	// hardly faster than the lease, and the start goes on.
	lastHolderWait = 15 * time.Second

	// releasesAtOnce is how many leases are given back side by side: each is a round trip or two,
	// and a node on the far end of a link has one for every agent.
	releasesAtOnce = 16
)

// releaseLastHolder gives back what the last process of the node that kept is holds in leases, and writes
// down that process holds them from now on, which takes none before. alone is whether leases are
// kept by this node's broker and no other. NEITHER KEEPS THE NODE FROM STARTING: what isn't given
// back lapses. A nil kept is an engine whose node nothing keeps, as a case's.
func releaseLastHolder(ctx context.Context, kept *nodestart.Kept, leases coord.Backend, process string, alone bool) {
	if kept == nil {
		return
	}
	last, err := kept.LastHolder()
	if err != nil {
		log.WarnContext(ctx, "last_holder_unread", "error", err.Error(),
			"detail", "if this node's last process crashed, what it held is free once its leases lapse")
	}
	if last.Process != "" && last.Process != process && (last.Gone || alone) {
		given, err := releaseHeldBy(ctx, leases, last.Process)
		switch {
		case err != nil:
			log.WarnContext(ctx, "leases_not_given_back", "held_by", last.Process, "given_back", given, "error", err.Error(),
				"detail", "the rest of what this node's last process held is free once its leases lapse")
		case given > 0:
			log.InfoContext(ctx, "leases_given_back", "held_by", last.Process, "given_back", given,
				"detail", "this node's last process ended without giving up what it held")
		}
	}
	if err := kept.Holds(process); err != nil {
		log.WarnContext(ctx, "lease_holder_unwritten", "error", err.Error(),
			"detail", "if this process crashes, its leases are waited out and not given back by the next one")
	}
}

// releaseHeldBy releases every lease that process holds, and says of how many it did.
func releaseHeldBy(ctx context.Context, leases coord.Backend, process string) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, lastHolderWait)
	defer cancel()
	held, err := leases.ListOwned(ctx, process)
	if err != nil {
		return 0, err
	}
	var given atomic.Int64
	failed := make([]error, len(held))
	var all errgroup.Group
	all.SetLimit(releasesAtOnce)
	for i, lease := range held {
		all.Go(func() error {
			released, err := leases.Release(ctx, lease.Resource, lease.Owner, lease.Epoch)
			if released {
				given.Add(1)
			}
			failed[i] = err
			return nil
		})
	}
	_ = all.Wait() // each one's failure is in failed: one keeps none of the others from being tried
	return int(given.Load()), errors.Join(failed...)
}
