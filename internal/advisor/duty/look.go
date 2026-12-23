package duty

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// THE LOOK ON THE DUTY: a finding the rules offer no change for is looked into on the
// Advisor's model without anybody asking ([advisor.PlanLooks] says which, and when). It runs
// for minutes, so it flies beside the tick as a deep run does, but the rules, a person's Run
// and the nightly investigation all go on beside it: what it answers is kept a finding at a
// time, and nothing waits for it.
//
// ITS RUN IS WRITTEN BEFORE IT SPENDS, and the log is the one record of what looks have
// cost. A look whose holder stopped is closed as interrupted by whoever holds the lease next,
// and counts as one that failed. What it found is paid for, so an answer the log did not say
// it took is written again until it does, and no other look starts before.

// LookPass is the look into findings, nil where none runs on this node.
type LookPass interface {
	// Assigned reports whether the company assigns the Advisor a model.
	Assigned() bool
	// Look looks into findings at now, telling answered what each came to as soon as it is
	// known, and answers its record as a run keeps it. An error is a look that ended without
	// all its answers, which are asked for again.
	Look(ctx context.Context, now time.Time, findings []advisor.Lookable, answered func(advisor.Looked)) (any, error)
}

// LookEvery is how often the holder asks what is to be looked into where no run ended
// since: a finding comes of age between two runs of the rules, and asking reads the log
// twice.
const LookEvery = 5 * time.Minute

// lookState is the duty's look, guarded apart from the tick.
type lookState struct {
	mu     sync.Mutex
	flying *flight
	// asked is when this holder last asked what is to be looked into, by its own clock, zero
	// where it is to ask at its next tick.
	asked time.Time
	// waiting is each answer the log has not said it took.
	waiting []answer
}

// answer is what a look came to for one finding, and when it was given, by this node's clock:
// the same each time it is written, so it is kept once.
type answer struct {
	given  time.Time
	looked advisor.Looked
}

// askLook has the next tick ask what is to be looked into.
func (d *Duty) askLook() {
	d.look.mu.Lock()
	defer d.look.mu.Unlock()
	d.look.asked = time.Time{}
}

// lookFlight is the look in flight here, nil where none is.
func (d *Duty) lookFlight() *flight {
	d.look.mu.Lock()
	defer d.look.mu.Unlock()
	return d.look.flying
}

// cancelLook stops the look in flight here, if any, and waits for it. Its answers that wait
// for the log are let go with it: the next holder may have had others by now.
func (d *Duty) cancelLook() {
	if f := d.lookFlight(); f != nil {
		f.cancel()
		<-f.done
	}
	d.look.mu.Lock()
	defer d.look.mu.Unlock()
	d.look.waiting = nil
}

// WaitLook waits for the look in flight here, if any: for a caller that needs its record
// written before it reads.
func (d *Duty) WaitLook() {
	if f := d.lookFlight(); f != nil {
		<-f.done
	}
}

// lookInto starts a look where a finding is due one, which flies beside the tick under
// flights. No look starts while one flies, while a deep run does, which reads more than it
// would, while the log has not taken what the last came to, or once the claim may have run
// out.
func (d *Duty) lookInto(ctx, flights context.Context, now time.Time) error {
	if d.Look == nil || !d.Look.Assigned() || d.deepFlying() || d.lookFlight() != nil || !d.holds(now) {
		return nil
	}
	d.look.mu.Lock()
	early := len(d.look.waiting) > 0 || !d.look.asked.IsZero() && now.Sub(d.look.asked) < LookEvery
	d.look.mu.Unlock()
	if early {
		return nil
	}
	looks, waiting, err := d.looksSoFar(ctx)
	if err != nil || waiting {
		return err
	}
	live, err := d.Log.Live(ctx)
	if err != nil {
		return fmt.Errorf("read the findings to look into: %w", err)
	}
	d.look.mu.Lock()
	d.look.asked = now
	d.look.mu.Unlock()
	plan := advisor.PlanLooks(live, looks, advisor.FleetReading(d.Fleet).DeadlinesPassedBy())
	for _, l := range plan.GivenUp {
		if err := d.keepLook(ctx, answer{given: now, looked: l}); err != nil {
			return fmt.Errorf("give up looking into %s: %w", l.ID, err)
		}
	}
	if len(plan.Into) == 0 {
		return nil
	}
	return d.startLook(ctx, flights, now, plan.Into)
}

// looksSoFar is the looks the log holds, each that nobody holds any more closed as
// interrupted, and whether the record of one is still to be written.
func (d *Duty) looksSoFar(ctx context.Context) ([]advisor.LookRun, bool, error) {
	looks, err := d.Log.Looks(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("read the looks so far: %w", err)
	}
	for i := range looks {
		l := &looks[i]
		if !l.Ended.IsZero() {
			continue
		}
		if d.keeps(l.ID) {
			return nil, true, nil
		}
		started := storedStart(l.Began)
		ended := d.ended(started)
		if err := d.conclude(ctx, Run{ID: l.ID, Trigger: TriggerEvent, StartedAt: started, EndedAt: ended,
			Status: RunInterrupted, Kind: advisordomain.RunKindLook,
			Model: map[string]any{"status": string(advisor.PassFailed), "reason": LookInterruptedSaid}}); err != nil {
			return nil, true, err
		}
		l.Ended, l.Failed, l.Spent = ended.Shown(), true, true
	}
	return looks, false, nil
}

