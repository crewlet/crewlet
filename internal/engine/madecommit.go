package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// findMakerTimeout bounds asking every box of a seat which of them made a
// commit: the seat's router and its dispatch of the event wait on it, and past
// it the event is routed as if no box had made the commit.
const findMakerTimeout = 10 * time.Second

// findMaker adds to work the run whose box made the commit ev names: a check
// that failed on a branch the run pushed with git names nothing else of the
// run's, and one on a change another run only read is still its maker's. The
// boxes are asked once per event (memo), and only where their answer could
// change whose it is: never for a run's own conversation, unless that run is left
// to a person ([leftToPerson]), nor for the only run, already related.
//
// A BOX MADE IT, DID NOT, OR COULD NOT BE ASKED ([Engine.boxMade]), and only the
// first decides: one that made it is the maker whatever another failed to say,
// since a box that fetched the commit says it did not. Where none says so, or two
// do, ev is the next closest run's or a turn of its own, within
// [findMakerTimeout].
func (e *Engine) findMaker(ctx context.Context, handle string, runs []sandbox.PendingRun, ev *events.Event,
	memo *routeMemo, work map[string]runWork) {

	o := e.originOf(handle, ev)
	if o.commit == "" || !relates(ev, o) || slices.ContainsFunc(runs, func(run sandbox.PendingRun) bool {
		rule := aboutRun(run, o, work[run.TurnID])
		return rule == ruleConversation && !leftToPerson(run) || rule != ruleNone && len(runs) == 1
	}) {
		return
	}
	id := ev.ID.String()
	turn, asked := memo.makers[id]
	if !asked {
		turn = e.makerOf(ctx, handle, runs, o.commit)
		if ctx.Err() != nil {
			return // stopped, not answered: the next read asks again
		}
		memo.makers[id] = turn
	}
	if turn != "" {
		w := work[turn]
		w.made = append(w.made, o.commit)
		work[turn] = w
	}
}

// makerOf is the turn of the one run of runs whose box made commit, "" where
// none says it did or two do.
func (e *Engine) makerOf(ctx context.Context, handle string, runs []sandbox.PendingRun, commit string) string {
	ctx, cancel := context.WithTimeout(ctx, findMakerTimeout)
	defer cancel()
	made, errs := make([]bool, len(runs)), make([]error, len(runs))
	var asking sync.WaitGroup
	for i, run := range runs {
		if run.SandboxID == "" || !slices.Contains(sandbox.Holding, run.Status) {
			continue
		}
		asking.Go(func() { made[i], errs[i] = e.boxMade(ctx, run, commit) })
	}
	asking.Wait()
	maker := ""
	for i, run := range runs {
		switch {
		case made[i] && maker != "":
			return ""
		case made[i]:
			maker = run.TurnID
		}
	}
	if err := errors.Join(errs...); err != nil && maker == "" {
		log.InfoContext(ctx, "seat_commit_maker_unknown", "seat", handle, "commit", commit, "error", err.Error(),
			"detail", "a check failed on a commit and a run's box could not be asked whether it made it; "+
				"the event goes to the next closest run, or runs as a turn of its own")
	}
	return maker
}

// boxMade reports whether run's box made commit, an error where it could not be
// asked: gone, paused (a reader resumes nothing), silent, or on another node's
// host, which is that node's alone to touch.
func (e *Engine) boxMade(ctx context.Context, run sandbox.PendingRun, commit string) (bool, error) {
	rt := e.sandbox.Load()
	if rt == nil || rt.coordinator.Manager() == nil {
		return false, fmt.Errorf("engine: run %s: this node reaches no box", run.TurnID)
	}
	if run.LaunchNode != e.id {
		return false, fmt.Errorf("engine: the box of run %s is on node %s's host", run.TurnID, run.LaunchNode)
	}
	box, _, err := rt.coordinator.Manager().Attach(ctx, sandbox.Placement(run.Placement), run.SandboxID, run.Harness)
	if err != nil {
		return false, fmt.Errorf("engine: reach the box of run %s: %w", run.TurnID, err)
	}
	made, err := sandbox.MadeCommit(ctx, box, commit)
	if err != nil {
		return false, fmt.Errorf("engine: run %s: %w", run.TurnID, err)
	}
	return made, nil
}
