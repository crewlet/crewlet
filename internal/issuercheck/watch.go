package issuercheck

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
)

// firstPassWithin is how long after it starts a node judges nobody by a pass that is
// old: the fleet may have stood still, and its first pass is still to come. A lease to
// run out, a tick, and the rest for asking about every sign-in that fell due meanwhile.
const firstPassWithin = 15 * time.Minute

// Passes is where the last finished pass is read ([coord.IssuerChecks]).
type Passes interface {
	IssuerPass(ctx context.Context) (coord.IssuerPass, bool, error)
}

// WatchOptions builds a [Watch]. All but Now are required.
type WatchOptions struct {
	Passes Passes

	// Sessions and Grace are [Options]'s.
	Sessions func(ctx context.Context) ([]iamdomain.IssuerCheckedSession, bool, error)
	Grace    func() time.Duration

	// Fleet is the fleet's time, which ages a pass.
	Fleet fleettime.Clock

	// Now is nil for time.Now.
	Now func() time.Time
}

// Watch is one node's view of whether anybody still asks the issuer again: where the
// duty stops, its ends stop too, so every node judges the sessions by the last pass that
// finished. [Watch.Serve] is one caller's, the rest anybody's.
type Watch struct {
	o     WatchOptions
	began time.Time

	mu sync.Mutex
	// last is the last pass read, zero for none.
	last fleettime.Proved
	// judges is whether an old pass counts: once one was read that was recent, or that
	// was old past [firstPassWithin].
	judges bool
	// waiting is [Watch.Waiting].
	waiting int
}

// NewWatch builds the watch, whose [firstPassWithin] counts from here.
func NewWatch(o WatchOptions) (*Watch, error) {
	if o.Passes == nil || o.Sessions == nil || o.Grace == nil || o.Fleet.IsZero() {
		return nil, errors.New("issuercheck: watching the passes over the sign-ins needs where they are kept, " +
			"the sessions, the grace and the fleet's time")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Watch{o: o, began: o.Now()}, nil
}

// Serve reads the last pass every [Tick] until ctx ends.
func (w *Watch) Serve(ctx context.Context) {
	t := time.NewTicker(Tick)
	defer t.Stop()
	for {
		if err := w.Step(ctx); err != nil && ctx.Err() == nil {
			log.WarnContext(ctx, "issuer_pass_unread", "error", err.Error())
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Step is one tick: read the last pass, and count who waits for one that is late.
//
// A READ THAT FAILS LEAVES THE LAST ONE COUNTING, and never makes this node judge.
func (w *Watch) Step(ctx context.Context) error {
	pass, _, err := w.o.Passes.IssuerPass(ctx)
	w.mu.Lock()
	if err == nil {
		w.last = pass.Finished
		w.judges = w.judges || pass.Finished.Fresh(w.o.Fleet, coord.IssuerCheckEvery) ||
			w.o.Now().Sub(w.began) >= firstPassWithin
	}
	late := w.late(coord.IssuerCheckEvery)
	if !late {
		w.waiting = 0
	}
	w.mu.Unlock()
	if !late {
		return err
	}
	sessions, _, listed := w.o.Sessions(ctx)
	if listed != nil {
		return errors.Join(err, listed)
	}
	signIns := map[string]bool{}
	for _, s := range sessions {
		if s.Check.ID != "" && !s.Check.Since.Fresh(w.o.Fleet, coord.IssuerCheckEvery) {
			signIns[s.Check.ID] = true
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.waiting = len(signIns)
	return err
}

// late is whether no pass has finished within that long, as far as this node may judge.
// Under the lock.
func (w *Watch) late(within time.Duration) bool {
	return w.judges && !w.last.Fresh(w.o.Fleet, within)
}

// Unknown is whether nobody can say that the sign-in c names stands: it is older than
// the hour and the grace, and no pass has finished for as long. False for a session no
// issuer's sign-in opened.
func (w *Watch) Unknown(c session.IssuerCheck) bool {
	if c.IsZero() {
		return false
	}
	left := w.o.Grace() + coord.IssuerCheckEvery
	if c.Since.Fresh(w.o.Fleet, left) {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.late(left)
}

// Waiting is how many sign-ins no pass has gone through for over an hour, for `/health`
// and the alarm: zero while the passes come.
func (w *Watch) Waiting() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.waiting
}
