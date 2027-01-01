package sandbox

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// A turn's park is the one write that opens its run to the poll, and only the
// parking turn's frame has the state it carries. One the coordination store did
// not answer is kept here and made again until the store does, so the frame may
// end: ended with it, the run was lost to a store silent for seconds, or, its
// ending refused as well, stayed launching for good. WITH NO LIMIT OF TRIES, since
// the job works meanwhile, and OUTSIDE THE SEAT'S INBOX HOLD: the launching run
// already holds its slot. In this node's memory alone, so a node that stops tries
// once more before it lets the seat go ([Coordinator.LastParks]), and the next
// holder ends a run still launching as lost ([Coordinator.RecoverSeat]).

// Park is a turn's park as its frame hands it over ([Coordinator.Park]).
type Park struct {
	Turn, Handle string
	Suspension   Suspension

	// Late is told what a park answered [ParkOwed] came to, on the coordinator's
	// own goroutine, and again on the hand-back's spacing until it answers nil: an
	// error is a turn whose messages could not be settled yet. ctx is the try's, and
	// bounds it: a seat being released waits no longer than [lastParkBudget]. Never
	// told where the seat was released first, whose inbox hands those messages back.
	Late func(ctx context.Context, end ParkEnd, cause error) error
}

// ParkEnd is what a park came to.
type ParkEnd string

const (
	// ParkLanded is a park on the run's row: the poll resumes the turn.
	ParkLanded ParkEnd = "landed"
	// ParkOwed is one the store did not answer: this node makes it again.
	ParkOwed ParkEnd = "owed"
	// ParkDeclined is one whose run was ended, or is over, under its launch.
	ParkDeclined ParkEnd = "declined"
	// ParkLeft is one whose run another launch or a newer lease has: nothing
	// about it is this frame's to settle.
	ParkLeft ParkEnd = "left"
	// ParkRefused is one no retry lands: the row cannot take its state.
	ParkRefused ParkEnd = "refused"
)

// ParkEnds is the closed set.
var ParkEnds = []ParkEnd{ParkLanded, ParkOwed, ParkDeclined, ParkLeft, ParkRefused}

// Valid reports whether e is one of [ParkEnds].
func (e ParkEnd) Valid() bool { return slices.Contains(ParkEnds, e) }

// lastParkBudget bounds [Coordinator.LastParks], beside what its caller's context
// leaves: FIVE SECONDS, like [resumeCarryRecordBudget]. A healthy store takes the
// row in milliseconds, and one silent for five is in an outage the seat's release
// does not wait out.
const lastParkBudget = 5 * time.Second

// owedPark is a park this node makes again. Its fields are the coordinator's
// lock's.
type owedPark struct {
	Park
	since time.Time
	tries int
	// end and cause are what the park came to, "" while the store has not said:
	// known, only its frame is still to settle it ([Park.Late]).
	end   ParkEnd
	cause error
	// stop cancels the armed try ([CoordinatorOptions.After]'s contract), nil
	// where none is; trying is closed as the one under way ends, nil between.
	stop   func() bool
	trying chan struct{}
}

// Park writes a turn's parked state onto its run ([PendingStore.MarkSuspended]),
// and keeps the write where the store did not answer it. cause is why, of an end
// that is [ParkOwed] or [ParkRefused]; of one [ParkLeft] it is [ErrSeatNotHeld] where a
// newer lease has the seat, the store's own error where this coordinator has stopped
// and makes no try again, and nil where another launch has the run.
func (c *Coordinator) Park(ctx context.Context, p Park) (end ParkEnd, cause error) {
	end, cause = c.tryPark(ctx, p)
	if end != ParkOwed {
		return end, cause
	}
	owed := &owedPark{Park: p, since: c.now(), tries: 1}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ParkLeft, cause
	}
	c.parks[p.Suspension.Launch] = owed
	delay := c.armParkLocked(owed)
	c.mu.Unlock()
	log.WarnContext(ctx, "sandbox_park_owed", "turn_id", p.Turn, "agent", p.Handle,
		"launch_id", p.Suspension.Launch, "retry_in_s", delay.Seconds(), "error", cause.Error(),
		"detail", "the coordination store did not answer the write that parks the turn on its run; the "+
			"executor works on, the run reads as launching, and this node writes the park again until "+
			"the store answers")
	return ParkOwed, cause
}

