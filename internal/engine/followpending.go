package engine

import (
	"context"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// pendingStep is one follow step whose last run met a refusal for now
// ([refusedForNow]): a broker stall refuses every write with nothing appended,
// and a step logged and left would wait for the next apply or restart, which
// can be days. So the step is kept, and the reconciler's tick runs it again
// ([Engine.retryFollowSteps]) until no write in it is refused for now. The set
// is [Engine.applying]'s, which [Engine.Apply] and the tick both hold (a
// boot's pass runs before any reconciler starts): that lock, not a
// generation, is what lets a newer pass supersede ([Engine.supersedeFollowSteps]).
type pendingStep struct {
	name string
	// step runs it, on the ctx of whoever runs it: the apply's, then each
	// tick's. Never a ctx of its own (a stored one by another name).
	step func(context.Context, *followRun)
	run  *followRun
	due  time.Time
}

// followRun is what a follow step's runs share: the first write in the run
// the state log refused for now, and each unit room's create key, kept
// across its runs until the step is superseded.
type followRun struct {
	refused *statelog.Unavailable
	keys    map[string]roomCreate
}

// roomCreate is one unit room's create operation, minted at its first run.
type roomCreate struct {
	key    string
	minted time.Time
}

// note records err's refusal for now, if it holds one, and hands err back.
func (r *followRun) note(err error) error {
	if refused := refusalForNow(err); refused != nil && r.refused == nil {
		r.refused = refused
	}
	return err
}

// createKey is room's create operation for this run: the one its earlier runs
// sent, so every attempt is the one operation and names the one room, while
// that key is inside the ledger's horizon ([statelog.MintHorizon]). Past it a
// new one: every attempt under the old was refused for now, and the room's
// name, which the broker arbitrates, keeps a second create from a second room.
func (r *followRun) createKey(room string, now time.Time) string {
	held, ok := r.keys[room]
	if ok && now.Sub(held.minted) < statelog.MintHorizon {
		return held.key
	}
	if r.keys == nil {
		r.keys = map[string]roomCreate{}
	}
	r.keys[room] = roomCreate{key: statelog.NewOpID(now, "unit-room"), minted: now}
	return r.keys[room].key
}

// supersedeFollowSteps begins a pass: the steps an earlier pass left pending
// are dropped, so an older company's step never runs after a newer one's, and
// their names handed back so a step that lands now logs that it cleared.
// Callers hold [Engine.applying], or are the boot.
func (e *Engine) supersedeFollowSteps() map[string]bool {
	was := make(map[string]bool, len(e.followPending))
	for _, p := range e.followPending {
		was[p.name] = true
	}
	e.followPending = nil
	e.recordFollowPending()
	return was
}

// followStep runs one follow step for a pass, and keeps it pending where a
// write in it was refused for now. THE WHOLE STEP RUNS AGAIN, not the refused
// write: each reconciles the pass's company to its store from what the store
// holds, as every apply already re-runs it. A write that landed decides
// nothing at the same activation (the tracker's roster and projects, the
// containers, the unit rooms' membership), a room's newcomers are accounted
// for once (auto-join), the founder's invitation is keyed by its id, a retry
// finding its own ([iamdomain.Writer.Invite]), and a withdrawal re-lists what
// is still open.
func (e *Engine) followStep(ctx context.Context, name string, was map[string]bool,
	step func(context.Context, *followRun)) {

	p := &pendingStep{name: name, step: step, run: &followRun{}}
	step(ctx, p.run)
	refused := p.run.refused
	if refused == nil {
		if was[name] {
			logFollowCleared(ctx, name)
		}
		return
	}
	p.schedule()
	e.followPending = append(e.followPending, p)
	e.recordFollowPending()
	if !was[name] {
		log.InfoContext(ctx, "follow_step_pending", "step", name,
			"reason", string(refused.Reason), "error", refused.Error(),
			"detail", "the reconciler's tick runs the step again until it "+
				"lands or a newer config apply replaces it")
	}
}

// retryFollowSteps runs the pending steps that are due, the longest due
// first, so no step always shadows the others, on the reconciler's tick
// ([Reconciler.Tick]). It STOPS AT THE FIRST REFUSED FOR NOW AGAIN: the
// condition has not cleared, and each step after it would wait as long (a
// broker election, under a stall) to be refused the same way; they stay due
// for the next tick. A step that lands, or is refused for good, lets the run
// go on. Nothing runs once a drain has begun.
func (e *Engine) retryFollowSteps(ctx context.Context) {
	e.applying.Lock()
	defer e.applying.Unlock()
	if e.stopped {
		return
	}
	now := time.Now()
	due := make([]*pendingStep, 0, len(e.followPending))
	for _, p := range e.followPending {
		if !p.due.After(now) {
			due = append(due, p)
		}
	}
	slices.SortStableFunc(due, func(a, b *pendingStep) int { return a.due.Compare(b.due) })
	defer e.recordFollowPending()
	for _, p := range due {
		p.run.refused = nil
		p.step(ctx, p.run)
		switch {
		case ctx.Err() != nil:
			// Cut short by the process ending, which says nothing of the
			// store: kept, still due.
			return
		case p.run.refused != nil:
			p.schedule()
			return
		}
		e.followPending = slices.DeleteFunc(e.followPending,
			func(held *pendingStep) bool { return held == p })
		logFollowCleared(ctx, p.name)
	}
}

// schedule sets when p is due again: AS FAR APART AS ITS REFUSAL
// ASKS ([statelog.RetryAfter]), the undecided scale where it asks nothing. The
// tick is what runs it, so the spacing is the longer of that and the reconcile
// interval (15 s, [configplane.ReconcileInterval]): a 2 s hint is honoured at
// the next tick, and no timer of its own runs it sooner.
func (p *pendingStep) schedule() {
	p.due = time.Now().Add(statelog.RetryAfter(p.run.refused,
		time.Duration(authz.RetryUndecidedSeconds)*time.Second))
}

// logFollowCleared says a pending step is no longer pending.
func logFollowCleared(ctx context.Context, name string) {
	log.InfoContext(ctx, "follow_step_cleared", "step", name,
		"detail", "no write in it is refused for now any more; a failure for "+
			"good is logged by the step itself")
}

// recordFollowPending publishes how many follow steps are pending.
func (e *Engine) recordFollowPending() {
	e.metrics.Set(metrics.FollowStepsPending, float64(len(e.followPending)), nil)
}

// refusedForNow reports an error every failure in which the state log refused
// with a reason that clears on this node by itself ([statelog.Reason.Retryable]):
// one a step leaves to its pending runs rather than logging. A joined error
// with any other failure in it is the step's to log, as before.
func refusedForNow(err error) bool {
	switch wrapped := err.(type) { //nolint:errorlint // Every failure in the tree, not the first one errors.As finds.
	case *statelog.Unavailable:
		return wrapped.Reason.Retryable()
	case interface{ Unwrap() error }:
		return refusedForNow(wrapped.Unwrap())
	case interface{ Unwrap() []error }:
		for _, each := range wrapped.Unwrap() {
			if !refusedForNow(each) {
				return false
			}
		}
		return len(wrapped.Unwrap()) > 0
	}
	return false
}

// refusalForNow is the refusal for now err holds, or nil. ANYWHERE in it, not
// the first refusal errors.As finds: a step writing several records joins
// their failures (worklet's ApplyChart), and one record refused for good must
// not keep another refused for now from keeping the step pending, nor lend it
// its zero wait. None of those reasons is a gate's ([statelog.Reason.FromGate]),
// so nothing was appended. A refusal for good is its own answer, whatever it
// wraps.
func refusalForNow(err error) *statelog.Unavailable {
	switch wrapped := err.(type) { //nolint:errorlint // Every refusal in the tree, not the first one errors.As finds.
	case *statelog.Unavailable:
		if wrapped.Reason.Retryable() {
			return wrapped
		}
	case interface{ Unwrap() error }:
		return refusalForNow(wrapped.Unwrap())
	case interface{ Unwrap() []error }:
		for _, each := range wrapped.Unwrap() {
			if refused := refusalForNow(each); refused != nil {
				return refused
			}
		}
	}
	return nil
}
