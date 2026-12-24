package engine

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/usage"
	"github.com/crewlet/crewlet/internal/worklet"
)

// appliesWithin ends the wait for an applier that never reaches a durable write, which
// nothing else would end before the suite's own timeout.
//
// LIVENESS ALONE: a minute, past the 20 and 30 seconds these cases give their other
// waits, so it is never what a loaded runner fails first. No claim rests on how late an
// applier came: a case with one asks the publisher's own answer.
const appliesWithin = time.Minute

// appliedHere settles a write whose record a case needs in this node's rows. Applied
// answers at once. Pending, the record durable at its position and the applier not
// there within the publisher's budget ([statelog.DefaultResolveBudget]), waits for the
// applier to reach it and answers applied. Anything else is an error.
//
// THE LEDGER SAYS IT APPLIED, as the publisher itself asks: the applier passes a record
// it drops, an evicted writer's, all the same. A log that keeps no ledger claims no
// identity either, so nothing evicts its writer and the position is the whole answer.
func appliedHere(ctx context.Context, running *runningLog, res statelog.Result, err error) (statelog.Result, error) {
	switch {
	case err != nil:
		return res, err
	case res.Outcome == statelog.OutcomeApplied:
		return res, nil
	case res.Outcome != statelog.OutcomePending || res.Position.IsZero():
		return res, fmt.Errorf("the write answered %q at %s, want it applied, or pending at its position",
			res.Outcome, res.Position)
	}
	// ASKED FIRST: a waiter that comes after the loop ended is never told.
	if err := running.runner.Stopped(); err != nil {
		return res, fmt.Errorf("the write is durable at %s and this node's applier has stopped: %w", res.Position, err)
	}
	wait, cancel := context.WithTimeout(ctx, appliesWithin)
	defer cancel()
	if err := running.runner.WaitReached(wait, res.Position); err != nil {
		return res, fmt.Errorf("the write is durable at %s and this node's applier did not reach it: %w",
			res.Position, errors.Join(err, running.runner.Stopped()))
	}
	if running.domain.OpsTable() != "" {
		op, applied, err := running.runner.Op(ctx, res.OpID)
		if err != nil {
			return res, fmt.Errorf("read what became of operation %s: %w", res.OpID, err)
		}
		if !applied || op.Position != res.Position {
			return res, fmt.Errorf("this node's applier passed %s and did not apply operation %s there (applied: %v, at %s)",
				res.Position, res.OpID, applied, op.Position)
		}
	}
	res.Outcome, res.Version = statelog.OutcomeApplied, res.Position.Packed()
	return res, nil
}

// requireApplied is [appliedHere] for a write on running's log, ending the case where
// it fails.
func requireApplied(t *testing.T, running *runningLog, what string, res statelog.Result, err error) statelog.Result {
	t.Helper()
	res, err = appliedHere(t.Context(), running, res, err)
	if err != nil {
		t.Fatalf("%s: %+v, %v", what, res, err)
	}
	return res
}

// RequireAppliedForTest is [requireApplied] on e's log of the named domain, for a case
// outside the package.
func RequireAppliedForTest(t *testing.T, e *Engine, domain, what string, res statelog.Result, err error) {
	t.Helper()
	requireApplied(t, e.core.Load().log.Domain(domain), what, res, err)
}

// mustApply runs one write of e's tracker and requires it applied on this node.
func mustApply(t *testing.T, e *Engine, what string, write func() (worklet.WriteResult, error)) statelog.Result {
	t.Helper()
	res, err := write()
	return requireApplied(t, e.core.Load().log.Domain(worklet.Domain{}.Name()), what, res.Result, err)
}

// mustEvict is [mustApply] for the cheapest record a case puts on the tracker's log:
// node's eviction, by e's own writer.
func mustEvict(t *testing.T, e *Engine, what, opID, node string) statelog.Result {
	t.Helper()
	return mustApply(t, e, what, func() (worklet.WriteResult, error) {
		return e.native.Load().writer.EvictNode(t.Context(), opID, node)
	})
}

