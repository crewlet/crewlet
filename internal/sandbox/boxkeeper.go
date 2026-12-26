package sandbox

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// # A box kept by its host while another node holds the seat
//
// THE BOX STEP OF A SETTLED ENDING IS ITS HOST'S, EVERY OTHER STEP THE SEAT'S HOLDER'S. Only the
// host reaches the box, and a seat may move in the minutes its home takes to read: the turn's
// uncommitted files, all that is at stake here, went with every such move. So the holder waits at
// the box step, holding the run's slot and its conversation alone, until the row says that the box
// is done with ([PendingRun.BoxDone]) and where it is kept ([PendingRun.BoxKeptOn]).

// BoxKeeper is the process of a box's host that makes its keep ([PendingRun.BoxKeeper]).
type BoxKeeper struct {
	Node string `json:"node"`
	// Boot is the process, as the node's presence names it: one that ended makes no keep.
	Boot string `json:"boot"`
	// At is when it last said so, on the runs bucket's clock.
	At coord.Stored[coord.InRuns] `json:"at,omitzero"`
}

const (
	// boxKeeperWait is how long a holder waits for a living host that says nothing of the keep:
	// twelve of the host's passes ([DefaultPollInterval]), each of which starts one it finds.
	boxKeeperWait = 3 * time.Minute
	// boxKeeperSilent is the age at which what a host said of its keep counts for nothing.
	boxKeeperSilent = 20 * time.Minute
	// boxHostLook is how often a holder looks: a few small reads, and at most this much added to
	// what the conversation's next message waits.
	boxHostLook = 10 * time.Second
)

// errHostKeeps is a settled ending whose box its host still has to decide on.
var errHostKeeps = errors.New("sandbox: the run's box is its host's to keep, which has not said yet that it did")

// BoxHost is what the fleet says of a node that hosts a box ([CoordinatorOptions.BoxHost]). The
// zero value is one that is gone: evicted, stopped, or known to nobody.
type BoxHost struct {
	// Boot is the process running its engine, "" where none does.
	Boot string
	// Returns says that the node is started again, however many of its starts failed.
	Returns bool
}

// hostWait is a holder's count of a living host that names no keeper, from the first answered look
// that found that process without one.
type hostWait struct {
	handle, process string
	since           time.Time
}

// waitsForHost reports whether run's box is another node's to keep, so that its ending waits here
// for what that node makes of it. Not for a box no node keeps, by what the row says.
func (c *Coordinator) waitsForHost(run PendingRun) bool {
	return c.boxHost != nil && run.KeepingBox() && !c.hosts(run) && c.continuesNoKept() == "" &&
		run.Capture != nil && run.Capture.State != CaptureRefused && !run.BoxSince.IsZero()
}

// awaitHost is one look at what run's host makes of its box: nil lets the box go, [errHostKeeps]
// waits. run is the row as just read. NO ANSWER DECIDES NOTHING, and starts the count over.
func (c *Coordinator) awaitHost(ctx context.Context, run PendingRun) error {
	// THE SESSION FIRST, as a keep's: nothing in the box acts as the seat meanwhile.
	if c.ended != nil {
		c.ended(run.TurnID)
	}
	readCtx, done := c.endingRead(ctx)
	defer done()
	now, err := c.pending.RunsNow(readCtx)
	if err != nil {
		c.forgetHostWait(run.TurnID)
		return fmt.Errorf("%w: the runs bucket's clock: %w", errHostKeeps, err)
	}
	host, err := c.boxHost(readCtx, run.LaunchNode)
	if err != nil {
		c.forgetHostWait(run.TurnID)
		return fmt.Errorf("%w: where node %s is: %w", errHostKeeps, run.LaunchNode, err)
	}
	var why string
	keeper := run.BoxKeeper
	switch {
	case run.BoxSince.StoodFor(now, KeptBoxMaxAge):
		why = "the box is past the age a box is continued in"
	case host.Boot == "" && host.Returns:
		c.forgetHostWait(run.TurnID)
		return fmt.Errorf("%w: node %s is starting again", errHostKeeps, run.LaunchNode)
	case host.Boot == "":
		why = "its node is gone, and the box with it"
	case keeper != nil && keeper.Boot == host.Boot && !keeper.At.StoodFor(now, boxKeeperSilent):
		c.forgetHostWait(run.TurnID)
		return fmt.Errorf("%w: node %s is at it", errHostKeeps, run.LaunchNode)
	case keeper != nil && keeper.Boot == host.Boot:
		why = fmt.Sprintf("its node has said nothing of the keep for %s", boxKeeperSilent)
	default:
		waited, first := c.hostWaited(run, host.Boot)
		if first {
			c.tellHost(ctx, run) // AT ONCE, not at its next pass
		}
		if waited < boxKeeperWait {
			return fmt.Errorf("%w: node %s has yet to begin", errHostKeeps, run.LaunchNode)
		}
		why = fmt.Sprintf("its node runs and did not begin to keep it within %s", boxKeeperWait)
	}
	c.forgetHostWait(run.TurnID)
	log.WarnContext(ctx, "sandbox_box_not_kept", "turn_id", run.TurnID, "sandbox_id", run.SandboxID,
		"node", run.LaunchNode, "detail", why+"; its conversation's next turn starts in a new one, without "+
			"what the turn left uncommitted")
	return nil
}

// hostWaited is how long run's holder has found the given process of its host naming no keeper, and
// whether this look is the first that did.
func (c *Coordinator) hostWaited(run PendingRun, process string) (waited time.Duration, first bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	w, on := c.hostWaits[run.TurnID]
	if !on || w.process != process {
		c.hostWaits[run.TurnID] = hostWait{handle: run.AgentHandle, process: process, since: c.now()}
		return 0, true
	}
	return c.now().Sub(w.since), false
}

func (c *Coordinator) forgetHostWait(turnID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.hostWaits, turnID)
}

// sayBoxDone records on run's row that its box is kept here, or let go, and answers run as the row
// has it then. A REFUSED MARK ISN'T YET ANOTHER'S: this call's own first try may have landed with its
// answer lost, so the row says who decided.
func (c *Coordinator) sayBoxDone(ctx context.Context, run PendingRun, kept bool) (PendingRun, error) {
	on := ""
	if kept {
		on = c.node
	}
	markCtx, markDone := c.endingCall(ctx)
	marked, err := c.pending.MarkBoxDone(markCtx, run.TurnID, run.Ending.ID, on)
	markDone()
	if err != nil {
		return run, err
	}
	if marked {
		run.BoxDone, run.BoxKeptOn = true, on
		return run, nil
	}
	readCtx, readDone := c.endingRead(ctx)
	row, found, err := c.pending.Get(readCtx, run.TurnID)
	readDone()
	switch {
	case err != nil:
		return run, err
	case found && row.Ending != nil && row.Ending.ID == run.Ending.ID && !row.BoxDone:
		return run, errors.New("the row took no mark, and says of none")
	case found && row.Ending != nil && row.Ending.ID == run.Ending.ID:
		run.BoxDone, run.BoxKeptOn = true, row.BoxKeptOn
		return run, nil
	}
	run.BoxDone, run.BoxKeptOn = true, on
	return run, nil
}
