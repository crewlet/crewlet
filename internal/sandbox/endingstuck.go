package sandbox

import (
	"cmp"
	"errors"
	"slices"
	"time"
)

// EndingStuckAfter is how long tries at a run's ending have to fail without a break before the
// node that holds the seat says that its messages wait for it ([Coordinator.EndingsStuck]): ten
// minutes, some twenty tries ([answerRetryCeiling]) and far past a store's restart or a broker's
// new leader, so a store that is silent for a moment is no news. As long as a sealed box waits
// before its alarm.
const EndingStuckAfter = 10 * time.Minute

// endingSeries is the failed tries in a row at one run's ending.
type endingSeries struct {
	since time.Time
	last  string
}

// EndingStuck is a run whose ending this node can't finish: its seat's whole inbox waits for it.
type EndingStuck struct {
	TurnID string
	Seat   string
	// Since is when the first try of the series failed, on this node's clock, and Error why the
	// last one did.
	Since time.Time
	Error string
}

// hostGraceWait is a box's read its ending asks for again until the box's host answers or has been
// silent for the host grace ([Coordinator.hostGivenUp]): a wait with an end of its own, which reads
// as the error it holds.
type hostGraceWait struct{ error }

func (w hostGraceWait) Unwrap() error { return w.error }

// endingTried notes why a try at the ending turnID's series keeps did not finish it. A FAILURE
// COUNTS FROM THE FIRST IN A ROW. A wait that ends by itself is none and ends the row: for the
// turn's own frame on this node, or for the box's host ([hostGraceWait]). And a try that found
// another at work says nothing, since that one says itself how it went.
func (c *Coordinator) endingTried(turnID string, cause error) {
	var graced hostGraceWait
	switch {
	case errors.Is(cause, errEndingBusy):
		return
	case errors.Is(cause, errAwaitsFrame), errors.As(cause, &graced):
		c.endingGoesOn(turnID)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.retries[turnID]
	if r == nil {
		return
	}
	if r.stuck.since.IsZero() {
		r.stuck.since = c.now()
	}
	r.stuck.last = cause.Error()
}

// endingGoesOn ends turnID's series of failed tries: its ending has come to a step that only
// waits, for a capture, a call or its box's keep, and that ends by itself.
func (c *Coordinator) endingGoesOn(turnID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.endingGoesOnLocked(turnID)
}

func (c *Coordinator) endingGoesOnLocked(turnID string) {
	if r := c.retries[turnID]; r != nil {
		r.stuck = endingSeries{}
	}
}

// EndingsStuck is the runs of seats held here whose ending has failed at every try for
// [EndingStuckAfter] and holds the seat's inbox, the longest first. THE ONE JUDGEMENT, made where
// the tries are: the seat's state and the alarm both read whether a run is on this list, and no
// reader compares clocks. A run stays on it while a further try is at work. From this node's
// memory: the seat's next holder starts a count of its own, since its first try may well finish
// what this node's couldn't.
func (c *Coordinator) EndingsStuck() []EndingStuck {
	c.mu.Lock()
	now := c.now()
	var out []EndingStuck
	for turnID, r := range c.retries {
		_, owed := c.owed[r.handle][turnID]
		if !owed || r.stuck.since.IsZero() || now.Sub(r.stuck.since) < EndingStuckAfter {
			continue
		}
		out = append(out, EndingStuck{TurnID: turnID, Seat: r.handle, Since: r.stuck.since, Error: r.stuck.last})
	}
	c.mu.Unlock()
	// ASKED OUTSIDE mu, as [Coordinator.ResumesBlocked] asks it.
	out = slices.DeleteFunc(out, func(e EndingStuck) bool {
		_, held := c.leaseOf(e.Seat)
		return !held
	})
	slices.SortFunc(out, func(a, b EndingStuck) int {
		return cmp.Or(a.Since.Compare(b.Since), cmp.Compare(a.TurnID, b.TurnID))
	})
	return out
}
