package engine

import (
	"context"
	"errors"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// clearing is one pass of the cleanups that drop what is kept of a seat, model
// or server next no longer has ([Engine.clearRemoved]). Each asks it, before it
// looks for anything to delete, whether next is the company the fleet is
// pointed at.
//
// THE FIRST NO ENDS THE PASS, and so does the first listing or delete the
// coordination store doesn't answer: while its stream has no leader, each read
// waits for up to five seconds, and asking again for every cleanup held an
// apply for close to a minute (crewlet/crewlet#4572). A YES IS ASKED FOR AGAIN
// by each, since the pointer can move between two of them, and a seat the newer
// company added would lose what a person just gave it.
type clearing struct {
	next *Company
	// fleet is [Engine.fleetCompany].
	fleet func(context.Context, *Company) error
	// no is what ended the pass, nil while nothing has.
	no error
	// retryIn is how long the next try waits, where there is to be one.
	retryIn time.Duration
}

// clearAgainIn is how long the cleanups wait after a store other than the
// pointer's didn't answer, which no tick reads for itself. TWO MINUTES: a listing
// of a bucket without a leader waits for up to five seconds, with the
// reconciler's tick held and a new activation with it. At every tick that is a
// quarter of its time, for deletes nothing waits for; so it is a twenty-fifth. A
// shorter limit on the listing would hold it less, but one that is merely slow
// would then never come through.
const clearAgainIn = 2 * time.Minute

// clearing is a pass over what next removed.
func (e *Engine) clearing(next *Company) *clearing {
	return &clearing{next: next, fleet: e.fleetCompany}
}

// current is whether next is the fleet's company now.
func (c *clearing) current(ctx context.Context) bool {
	c.no = c.fleet(ctx, c.next)
	return c.no == nil
}

// unanswered is whether err, of a cleanup's own listing or delete, is the
// store's silence, which ends the pass. Any other failure is the cleanup's own
// to log, and the cleanups after it go on.
func (c *clearing) unanswered(err error) bool {
	if !errors.Is(err, coord.ErrUnavailable) {
		return false
	}
	c.no, c.retryIn = err, clearAgainIn
	return true
}

// clearRemoved drops the state keyed on a seat, model or server next no longer
// has, so a handle or a name used again starts with none of it, and lifts the
// pauses whose cause next changed.
//
// WHERE THE STORE DIDN'T ANSWER run keeps the step pending ([pendingStep]), and
// all thirteen run again. Each deletes at the version it read, but for a seat's
// box readings and uses, which its next box measures anew. Where next ISN'T THE
// FLEET'S COMPANY, or nothing is activated, nothing stays pending: the apply
// that catches this node up brings its own.
func (e *Engine) clearRemoved(ctx context.Context, next *Company, run *followRun) {
	pass := e.clearing(next)
	for _, clear := range []func(context.Context, *clearing){
		e.clearRemovedSeatPauses,
		e.liftChangedFailurePauses,
		e.clearRemovedConversationHolds,
		e.clearRemovedBoxReadings,
		e.clearRemovedBoxUses,
		e.clearRemovedSeatReviews,
		e.clearRemovedModelRetries,
		e.clearRemovedMCPRestarts,
		e.clearRemovedMCPChecks,
		e.clearRemovedSSHTests,
		e.clearRemovedModelChecks,
		e.clearRemovedDeviceSignIns,
		e.clearRemovedRepoConfigTrusts,
	} {
		if clear(ctx, pass); pass.no != nil {
			break
		}
	}
	switch {
	case pass.no == nil:
	case errors.Is(pass.no, coord.ErrUnavailable):
		run.unheard(pass.no, pass.retryIn)
	default:
		log.DebugContext(ctx, "removed_state_not_cleared", "reason", pass.no.Error(),
			"detail", "what is kept of a removed seat, model or server is cleared by the company the "+
				"fleet is pointed at, and this one is not it")
	}
}
