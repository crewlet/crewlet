package watch

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/crewlet/crewlet/internal/check"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/worklet"
)

// Interval is the duty's tick, as the flow duty's: the shortest cadence a
// watch may have is five, so a minute keeps every run within its jitter.
const Interval = time.Minute

// pageSize is how many running watches one read of the duty takes.
const pageSize = 100

// Watches is what the duty reads and writes of the tracker.
type Watches interface {
	ActiveWatches(ctx context.Context, after string, limit int) ([]worklet.Watch, error)
	// InProgress reports whether item is still in progress, false where it
	// is gone.
	InProgress(ctx context.Context, item string) (bool, error)
	RecordWatch(ctx context.Context, opID string, rec worklet.WatchRecord) error
	// Wake moves item's start to now with said as its wait's words, so its
	// assignee's pickup hands it once.
	Wake(ctx context.Context, opID, item, said string) error
}

// Run is a watch's instants, which only the coordination store keeps: a run
// that finds nothing new writes nothing to the log. Next is fleet time, minted
// by the duty's holder and judged by whichever node holds it next.
type Run struct {
	Last    time.Time          `json:"last"`
	Next    fleettime.Deadline `json:"next"`
	Backoff int                `json:"backoff"`
}

// Schedule is the coordination store's current value per watch.
type Schedule interface {
	Run(ctx context.Context, watch string) (Run, bool, error)
	SetRun(ctx context.Context, watch string, run Run) error
	DropRun(ctx context.Context, watch string) error
}

// Evaluator makes one check as seat, with the credential the engine already
// reads its integration with.
type Evaluator interface {
	Evaluate(ctx context.Context, seat string, s check.Spec, baseline *check.Result) (check.Result, error)
}

// RateLimited reports an error that is a vendor holding the caller to its
// rate, which stretches the watch's cadence.
type RateLimited func(error) bool

// Duty runs every running watch whose run has come. It runs no model turn:
// it reads, compares and writes records.
type Duty struct {
	Watches  Watches
	Schedule Schedule
	Check    Evaluator
	Limited  RateLimited
	Now      func() time.Time
	// Fleet is the fleet's time a watch's end and next run are judged on
	// ([Clock]): the duty moves between nodes. Required.
	Fleet fleettime.Clock
	Rand  *rand.Rand
}

// Tally is what one tick did.
type Tally struct {
	Run, Changed, Woke, Ended int
}

// Tick is one pass over the running watches.
func (d *Duty) Tick(ctx context.Context) (Tally, error) {
	var t Tally
	if d.Fleet.IsZero() {
		return t, errors.New("watch: a duty judges a watch's end on the fleet's time; " +
			"set Duty.Fleet to the engine's FleetTime()")
	}
	var errs []error
	after := ""
	for {
		page, err := d.Watches.ActiveWatches(ctx, after, pageSize)
		if err != nil {
			return t, fmt.Errorf("watch: read the running watches: %w", err)
		}
		for _, w := range page {
			if err := d.one(ctx, w, &t); err != nil {
				errs = append(errs, fmt.Errorf("watch %s: %w", w.ID, err))
			}
			after = w.ID
		}
		if len(page) < pageSize {
			return t, errors.Join(errs...)
		}
	}
}

// one runs w if its run has come, and ends it where it should end: on one
// reading of this node's clock and the fleet's time, the node's read first.
func (d *Duty) one(ctx context.Context, w worklet.Watch, t *Tally) error {
	now := d.Now().UTC()
	fleet := Clock(d.Fleet).Pinned()
	if w.Until.Passed(fleet) {
		t.Ended++
		return d.end(ctx, w, worklet.WatchExpired, w.Last)
	}
	busy, err := d.Watches.InProgress(ctx, w.Task)
	if err != nil {
		return err
	}
	if !busy {
		t.Ended++
		return d.end(ctx, w, worklet.WatchLeft, w.Last)
	}
	run, held, err := d.Schedule.Run(ctx, w.ID)
	if err != nil {
		return err
	}
	if held && !run.Next.Passed(fleet) {
		return nil
	}
	t.Run++
	every := time.Duration(w.Every) * time.Second
	spec, err := SpecOf(w)
	if err != nil {
		return err
	}
	result, runErr := d.Check.Evaluate(ctx, w.Seat, spec, Read(w.First))
	backoff := 1
	switch {
	case runErr != nil && d.Limited != nil && d.Limited(runErr):
		backoff = min(max(run.Backoff, 1)*2, MaxBackoff)
	case runErr != nil:
		backoff = max(run.Backoff, 1)
	}
	if err := d.Schedule.SetRun(ctx, w.ID, Run{Last: now, Next: fleet.DeadlineIn(Next(every, backoff, d.Rand)),
		Backoff: backoff}); err != nil {
		return err
	}
	if runErr != nil {
		// A run that could not be made says nothing about the outside thing:
		// it is kept as an error only where it differs from the last result.
		result = check.Result{Outcome: check.OutcomeError, Said: result.Said, At: now}
	}
	if Changed(w, result) {
		t.Changed++
		if err := d.Watches.RecordWatch(ctx, opID(w.ID, "changed", result.At), worklet.WatchRecord{
			Watch: w.ID, Task: w.Task, Event: worklet.WatchChanged, Result: Kept(result)}); err != nil {
			return err
		}
	}
	if !Wakes(w, result) {
		return nil
	}
	t.Woke++
	said := "Watch: " + result.Said
	if len(said) > worklet.MaxWaitReason {
		said = said[:worklet.MaxWaitReason]
	}
	if err := d.Watches.Wake(ctx, opID(w.ID, "wake", now), w.Task, said); err != nil {
		return err
	}
	return d.end(ctx, w, worklet.WatchWoke, Kept(result))
}

// end records w's end and drops its instants.
func (d *Duty) end(ctx context.Context, w worklet.Watch, why worklet.WatchEnd, last *worklet.WatchResult) error {
	if err := d.Watches.RecordWatch(ctx, opID(w.ID, "ended", time.Time{}), worklet.WatchRecord{
		Watch: w.ID, Task: w.Task, Event: worklet.WatchEnded, End: why, Result: last}); err != nil {
		return err
	}
	return d.Schedule.DropRun(ctx, w.ID)
}

// opID names a duty's write by what it records, so a duty that publishes it
// twice, after a restart or a hand-over, lands it once.
func opID(watch, what string, at time.Time) string {
	if at.IsZero() {
		return "watch-" + watch + "-" + what
	}
	return fmt.Sprintf("watch-%s-%s-%d", watch, what, at.UnixMicro())
}