// tryPark makes a park's write once. A DECLINED ONE IS READ BACK: a write whose
// answer was lost may have landed, and the row then says so. WHAT FAILS THE SAME WAY
// EACH TIME IS REFUSED, never owed: kept, it would leave the run launching for good.
// A row this build cannot DECODE stays owed: nobody here can say what it holds, and
// one that can, a newer build, may hold the seat next.
func (c *Coordinator) tryPark(ctx context.Context, p Park) (ParkEnd, error) {
	writeCtx, written := c.rowContext(ctx, discardGrace)
	defer written()
	landed, err := c.pending.MarkSuspended(writeCtx, p.Turn, p.Suspension)
	switch {
	case err == nil && landed:
		return ParkLanded, nil
	case errors.Is(err, ErrSeatNotHeld):
		return ParkLeft, err
	case p.Suspension.Launch == "", errors.Is(err, ErrStateTooLarge), errors.Is(err, ErrRunUnencodable),
		errors.Is(err, coord.ErrValueTooLarge):
		return ParkRefused, err
	case err != nil && !errors.Is(err, ErrRunEnding):
		// UNKNOWN, whatever else it is ([coord.ErrUnavailable]).
		return ParkOwed, err
	}
	readCtx, read := c.rowReadContext(ctx, discardGrace)
	defer read()
	run, found, err := c.pending.Get(readCtx, p.Turn)
	switch {
	case err != nil:
		return ParkOwed, err
	case !found:
		return ParkDeclined, nil
	case run.LaunchID != p.Suspension.Launch:
		return ParkLeft, nil
	case len(run.ExecuteState) > 0:
		return ParkLanded, nil
	}
	return ParkDeclined, nil
}

// armParkLocked arms p's next try on the hand-back's spacing
// ([answerRetryDelay]) and says how long that is. The caller holds c.mu.
func (c *Coordinator) armParkLocked(p *owedPark) time.Duration {
	delay := answerRetryDelay(p.tries)
	c.armParkAfterLocked(p, delay)
	return delay
}

func (c *Coordinator) armParkAfterLocked(p *owedPark, delay time.Duration) {
	if c.closed {
		return
	}
	c.unarmParkLocked(p)
	c.inflight.Add(1)
	p.stop = c.after(delay, func() {
		defer c.inflight.Done()
		c.retryPark(c.life, p, false)
	})
}

func (c *Coordinator) unarmParkLocked(p *owedPark) {
	if p.stop != nil && p.stop() {
		c.inflight.Done()
	}
	p.stop = nil
}

// retryPark makes an owed park again, where it is still owed, and has its frame
// settle what it came to, which is kept and tried again as the write is until the
// frame has. One try at a time: another under way is waited out within ctx, where
// wait says so, and left to it otherwise.
func (c *Coordinator) retryPark(ctx context.Context, p *owedPark, wait bool) {
	c.mu.Lock()
	for p.trying != nil && c.owedLocked(p) {
		under := p.trying
		c.mu.Unlock()
		if !wait {
			return
		}
		select {
		case <-under:
		case <-ctx.Done():
			return
		}
		c.mu.Lock()
	}
	if !c.owedLocked(p) || ctx.Err() != nil {
		c.mu.Unlock()
		return
	}
	c.unarmParkLocked(p)
	under := make(chan struct{})
	p.trying = under
	c.mu.Unlock()

	settled := c.makePark(ctx, p)

	c.mu.Lock()
	defer c.mu.Unlock()
	p.trying = nil
	close(under)
	p.tries++
	switch {
	case !c.owedLocked(p):
	case settled:
		delete(c.parks, p.Suspension.Launch)
	default:
		c.armParkLocked(p)
	}
}

