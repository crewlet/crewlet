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

// endingTryCounts is how much of a try's own time counts towards [EndingStuckAfter]: as long as
// a silent store holds one, which answers neither its read of the row nor its next step
// ([discardGrace] each). What a try takes beyond it is work or a wait that came to an end: a
// capture, a call, a read of the box or its keep.
const endingTryCounts = 2 * discardGrace

// endingSeries is the failed tries in a row at one run's ending: when the first failed, moved on by
// what later ones took beyond [endingTryCounts], and why the last did. tries is when the one now at
// work began, zero between two, and took how long the last one was.
type endingSeries struct {
	since time.Time
	last  string
	tries time.Time
	took  time.Duration
}

// stuck reports whether the series has failed for [EndingStuckAfter] at now. A TRY AT WORK adds
// nothing until it ends, and has got on, to work or a wait, once it outlasts the one before it by
// [endingTryCounts]. BY THE ONE BEFORE IT, since a try can hang for longer than that and fail each
// time: a log or a box read past several stores that don't answer, or a stop's read of a large job
// whose record isn't taken. Held to a fixed time, its seat would be said and not said in turn.
func (s endingSeries) stuck(now time.Time) bool {
	if s.since.IsZero() {
		return false
	}
	if !s.tries.IsZero() {
		if now.Sub(s.tries) > s.took+endingTryCounts {
			return false
		}
		now = s.tries
	}
	return now.Sub(s.since) >= EndingStuckAfter
}

// EndingStuck is a run whose ending this node can't finish: its seat's whole inbox waits for it.
type EndingStuck struct {
	TurnID string
	Seat   string
	// Since is when it began to fail ([endingSeries]), on this node's clock, and Error why the last
	// try did.
	Since time.Time
	Error string
}

// hostGraceWait is a box's read its ending asks for again until the box's host answers or has been
// silent for the host grace ([Coordinator.hostGivenUp]): a wait with an end of its own, which reads
// as the error it holds.
type hostGraceWait struct{ error }

func (w hostGraceWait) Unwrap() error { return w.error }

// endingTried judges a try at turnID's ending ONCE IT IS OVER, by what it came to: cause is nil for
// an ending that is finished, or wasn't the run's after all. NOWHERE INSIDE A TRY, where a step that
// has begun is no progress: a try that passes one and then fails would start the count over, each
// time.
//
//   - FAILED counts from the first failure in a row, whatever the try went through before it.
//   - FINISHED, or ENDED IN A WAIT that ends by itself, ends the row: for the turn's own frame, the
//     box's host ([hostGraceWait]), its keep, or its harness's passes.
//   - LEFT TO ANOTHER TRY says nothing: that one is judged itself.
func (c *Coordinator) endingTried(turnID string, cause error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.retries[turnID]
	if r == nil {
		return
	}
	var graced hostGraceWait
	switch {
	case errors.Is(cause, errEndingBusy), errors.Is(cause, errPassesBusy), errors.Is(cause, errAskAway):
	case cause == nil, errors.As(cause, &graced), errors.Is(cause, errAwaitsFrame),
		errors.Is(cause, errPassesRunning), errors.Is(cause, errHostKeeps), errors.Is(cause, errKeepWaits),
		errors.Is(cause, errKeepUnlooked), errors.Is(cause, errKeepUndecided):
		r.stuck.since, r.stuck.last, r.stuck.took = time.Time{}, "", 0
	default:
		if r.stuck.since.IsZero() {
			r.stuck.since = c.now()
		}
		r.stuck.last = cause.Error()
	}
}

// endingTryBeginsLocked and endingTryEndsLocked bracket the one try at work on turnID's ending
// ([Coordinator.finishOnce]), for a caller holding c.mu: what it took beyond [endingTryCounts] is
// no time it failed for.
func (c *Coordinator) endingTryBeginsLocked(turnID string) {
	if r := c.retries[turnID]; r != nil {
		r.stuck.tries = c.now()
	}
}

func (c *Coordinator) endingTryEndsLocked(turnID string) {
	r := c.retries[turnID]
	if r == nil || r.stuck.tries.IsZero() {
		return
	}
	took := c.now().Sub(r.stuck.tries)
	if beyond := took - endingTryCounts; beyond > 0 && !r.stuck.since.IsZero() {
		r.stuck.since = r.stuck.since.Add(beyond)
	}
	r.stuck.tries, r.stuck.took = time.Time{}, took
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
		if r.stuck.stuck(now) {
			out = append(out, EndingStuck{TurnID: turnID, Seat: r.handle, Since: r.stuck.since, Error: r.stuck.last})
		}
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