// writesProject is an ORDINARY write on the tracker's log, decided from e's rows: the
// project under key, named as opID. An eviction is none, being decided from no row.
func writesProject(t *testing.T, e *Engine, opID, key string) (worklet.WriteResult, error) {
	t.Helper()
	at := time.Now().UTC()
	return e.native.Load().writer.WriteDocument(t.Context(), opID, worklet.ProjectSubject(key), "",
		worklet.Project{V: worklet.DocumentVersion, Key: key, Name: opID, CreatedAt: at, UpdatedAt: at},
		worklet.ChangeProjectCreated, nil)
}

// requireGate is [requireApplied] for one log's answer to a gate's gesture on s.
func requireGate(t *testing.T, s *stateLog, what string, d DomainGate) statelog.Result {
	t.Helper()
	return requireApplied(t, s.Domain(d.Domain), fmt.Sprintf("%s on %q (%+v)", what, d.Domain, d),
		statelog.Result{Outcome: d.Outcome, Position: d.Position, OpID: d.OpID}, d.Err)
}

// requirePushed is [requireApplied] for a push of one command, which it wants taken.
func requirePushed(t *testing.T, e *Engine, what string, res gitlet.ProposeResult, err error) {
	t.Helper()
	requireApplied(t, e.core.Load().log.Domain(gitlet.Domain{}.Name()), fmt.Sprintf("%s (%+v)", what, res),
		statelog.Result{Outcome: res.Outcome, Position: res.Position, OpID: res.OpID}, err)
	if got := res.Answer.Commands; len(got) != 1 || got[0].Result != gitlet.ResultOK {
		t.Fatalf("%s: %+v, want its one command taken", what, res)
	}
}

// A WRITE THAT STAGES A CASE WAITS FOR AN APPLIER SLOWER THAN THE PUBLISHER'S BUDGET, on
// a log that keeps a ledger of its operations and on one that keeps none.
//
// The record is durable once the publisher answers pending, so a runner too loaded for
// this node to apply it in time has failed nothing. The applier is held until the
// helper waits on it, so a helper that answers without waiting finds no row.
//
// Mutations: take applied alone, as a bare check of the outcome does, and both logs are
// red at once; answer a pending write without waiting, and neither holds its row.
func TestAStagingWriteWaitsForAnApplierSlowerThanTheBudget(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	s := e.core.Load().log
	for _, c := range []struct {
		domain string
		write  func(ctx context.Context, running *runningLog) (statelog.Result, error)
		row    string
	}{
		{domain: worklet.Domain{}.Name(),
			write: func(ctx context.Context, _ *runningLog) (statelog.Result, error) {
				res, err := e.native.Load().writer.EvictNode(ctx, "op-held", "node-x")
				return res.Result, err
			},
			row: `SELECT COUNT(*) FROM tracker_evictions WHERE node_id = 'node-x'`},
		{domain: usage.Domain{}.Name(),
			write: func(ctx context.Context, running *runningLog) (statelog.Result, error) {
				return askTurns(ctx, running, "node-x", "2026-01-01", 1)
			},
			row: `SELECT COUNT(*) FROM usage_turns WHERE node = 'node-x'`},
	} {
		t.Run(c.domain, func(t *testing.T) {
			running := s.Domain(c.domain)
			s.haltApplier(c.domain)
			answered, err := c.write(statelog.WithResolveBudget(t.Context(), haltedWriteBudget), running)
			if err != nil || answered.Outcome != statelog.OutcomePending || !answered.Waited {
				t.Fatalf("the write on a held applier answered %+v, %v, want pending after its budget, "+
					"or nothing is staged", answered, err)
			}
			go func() {
				for running.runner.Waiting() == 0 {
					select {
					case <-t.Context().Done():
						return
					case <-time.After(time.Millisecond): //fixedwait:liveness
					}
				}
				s.resumeApplier(t.Context(), c.domain)
			}()
			res := requireApplied(t, running, "a write on a held applier", answered, err)
			if res.Outcome != statelog.OutcomeApplied || res.Position != answered.Position {
				t.Errorf("the write settled as %+v, want applied at %s", res, answered.Position)
			}
			if n := countRows(t, e, c.row); n != 1 {
				t.Errorf("this node's rows hold the write %d time(s), want once", n)
			}
		})
	}
}