// LookInterruptedSaid is what a look recorded interrupted says of why.
const LookInterruptedSaid = "The engine stopped during this look. What it had not answered is looked into again."

// keeps reports whether this holder ran run and the log has not taken its record yet.
func (d *Duty) keeps(run string) bool {
	d.deep.mu.Lock()
	defer d.deep.mu.Unlock()
	_, kept := d.deep.unrecorded[run]
	return kept
}

// LookUnbegunSaid is what a look says of why it never ran, where the log did not say whether
// it took its begin.
const LookUnbegunSaid = "The Advisor's log did not answer as this look began, so it never ran."

// startLook begins a look into findings and flies it beside the tick, under flights.
func (d *Duty) startLook(ctx, flights context.Context, now time.Time, findings []advisor.Lookable) error {
	id, started := d.NewID(), advisor.FleetReading(d.Fleet).Started()
	ids := make([]string, len(findings))
	for i, f := range findings {
		ids[i] = f.ID
	}
	if err := d.Log.BeginLook(ctx, id, ids); err != nil {
		err = fmt.Errorf("begin a look into %d findings: %w", len(ids), err)
		if errors.Is(err, advisordomain.ErrInvalid) {
			return err
		}
		// IT MAY STAND THERE AS BEGUN, and would be closed as one that stopped and spent.
		return errors.Join(err, d.conclude(ctx, Run{ID: id, Trigger: TriggerEvent, StartedAt: started,
			EndedAt: d.ended(started), Status: RunFailed, Kind: advisordomain.RunKindLook,
			Model: map[string]any{"status": string(advisor.PassFailed), "reason": LookUnbegunSaid, "spent": false}}))
	}
	runCtx, cancel := context.WithCancel(flights)
	f := &flight{cancel: cancel, done: make(chan struct{})}
	d.look.mu.Lock()
	d.look.flying = f
	d.look.mu.Unlock()
	go func() {
		defer close(f.done)
		defer cancel()
		run := d.runLook(runCtx, now, started, id, findings)
		switch {
		case runCtx.Err() != nil:
			// STOPPED: the lease was lost or the duty stops, and the next holder closes it.
		case !d.holds(d.Now().UTC()):
			log.WarnContext(flights, "advisor_look_not_recorded", "run", id, "error", leaseUnrenewed)
		default:
			if err := d.conclude(flights, run); err != nil {
				log.WarnContext(flights, "advisor_look_not_recorded", "run", id, "error", err.Error())
			}
		}
		d.look.mu.Lock()
		d.look.flying, d.look.asked = nil, time.Time{}
		d.look.mu.Unlock()
	}()
	return nil
}

// leaseUnrenewed is why a look past its claim's TTL says nothing more.
const leaseUnrenewed = "the advisor's lease went unrenewed past its TTL during the look, so the next holder closes it"

// runLook is one look, each answer kept as it is given.
func (d *Duty) runLook(ctx context.Context, now time.Time, started fleettime.Started, id string,
	findings []advisor.Lookable) Run {

	run := Run{ID: id, Trigger: TriggerEvent, StartedAt: started, Status: RunDone, Kind: advisordomain.RunKindLook}
	summary, err := d.Look.Look(ctx, now, findings, func(l advisor.Looked) {
		given := d.Now().UTC()
		// NONE ONCE THE LEASE MAY BE A PEER'S, which closes this look and starts another.
		if !d.holds(given) {
			log.WarnContext(ctx, "advisor_look_answer_not_recorded", "finding", l.ID, "error", leaseUnrenewed)
			return
		}
		l.Run = id
		if kerr := d.keepLook(ctx, answer{given: given, looked: l}); kerr != nil {
			log.WarnContext(ctx, "advisor_look_answer_not_recorded", "finding", l.ID, "error", kerr.Error())
		}
	})
	run.Model = summary
	if err != nil {
		log.WarnContext(ctx, "advisor_look_failed", "run", id, "error", err.Error())
		run.Status = RunFailed
	}
	run.EndedAt = d.ended(started)
	return run
}

// keepLook writes what a look came to. An answer that is not kept is paid for again, so where
// the log refuses its words its outcome alone is written, and one the log did not say it took
// waits as it is for the next tick.
func (d *Duty) keepLook(ctx context.Context, a answer) error {
	err := d.Log.KeepLook(ctx, a.given, a.looked)
	if errors.Is(err, advisordomain.ErrInvalid) {
		log.WarnContext(ctx, "advisor_look_words_refused", "finding", a.looked.ID, "error", err.Error())
		a.looked.Cause, a.looked.Advice, a.looked.Read = "", "", nil
		err = d.Log.KeepLook(ctx, a.given, a.looked)
	}
	if err != nil && !errors.Is(err, advisordomain.ErrInvalid) && ctx.Err() == nil {
		d.look.mu.Lock()
		defer d.look.mu.Unlock()
		d.look.waiting = append(d.look.waiting, a)
	}
	return err
}

// keepWaiting writes again each answer that waits for the log.
func (d *Duty) keepWaiting(ctx context.Context) error {
	d.look.mu.Lock()
	waiting := d.look.waiting
	d.look.waiting = nil
	d.look.mu.Unlock()
	var errs []error
	for _, a := range waiting {
		errs = append(errs, d.keepLook(ctx, a))
	}
	return errors.Join(errs...)
}