// makePark is one try of an owed park: its write, until the store says what it came
// to, then its frame's settling of that. It reports whether nothing of it is owed any
// more. A park the seat's release dropped meanwhile is told to nobody.
func (c *Coordinator) makePark(ctx context.Context, p *owedPark) (settled bool) {
	c.mu.Lock()
	end, cause := p.end, p.cause
	c.mu.Unlock()
	if end == "" {
		end, cause = c.tryPark(ctx, p.Park)
		if end == ParkOwed {
			return false
		}
		c.mu.Lock()
		p.end, p.cause = end, cause
		owed, tries := c.owedLocked(p), p.tries+1
		c.mu.Unlock()
		if !owed {
			return true
		}
		args := []any{"turn_id", p.Turn, "agent", p.Handle, "launch_id", p.Suspension.Launch,
			"end", string(end), "tries", tries, "owed_s", c.now().Sub(p.since).Seconds()}
		if cause != nil {
			args = append(args, "error", cause.Error())
		}
		log.InfoContext(ctx, "sandbox_park_settled", args...)
	}
	if p.Late == nil {
		return true
	}
	if err := p.Late(ctx, end, cause); err != nil {
		log.WarnContext(ctx, "sandbox_park_messages_owed", "turn_id", p.Turn, "agent", p.Handle,
			"end", string(end), "error", err.Error(),
			"detail", "the turn's park is answered, and the messages it was started for could not be settled; "+
				"they wait aside and this node tries again")
		return false
	}
	return true
}

// owedLocked reports whether p is still owed. The caller holds c.mu.
func (c *Coordinator) owedLocked(p *owedPark) bool { return c.parks[p.Suspension.Launch] == p }

// parkNow has what turn still owes of its parks made again at once: its run's stop was
// decided, and only the park's own frame closes the turn it stopped.
func (c *Coordinator) parkNow(turn string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, p := range c.parks {
		if p.Turn == turn && p.trying == nil {
			c.armParkAfterLocked(p, 0)
		}
	}
}

// LastParks makes every park the seat still owes once more, side by side, within
// ctx and [lastParkBudget]: the seat is about to be let go
// ([Coordinator.ReleaseSeat]), and its next holder can only end a run whose park
// never landed.
func (c *Coordinator) LastParks(ctx context.Context, handle string) {
	ctx, cancel := context.WithTimeout(ctx, lastParkBudget)
	defer cancel()
	c.mu.Lock()
	var owed []*owedPark
	for _, p := range c.parks {
		if p.Handle == handle {
			owed = append(owed, p)
		}
	}
	c.mu.Unlock()
	var tries sync.WaitGroup
	for _, p := range owed {
		tries.Go(func() { c.retryPark(ctx, p, true) })
	}
	tries.Wait()
	for _, p := range owed {
		c.mu.Lock()
		lost := c.owedLocked(p) && p.end == ""
		c.mu.Unlock()
		if lost {
			log.WarnContext(ctx, "sandbox_park_left", "turn_id", p.Turn, "agent", handle,
				"launch_id", p.Suspension.Launch,
				"detail", "the coordination store took the turn's park at no try before this node let the "+
					"seat go, so the seat's next holder ends the run as lost")
		}
	}
}

// markSettling has the messages that started run's turn marked worked before an ending
// deletes its record, where its late park's frame still owes them: gone unmarked, its
// record would leave the seat's next holder nothing to mark them from
// ([Coordinator.markWakes]), and they would be worked again. Of a park that landed, or a
// turn a person stopped; any other end leaves them to be worked. Where this node has not
// heard what the park came to, THE ROW SAYS: it landed where the row holds the state, or
// another job than the park's, since a turn launches again only from a park that landed.
func (c *Coordinator) markSettling(ctx context.Context, run PendingRun) error {
	c.mu.Lock()
	owes := false
	for _, p := range c.parks {
		owes = owes || p.Turn == run.TurnID && (p.end == ParkLanded || run.Stop != nil ||
			p.Suspension.Launch != run.LaunchID || p.end == "" && len(run.ExecuteState) > 0)
	}
	c.mu.Unlock()
	if !owes || c.wakesWorked == nil {
		return nil
	}
	markCtx, done := c.endingCall(ctx)
	defer done()
	return c.wakesWorked(markCtx, run)
}

// dropParksLocked forgets the owed parks of a seat, or, naming none, of this node, their
// armed tries cancelled. The caller holds c.mu.
func (c *Coordinator) dropParksLocked(handle string) {
	for launch, p := range c.parks {
		if handle == "" || p.Handle == handle {
			c.unarmParkLocked(p)
			delete(c.parks, launch)
		}
	}
}
