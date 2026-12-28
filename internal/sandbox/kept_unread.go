package sandbox

import (
	"context"
	"fmt"
	"slices"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// A LAUNCH WAITS FOR ONE CLUSTER, ONCE. The home a conversation's last turn
// left is looked for twice: as the launch's lead is written
// ([Coordinator.KeptBoxOf]), which says whether the run may find it, and by the
// launch, which takes it. Where the API holding it does not answer, only the
// cell the launch would take is asked again, and a lead whose wait ran out ends
// the launch ([Coordinator.lostAtLead]), so the start waits once.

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
	// Held is its launch's too ([LaunchRequest.Held]).
	Held *HeldWait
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
	// Over says the launch itself was over as its lead waited, for a box on any cell: it
	// makes none, and the box waits for its message's next turn.
	Over bool
	// Sealed says it could not be told whether the box can move here: the executor log did
	// not say whether it names it sealed, or the node keeping it could not be asked. No cell
	// can say either.
	Sealed bool
	// Err is what the cell answered, or why the wait for it was ended.
	Err error
}

func (u *HomeUnread) Error() string {
	if u.Sealed {
		return fmt.Sprintf("the box could not be looked for: %v", u.Err)
	}
	return fmt.Sprintf("the home could not be looked for: %v", u.Err)
}

func (u *HomeUnread) Unwrap() error { return u.Err }

// lostAtLead ends req's launch where its lead waited for the home it would take and
// was not told of it ([HomeUnread.Waited]), waiting as long again only holding the turn
// twice as long, or by the log for a box sealed to move ([HomeUnread.Sealed]), or where it
// was over by then ([HomeUnread.Over]); nil for any other. Asked by [Coordinator.Launch]
// before it reads what its box is given, which nobody would use.
func (c *Coordinator) lostAtLead(ctx context.Context, m *Manager, req LaunchRequest, opened PendingRun) error {
	want := req.Session
	if hostRecordsIn(m) == nil || want == nil || !want.Base || want.HomeUnread == nil {
		return nil
	}
	if want.HomeUnread.Over {
		return c.homeUnread(ctx, req, want.HomeUnread).err
	}
	keeper := keeperIn(m, req.Spec.Placement)
	if want.HomeUnread.Sealed {
		if want.Unmoved != "" || c.kept.archives == nil || !c.takesLeft(keeper, opened) ||
			opened.Base == nil || opened.Base.Session == nil {
			return nil
		}
		if _, off, _ := c.kept.archives.Sealing(ctx); off != "" {
			return nil // RESTORED BY NONE, wherever the log names it; not known is not off
		}
		unread := c.sealedUnread(ctx, req, opened.Base.Session.Turn, want.HomeUnread)
		return unread.waits.said(unread.err)
	}
	if !want.HomeUnread.Waited {
		return nil
	}
	if !c.takesLeft(keeper, opened) || recordsHome(keeper, opened) == nil {
		return nil
	}
	return c.homeUnread(ctx, req, want.HomeUnread).err
}

// homeLeft is the record of the home turn left in a cell keeping its own
// records, as by reads it: from the cell by's launch takes, then the others it
// can land in, then the rest, so no other cell's silence hides that one's answer.
func (c *Coordinator) homeLeft(ctx context.Context, m *Manager, turn string, by HomeReader) (KeptBox, bool, error) {
	cells := slices.Concat(by.Cells, m.Placements())
	for at, placement := range cells {
		own, ok := keeperIn(m, placement).(SelfRecording)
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
func (c *Coordinator) homeOf(ctx context.Context, own SelfRecording, placement Placement, at int, turn string,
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
		return KeptBox{}, false, &HomeUnread{Waited: at == 0, Err: waitedUntil(asking, err)}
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
func elsewhereLoss(ctx context.Context, own SelfRecording, turn string) (executorkeep.BoxLoss, error) {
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
		own, ok := keeperIn(m, p).(SelfRecording)
		if !ok || p == placement {
			continue
		}
		if loss, err := elsewhereLoss(ctx, own, turn); err != nil || loss != "" {
			return loss, err
		}
	}
	return "", nil
}
