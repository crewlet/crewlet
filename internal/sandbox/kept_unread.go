package sandbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// A LAUNCH WAITS FOR ONE CLUSTER, ONCE. The home a conversation's last turn
// left is looked for twice: as the launch's lead is written
// ([Coordinator.KeptBoxOf]), which says whether the run may find it, and by the
// launch, which takes it. Where the API holding it does not answer, only the
// cell the launch would take is asked again, and a lead whose wait ran out ends
// the launch ([keptTake].err), so the start waits once.

// HomeReader is who a turn's home is looked for on behalf of.
type HomeReader struct {
	// Cells are the cells its launch can land in, the one it would take now
	// first: that one is asked again while its API is away, every other once,
	// and a cell outside them never, since no launch of the seat takes a home
	// there.
	Cells []Placement
	// Fence and Draining are its launch's own, which that wait asks whether it
	// is over ([Coordinator.waitOver]). No turn: a stop is decided on a run, and
	// the lead is read before its launch has one.
	Fence    func() error
	Draining func() error
}

// launch is by's launch, as far as a wait asks of one.
func (by HomeReader) launch() LaunchRequest {
	return LaunchRequest{Fence: by.Fence, Draining: by.Draining}
}

// HomeUnread is a home whose cell did not say whether it holds one: not known,
// which a launch may not read as none.
type HomeUnread struct {
	// Waited says the cell was asked for as long as a take asks it.
	Waited bool
	// Err is what the cell answered, or why the wait for it was ended.
	Err error
}

func (u *HomeUnread) Error() string {
	return fmt.Sprintf("the home could not be looked for: %v", u.Err)
}

func (u *HomeUnread) Unwrap() error { return u.Err }

// keptWaitEvery is how often a wait for a home asks whether it is over: a
// person's stop reaches the turn within a second, and each ask reads this
// node's memory.
const keptWaitEvery = time.Second

// waitOver is why the wait of req's launch for a cluster is over, nil while it
// is not: the launch's own end, or its node draining. A DRAIN ENDS IT though no
// fence closes on one, since it waits for every running turn and has no limit of
// its own, so the host's cutoff would meet a turn that did nothing but wait; its
// trigger goes to the seat's next node.
func (c *Coordinator) waitOver(ctx context.Context, req LaunchRequest) error {
	if err := c.runOver(ctx, req); err != nil {
		return err
	}
	if req.Draining != nil {
		return req.Draining()
	}
	return nil
}

// runOver is why the launch of req goes no further, nil while it may: a stop
// decided on its run, which stands though the seat was resumed since and its
// fence is open again; its fence; or its caller's end.
func (c *Coordinator) runOver(ctx context.Context, req LaunchRequest) error {
	c.mu.Lock()
	_, stopped := c.launchStops[req.Turn.TurnID]
	c.mu.Unlock()
	if stopped {
		return fmt.Errorf("sandbox: a person stopped the run before its box was made: %w", ErrRunEnding)
	}
	return cmp.Or(req.fenced(), ctx.Err())
}

// whileWaiting is ctx, ended with [Coordinator.waitOver]'s answer as its cause
// once the wait of req's launch is over. The turn's context ends for neither a
// stop, a seat that moved nor a drain, so a wait that asked nothing would hold
// each for its whole length.
func (c *Coordinator) whileWaiting(ctx context.Context, req LaunchRequest) (context.Context, func()) {
	ctx, end := context.WithCancelCause(ctx)
	go func() {
		tick := time.NewTicker(keptWaitEvery)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if why := c.waitOver(ctx, req); why != nil {
					end(why)
					return
				}
			}
		}
	}()
	return ctx, func() { end(context.Canceled) }
}

// askedUntil is err, a home's cell not answering under ctx
// ([Coordinator.whileWaiting]). A WAIT SOMETHING ENDED IS THAT END, a call its
// caller gave up on ([context.Canceled]), and never the cluster's failure:
// marked as one, a person's stop or a drain would be told as an outage.
func askedUntil(ctx context.Context, err error) error {
	why := context.Cause(ctx)
	if err == nil || errors.Is(ctx.Err(), why) {
		return err // nothing ended it, or its caller's own end
	}
	return fmt.Errorf("the wait for it was ended: %w (%w: %v)", why, ctx.Err(), err)
}

// homeLeft is the record of the home turn left in a cell keeping its own
// records, as by reads it: from the cell by's launch takes, then the others it
// can land in, then the rest, so no other cell's silence hides that one's answer.
func (c *Coordinator) homeLeft(ctx context.Context, m *Manager, turn string, by HomeReader) (KeptBox, bool, error) {
	cells := slices.Concat(by.Cells, m.Placements())
	for at, placement := range cells {
		own, ok := keeperIn(m, placement).(selfRecording)
		if !ok || slices.Index(cells, placement) < at {
			continue
		}
		if r, found, err := c.homeOf(ctx, own, placement, at, turn, by); err != nil || found {
			return r, found, err
		}
	}
	return KeptBox{}, false, nil
}

// homeOf is the record of the home turn left in the cell own at placement, by's
// at-th, or past its cells where by's launch does not run in it.
func (c *Coordinator) homeOf(ctx context.Context, own selfRecording, placement Placement, at int, turn string,
	by HomeReader) (KeptBox, bool, error) {

	if at >= len(by.Cells) {
		loss, err := elsewhereLoss(ctx, own, turn)
		return KeptBox{Turn: turn, Placement: placement, Gone: loss}, loss != "", err
	}
	store, asking, end := own.KeptRecords(), ctx, func() {}
	if at == 0 {
		store = own.TakeRecords()
		asking, end = c.whileWaiting(ctx, by.launch())
	}
	defer end()
	r, found, err := recordOf(asking, store, turn)
	if unasked(asking, err) {
		return KeptBox{}, false, &HomeUnread{Waited: at == 0, Err: askedUntil(asking, err)}
	}
	if err != nil || found {
		return r, found, err
	}
	loss, err := own.KeptLoss(ctx, turn)
	return KeptBox{Turn: turn, Placement: placement, Gone: loss}, loss != "", err
}

// elsewhereLoss is why no launch outside the cell own takes the home turn left
// there, "" where it left none. NOT ASKED OF THE CELL, whose silence is nothing
// to a launch that runs elsewhere: the store's record says a home was left, and
// `gone` is what it says until a reason does ([kubeClaims.noteKept]), so the
// home may well wait. The launch is what no longer fits it.
func elsewhereLoss(ctx context.Context, own selfRecording, turn string) (executorkeep.BoxLoss, error) {
	loss, err := own.KeptLoss(ctx, turn)
	if loss == executorkeep.BoxGone {
		loss = executorkeep.BoxMismatch
	}
	return loss, err
}

// otherCellsLoss is [elsewhereLoss] over every cell of m but placement.
func (c *Coordinator) otherCellsLoss(ctx context.Context, m *Manager, placement Placement,
	turn string) (executorkeep.BoxLoss, error) {

	for _, p := range m.Placements() {
		own, ok := keeperIn(m, p).(selfRecording)
		if !ok || p == placement {
			continue
		}
		if loss, err := elsewhereLoss(ctx, own, turn); err != nil || loss != "" {
			return loss, err
		}
	}
	return "", nil
}