// WHAT IS NOT APPLIED HERE IS STILL A FAILURE: a refused write, one nothing is known
// of, a durable one the applier does not reach, one it passes without applying, this
// node having been evicted below it, and one on an applier that stopped, at once.
//
// Mutations: answer applied once the wait ends, however it ended, and the write nobody
// reached is taken for applied; ask no ledger, and so is the one the applier dropped;
// wait on a stopped applier, and its case is red with the wait's own end.
func TestAStagingWriteThisNodeNeverAppliesIsAFailure(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	s := e.core.Load().log
	name := worklet.Domain{}.Name()
	tracker, spend := s.Domain(name), s.Domain(usage.Domain{}.Name())

	refused := errors.New("refused")
	if _, err := appliedHere(t.Context(), tracker, statelog.Result{}, refused); !errors.Is(err, refused) {
		t.Errorf("a refused write = %v, want its refusal", err)
	}
	for _, res := range []statelog.Result{
		{Outcome: statelog.OutcomeUnknown, OpID: "op-unknown"},
		{Outcome: statelog.OutcomePending, OpID: "op-nowhere"},
	} {
		if got, err := appliedHere(t.Context(), tracker, res, nil); err == nil {
			t.Errorf("a write answered %+v settled as %+v, want a failure", res, got)
		}
	}

	// ON THE LOG WITH NO LEDGER, where nothing but the wait can say so.
	over, end := context.WithCancel(t.Context())
	end()
	ahead := statelog.Result{Outcome: statelog.OutcomePending, OpID: "op-ahead",
		Position: spend.runner.Reached().At(1 << 30)}
	if got, err := appliedHere(over, spend, ahead, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("a write the applier did not reach settled as %+v, %v, want the wait's end", got, err)
	}

	s.haltApplier(name)
	self := e.core.Load().nodeID
	appendRecord(t, tracker, worklet.EvictionSubject(self).String(), trackerEviction(t, self))
	// NO NODE GATE, which asks the log and is refused at once.
	writer := e.native.Load().writer
	prior, err := writer.ViewPrior(t.Context(), "v-dropped")
	if err != nil {
		t.Fatalf("read what saving the view replaces: %v", err)
	}
	res, err := writer.WriteView(statelog.WithResolveBudget(t.Context(), haltedWriteBudget),
		"op-dropped", evictedView("v-dropped"), prior)
	if err != nil || res.Outcome != statelog.OutcomePending {
		t.Fatalf("the evicted node's write answered %+v, %v, want pending, or nothing is staged", res, err)
	}
	s.resumeApplier(t.Context(), name)
	if got, err := appliedHere(t.Context(), tracker, res.Result, nil); err == nil {
		t.Errorf("a write the applier dropped settled as %+v, want a failure", got)
	}
	if reached := tracker.runner.Reached(); reached.Packed() < res.Position.Packed() {
		t.Errorf("the applier stands at %s, want it past the dropped write at %s, or nothing dropped it",
			reached, res.Position)
	}

	appendRecord(t, tracker, worklet.EvictionSubject("node-y").String(), []byte("no envelope"))
	waitUntil(t, 20*time.Second, "the applier to stop on a record it cannot read", func() bool {
		return tracker.runner.Stopped() != nil
	})
	ahead.Position = tracker.runner.Reached().At(1 << 30)
	if got, err := appliedHere(t.Context(), tracker, ahead, nil); !errors.Is(err, statelog.ErrStopped) ||
		errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a write on a stopped applier settled as %+v, %v, want the stop, not a wait's end", got, err)
	}
}
