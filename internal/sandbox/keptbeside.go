package sandbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// besideKept goes on where the last launch the box turn left is tried for failed in it for
// err: with a new box beside it, once it is given back, so that one of the two runs at a
// time. THE COUNT ALONE NEVER DELETES A BOX: three launches fail as well on what every box
// would fail on, and only a job started in a new one tells the two apart
// ([Coordinator.dropBeside]). The launch ends for err where the box does not wait by then.
func (c *Coordinator) besideKept(ctx context.Context, req LaunchRequest, store KeptBoxes, turn string,
	err error) keptTake {

	ends := keptTake{err: err, waits: &keptWait{failed: maxKeptCuts}}
	waiting, end := c.whileWaiting(ctx, req)
	defer end()
	if c.settleReturn(waiting, turn, req.Held) != nil {
		return ends
	}
	r, found, readErr := recordOf(waiting, store, turn)
	switch {
	case readErr != nil || !found || r.naming():
		return ends
	case r.Gone != "": // NOT TO BE CLEARED, so it is lost whatever a new box does
		return keptTake{reason: r.Gone}
	case r.waiting() && r.Cut >= maxKeptCuts:
		return keptTake{reason: executorkeep.BoxUnstartable, beside: &r}
	}
	return ends
}

// errLeftInBox is a launch of this turn that died in the box after two others had failed
// there, for a box not given back in time.
var errLeftInBox = errors.New("sandbox: an earlier launch of this turn ended in the conversation's box, which could " +
	"not be given back yet")

// besideDead goes on beside r, tried as often as a box is, where the last launch to try it
// was this turn's own: one an engine died in left r taken, so it is given back first, as
// the box a launch fails in is; one that gave it back while this launch waited, it waits.
func (c *Coordinator) besideDead(ctx context.Context, m *Manager, req LaunchRequest, store KeptBoxes, turn string,
	r KeptBox) keptTake {

	release := req.holds.handOver(r.Box)
	if r.TakenBy == "" {
		release()
	} else {
		c.returnLater(ctx, m, r, cmp.Or(r.pod, r.Box), true, release)
	}
	return c.besideKept(ctx, req, store, turn, errLeftInBox)
}

// keptWait is what a failed launch says of the box it leaves waiting for its conversation,
// in the error its turn records and a person reads there.
type keptWait struct {
	// failed is how many launches in a row have failed in the box, this one the last, 0
	// for one that says nothing of it.
	failed int
	// both says a new box failed beside it as well.
	both bool
	// asks says the launch ended for nothing its conversation's sealed box is at fault for,
	// so its message waits for it ([ErrSealedWaits]), which turn left.
	asks bool
	turn string
}

// said is err with what becomes of the work in the box and of the next launch.
func (w *keptWait) said(err error) error {
	const kept = "the work not yet committed is kept in the conversation's box"
	switch {
	case w == nil || err == nil:
		return err
	case w.asks:
		return &SealedWaitError{Turn: w.turn,
			Err: fmt.Errorf("%w: %w; %s, which the next launch tries again", ErrSealedWaits, err, kept)}
	case w.both:
		return fmt.Errorf("%w; a new box failed as well, so %s, which the next launch tries again", err, kept)
	case w.failed == 0:
		return fmt.Errorf("%w; %s, which the next launch tries again", err, kept)
	case w.failed >= maxKeptCuts:
		return fmt.Errorf("%w; %s until a job starts in a new one, which the next launch makes", err, kept)
	}
	return fmt.Errorf("%w; %s, which the next launch tries again: this was failure %d of %d in it, and after the "+
		"last the turn goes on in a new box without that work, unless what failed is fixed first", err, kept,
		w.failed, maxKeptCuts)
}

// dropBeside deletes the kept box r a launch started a job beside, its run's row naming the
// new one by now: an engine that dies in between leaves r waiting for a turn that asks for
// no box of its turn any more, until its age ends it ([KeptBoxMaxAge]). One another launch
// took or changed since is left.
func (c *Coordinator) dropBeside(ctx context.Context, m *Manager, r *KeptBox) {
	if r == nil {
		return
	}
	release, free := c.boxClaims.try(r.Box, "")
	if !free {
		return
	}
	defer release()
	_, store := keeperAndRecordsIn(m, r.Placement)
	if store == nil {
		return
	}
	now, found, err := recordOf(ctx, store, r.Turn)
	if err != nil || !found || !now.asRead(*r) {
		log.WarnContext(ctx, "sandbox_kept_beside_left", "sandbox_id", r.Box, "kept_turn", r.Turn, "error", errText(err),
			"detail", "a new box took its place, and the kept one is not as this launch read it, so it is left alone")
		return
	}
	c.dropKept(ctx, m, now, executorkeep.BoxUnstartable)
}

// retryBeside gives the kept box this launch made a new one beside one more try, where the
// new box failed on something of its own as well: the fault is not the kept one's. A launch
// cut short, one whose cell did not answer, or one that could not be handed its credentials
// says nothing of either.
func (o *launchOpening) retryBeside(ctx context.Context, cause error) {
	if o.beside == nil {
		return
	}
	o.waits = &keptWait{failed: maxKeptCuts}
	if !o.fault || unasked(ctx, cause) || notHanded(cause) || o.c.launchOver(ctx, o.req) != nil {
		return
	}
	_, store := keeperAndRecordsIn(o.m, o.beside.Placement)
	if store == nil {
		return
	}
	o.waits = &keptWait{both: true}
	back := *o.beside
	back.Cut = maxKeptCuts - 1
	writing, done := detached(ctx)
	defer done()
	if err := store.Return(writing, *o.beside, back); err != nil {
		log.WarnContext(ctx, "sandbox_kept_beside_uncounted", "sandbox_id", back.Box, "kept_turn", back.Turn,
			"error", err.Error(), "detail", "the next launch makes a new box again before it tries the kept one")
		return
	}
	log.InfoContext(ctx, "sandbox_kept_tried_again", "sandbox_id", back.Box, "kept_turn", back.Turn,
		"detail", "a new box failed as well, so the next launch tries the kept one first")
}
