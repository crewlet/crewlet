package sandbox

import (
	"context"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// besideKept goes on where the last launch the box turn left is tried for failed in it for
// err: with a new box beside it, once it is given back, so that one of the two runs at a
// time. THE COUNT ALONE NEVER DELETES A BOX: three launches fail as well on what every box
// would fail on, and only a job started in a new one tells the two apart
// ([Coordinator.dropBeside]). The launch ends for err where the box does not wait by then.
func (c *Coordinator) besideKept(ctx context.Context, req LaunchRequest, store KeptBoxes, turn string,
	err error) keptTake {

	waiting, end := c.whileWaiting(ctx, req)
	defer end()
	if c.settleReturn(waiting, turn, req.Held) != nil {
		return keptTake{err: err}
	}
	r, found, readErr := recordOf(waiting, store, turn)
	switch {
	case readErr != nil || !found:
		return keptTake{err: err}
	case r.Gone != "": // NOT TO BE CLEARED, so it is lost whatever a new box does
		return keptTake{reason: r.Gone}
	case r.waiting() && r.Cut >= maxKeptCuts:
		return keptTake{reason: executorkeep.BoxUnstartable, beside: &r}
	}
	return keptTake{err: err}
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
	if err != nil || !found || !now.waiting() || !now.asRead(*r) {
		log.WarnContext(ctx, "sandbox_kept_beside_left", "sandbox_id", r.Box, "kept_turn", r.Turn, "error", errText(err),
			"detail", "a new box took its place, and the kept one is not as this launch read it, so it is left alone")
		return
	}
	c.dropKept(ctx, m, now, executorkeep.BoxUnstartable)
}

// retryBeside gives the kept box this launch made a new one beside one more try, where the
// new box failed on something of its own as well: the fault is not the kept one's. A launch
// cut short, or one whose cell did not answer, says nothing of either.
func (o *launchOpening) retryBeside(ctx context.Context, cause error) {
	if o.beside == nil || !o.fault || unasked(ctx, cause) || o.c.launchOver(ctx, o.req) != nil {
		return
	}
	_, store := keeperAndRecordsIn(o.m, o.beside.Placement)
	if store == nil {
		return
	}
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
