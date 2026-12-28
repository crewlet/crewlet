package engine

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
)

const (
	// shortLeasePoll is how often a node asks for a short lease that another holds: what is
	// done under one takes a second or two, so a fifth of a second adds little to the wait.
	shortLeasePoll = 200 * time.Millisecond

	// shortLeaseRelease bounds giving one back: time for a store whose leader moved to answer
	// again. It lapses by itself after that.
	shortLeaseRelease = 15 * time.Second
)

// errLeaseHeld is that another node held a short lease for as long as this one waited.
var errLeaseHeld = errors.New("another node held the lease all the while")

// shortLease is the lease on a piece of work that one node does at a time and that takes
// seconds, such as the renewal of a grant.
type shortLease struct {
	resource string

	// on is what the lease is on, for the log: a resource may be a digest.
	on string

	// ttl outlasts the work, and is how long a node that dies at it holds up the next. wait is
	// how long one that comes meanwhile waits for it.
	ttl, wait time.Duration
}

// holdShortLease takes l for this node ([takeShortLease]).
func (e *Engine) holdShortLease(ctx context.Context, l shortLease) (release func(), err error) {
	return takeShortLease(ctx, e.backends.Coord, e.selfNode()+"/"+uuid.NewString(), l)
}

// takeShortLease takes l for owner, waiting for whoever holds it, and answers its release. The
// error is [errLeaseHeld] where they still do once l.wait is over.
func takeShortLease(ctx context.Context, store coord.Backend, owner string, l shortLease) (release func(), err error) {
	deadline := time.Now().Add(l.wait)
	for {
		// UNGATED: the work is no seat's, and goes on through a rolling upgrade.
		lease, _, failed := store.TryAcquire(ctx, l.resource, coord.AcquireOptions{Owner: owner, TTL: l.ttl, Ungated: true})
		switch {
		case failed != nil:
			return nil, failed
		case lease != nil:
			return func() {
				releasing, stop := context.WithTimeout(context.WithoutCancel(ctx), shortLeaseRelease)
				defer stop()
				if _, err := store.Release(releasing, l.resource, owner, lease.Epoch); err != nil {
					log.WarnContext(ctx, "short_lease_kept", "resource", l.resource, "on", l.on, "error", err,
						"detail", "it lapses on its own")
				}
			}, nil
		case !time.Now().Before(deadline):
			return nil, errLeaseHeld
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(shortLeasePoll):
		}
	}
}
