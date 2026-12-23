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
// the launch ([keptTake].err) rather than have it wait as long again.

// HomeReader is who a turn's home is looked for on behalf of.
type HomeReader struct {
	// Cells are the cells its launch can land in, the one it would take now
	// first: that one is asked again while its API is away, every other once,
	// and a cell outside them never, since no launch of the seat takes a home
	// there.
	Cells []Placement
	// Turn, Fence and Draining are its launch's own, which that wait asks
	// whether it is over ([Coordinator.waitOver]).
	Turn     string
	Fence    func() error
	Draining func() error
}

// launch is by's launch, as far as a wait asks of one.
func (by HomeReader) launch() LaunchRequest {
	return LaunchRequest{Turn: TurnRef{TurnID: by.Turn}, Fence: by.Fence, Draining: by.Draining}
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
	if err := cmp.Or(req.fenced(), ctx.Err()); err != nil {
		return err
	}
	if req.Draining != nil {
		return req.Draining()
	}
	return nil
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
// ([Coordinator.whileWaiting]), with why the wait was ended where something
// ended it: still a cluster that did not answer, whichever call the end cut
// short.
func askedUntil(ctx context.Context, err error) error {
	why := context.Cause(ctx)
	if err == nil || errors.Is(ctx.Err(), why) {
		return err // nothing ended it, or its caller's own end
	}
	return Because(WhyProviderUnavailable, fmt.Errorf("the wait for it was ended: %w (%w)", why, err))
}

// homeOf is the record of the home turn left in the cell own at placement, as
// by reads it.
func (c *Coordinator) homeOf(ctx context.Context, own selfRecording, placement Placement, turn string,
	by HomeReader) (KeptBox, bool, error) {

	at := slices.Index(by.Cells, placement)
	if at < 0 {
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
