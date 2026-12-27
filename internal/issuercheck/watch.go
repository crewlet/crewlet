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

// sleptFor is how long after its last look a node has been asleep, or its clock was set:
// it starts over ([firstPassWithin]). Far above what a look takes, which comes every
// [Tick], and far enough below the hour that a pass which was young when a shorter sleep
// began is not an hour old after it.
const sleptFor = 10 * time.Minute

// lookWithin bounds one look, or one that hangs would read as a sleep, and the node would
// judge nobody. Its requests are each bounded, not how many a listing makes.
const lookWithin = sleptFor / 2

// answersFrom is how old the last pass is when a node starts to read whom the issuer has
// confirmed since: half of the hour, so it knows before the first session is judged.
const answersFrom = coord.IssuerCheckEvery / 2

// Passes is where the last finished pass is read, and the answers since
// ([coord.IssuerChecks]).
type Passes interface {
	IssuerPass(ctx context.Context) (coord.IssuerPass, bool, error)
	ListIssuerChecks(ctx context.Context) ([]coord.IssuerCheck, error)
}

// WatchOptions builds a [Watch]. All but Now are required.
type WatchOptions struct {
	Passes Passes

	// Sessions and Grace are [Options]'s.
	Sessions func(ctx context.Context) ([]iamdomain.IssuerCheckedSession, bool, error)
	Grace    func() time.Duration

	// Recheck decides every open connection again. Called after each look that holds a
	// live session back ([Watch.Unknown]) or can't tell, since nothing else asks about a
	// connection that is open already.
	Recheck func()

	// Fleet is the fleet's time, which ages a pass.
	Fleet fleettime.Clock

	// Now is nil for time.Now.
	Now func() time.Time
}

// Watch is one node's view of whether anybody still asks the issuer again, by which it
// judges the sessions: by the last pass that finished, and by what the issuer has
// answered since. [Watch.Serve] is one caller's, the rest anybody's.
type Watch struct {
	o WatchOptions

	mu sync.Mutex
	// began is when this node started, or woke, and stepped when it last looked.
	began, stepped time.Time
	// last is the last pass read, zero for none.
	last fleettime.Proved
	// read is whether the store was ever read, and judges whether an old pass counts:
	// once a recent one was read, or [firstPassWithin] is over.
	read, judges bool
	// answered is [Watch.answers] as read beside last, nil where last is recent.
	answered map[string]fleettime.Proved
	// waiting is [Watch.Waiting], and holds whether the last look held a session back.
	waiting int
	holds   bool
}

// NewWatch builds the watch, whose [firstPassWithin] counts from here.
func NewWatch(o WatchOptions) (*Watch, error) {
	if o.Passes == nil || o.Sessions == nil || o.Grace == nil || o.Recheck == nil || o.Fleet.IsZero() {
		return nil, errors.New("issuercheck: watching the passes over the sign-ins needs where they are kept, " +
			"the sessions, the grace, what decides the open connections again and the fleet's time")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	// THE WALL CLOCK ALONE: the monotonic reading stands still while a machine sleeps.
	clock := o.Now
	o.Now = func() time.Time { return clock().Round(0) }
	now := o.Now()
	return &Watch{o: o, began: now, stepped: now}, nil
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

// Step is one tick: a look at the last pass, and the open connections decided again
// where it holds a session back.
func (w *Watch) Step(ctx context.Context) error {
	looking, done := context.WithTimeout(ctx, lookWithin)
	err := w.look(looking)
	done()
	w.mu.Lock()
	holds := w.holds
	w.mu.Unlock()
	if holds {
		w.o.Recheck()
	}
	return err
}

// look reads the last pass and, where it is late, whom the issuer has confirmed since,
// and counts who waits.
//
// A READ THAT FAILS LEAVES THE LAST ONE COUNTING, after a sleep too. A node that has read
// none judges nobody.
func (w *Watch) look(ctx context.Context) error {
	w.mu.Lock()
	if w.slept() {
		w.began, w.judges = w.o.Now(), false
	}
	w.stepped = w.o.Now()
	w.mu.Unlock()
	pass, _, err := w.o.Passes.IssuerPass(ctx)
	var answered map[string]fleettime.Proved
	if err == nil && !pass.Finished.Fresh(w.o.Fleet, answersFrom) {
		answered, err = w.answers(ctx)
	}
	w.mu.Lock()
	if err == nil {
		w.last, w.answered, w.read = pass.Finished, answered, true
		w.judges = w.judges || pass.Finished.Fresh(w.o.Fleet, coord.IssuerCheckEvery)
	}
	w.judges = w.judges || w.read && w.o.Now().Sub(w.began) >= firstPassWithin
	late := w.late(coord.IssuerCheckEvery)
	if !late {
		w.waiting, w.holds = 0, false
	}
	w.mu.Unlock()
	if !late {
		return err
	}
	sessions, whole, listed := w.o.Sessions(ctx)
	left := w.o.Grace() + coord.IssuerCheckEvery
	w.mu.Lock()
	defer w.mu.Unlock()
	// A CONNECTION'S SESSION MAY BE MISSING FROM THESE ROWS, checked on another node:
	// rows that don't vouch for that say nothing about it.
	unknown, signIns := listed != nil || !whole, map[string]bool{}
	for _, s := range sessions {
		if s.Check.ID != "" && !w.confirmed(s.Check, coord.IssuerCheckEvery) {
			signIns[s.Check.ID] = true
			unknown = unknown || !w.confirmed(s.Check, left)
		}
	}
	w.holds = unknown && w.late(left)
	if listed == nil {
		w.waiting = len(signIns)
	}
	return errors.Join(err, listed)
}

// late is whether no pass has finished within that long, as far as this node may judge:
// not from its waking to its next look. Under the lock.
func (w *Watch) late(within time.Duration) bool {
	return w.judges && !w.slept() && !w.last.Fresh(w.o.Fleet, within)
}

// slept is whether this node's last look is [sleptFor] ago, or still to come: its clock
// was set back. Under the lock.
func (w *Watch) slept() bool {
	ago := w.o.Now().Sub(w.stepped)
	return ago >= sleptFor || ago < 0
}

// answers is when the issuer last confirmed each sign-in, by its id.
func (w *Watch) answers(ctx context.Context) (map[string]fleettime.Proved, error) {
	checks, err := w.o.Passes.ListIssuerChecks(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]fleettime.Proved, len(checks))
	for _, c := range checks {
		out[c.ID.String()] = c.Answered
	}
	return out, nil
}

// confirmed is whether the sign-in c names is younger than within, or the issuer has
// confirmed it since then. Under the lock.
func (w *Watch) confirmed(c session.IssuerCheck, within time.Duration) bool {
	return c.Since.Fresh(w.o.Fleet, within) || w.answered[c.ID].Fresh(w.o.Fleet, within)
}

// Unknown is whether nobody can say that the sign-in c names stands: no pass has
// finished for the hour and the grace, and the issuer hasn't confirmed it for as long.
// THE ANSWER COUNTS BESIDE THE PASS, which a silent issuer can hold open for hours over
// others. False for a session no issuer's sign-in opened.
func (w *Watch) Unknown(c session.IssuerCheck) bool {
	if c.IsZero() {
		return false
	}
	left := w.o.Grace() + coord.IssuerCheckEvery
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.late(left) && !w.confirmed(c, left)
}

// Waiting is how many sign-ins the issuer hasn't confirmed for over an hour, while no
// pass has finished for as long: zero while the passes come. For `/health` and the alarm.
func (w *Watch) Waiting() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.waiting
}
