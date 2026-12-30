package engine

import (
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/nodebudget"
	"github.com/crewlet/crewlet/internal/nodememory"
	objwhereabouts "github.com/crewlet/crewlet/internal/objstore/whereabouts"
)

// WHAT THIS NODE SAYS OF WHERE THE COMPANY'S FILES ARE ([coord.FilesStatus]). Whoever moves them to another store waits until every node that
// runs can use that one, and until none may still put a file where new ones don't go.

// signedStamp is an instant of this node's own clock, and what it is in the fleet's time.
type signedStamp struct {
	at    time.Time
	stamp fleettime.Deadline
}

// filesStatus is how far this node is with the fleet's record of them, nil without an object store.
func (e *Engine) filesStatus() *coord.FilesStatus {
	if e.backends == nil || e.backends.Objects == nil {
		return nil
	}
	is := e.backends.Objects.State()
	out := coord.FilesStatus{Version: is.Version, Puts: is.Puts, Signed: e.signedUntil(is.Signed)}
	for _, store := range is.Unopened {
		out.Unopened = append(out.Unopened, coord.UnopenedStore{At: store.At, Why: events.Diagnostic(store.Why.Error())})
	}
	next := func(u objwhereabouts.Unopened) bool { return u.At == is.NextAt }
	if is.Next != nil && !slices.ContainsFunc(is.Unopened, next) {
		if err := e.cantTake(*is.Next); err != nil {
			out.Unopened = append(out.Unopened, coord.UnopenedStore{At: is.NextAt, Why: events.Diagnostic(err.Error())})
		}
	}
	return &out
}

// filesStatusMoved has this node say now how far it is, in its status while it takes work and in its entry among the nodes away while it takes none
// ([awayKept.renewed]): files go through it either way.
func (e *Engine) filesStatusMoved() {
	e.statusRowsMoved()
	if e.away != nil {
		e.away.wake()
	}
}

// signedUntil is at, until when a client may put a file into a store by itself, in the fleet's time, zero once it has passed. ONE STAMP FOR AN
// INSTANT: a stamp of each look's own is another each time, and this node's row would be written at every one.
func (e *Engine) signedUntil(at time.Time) fleettime.Deadline {
	left := time.Until(at)
	if left <= 0 {
		return fleettime.Deadline{}
	}
	if held := e.filesSigned.Load(); held != nil && held.at.Equal(at) {
		return held.stamp
	}
	stamp := e.FleetTime().DeadlineIn(left)
	e.filesSigned.Store(&signedStamp{at: at, stamp: stamp})
	return stamp
}

// cantTake is what keeps this node from having the company's files go into next, which it may well have opened, nil for nothing.
func (e *Engine) cantTake(next coord.ObjectBackend) error {
	files, err := reachedBy(next, e.boot.Store.Objects)
	if err != nil {
		return err
	}
	if err := e.apartFromBackups(files); err != nil {
		return err
	}
	return e.memoryHolds(files)
}

// memoryHolds is what keeps this node from holding the buffers of files beside those of the stores that it has, as it does while the company's
// files are moved there, nil where its memory keeps its floors with them: its lines sized on the memory that it read as it started, as it sizes
// them then ([Engine.floorsOn]), so that its next start isn't refused over them. A node that sized no lines (its memory unread) is held to none.
//
// ITS LINES STAY AS THEY ARE UNTIL THAT START. What the buffers take until then comes out of what the Go runtime may hold, whose limit counts
// them.
func (e *Engine) memoryHolds(files config.StoreObjects) error {
	sized := e.boxMemory.Load()
	if sized == nil {
		return nil
	}
	m := nodememory.Memory{Bytes: sized.memory, From: sized.from}
	if err := e.floorsOn(e.boot, e.budgetWith(files), m, sized.gitlet); err != nil {
		return fmt.Errorf("this node's memory can't keep its floors with the buffers of %s beside those of the store that the company's files are "+
			"in, both of which it holds until every file has moved: %w", files.Identity(), err)
	}
	return nil
}

// budgetWith is this node's work ([Engine.budgetNode]) with files beside the stores that it has, and WITH NO LINE FOR WHAT IT STARTS WITHOUT
// ([Engine.holdCompanyWork]): its agents' email, its modules' programs and Ask Crewlet's box.
func (e *Engine) budgetWith(files config.StoreObjects) nodebudget.Node {
	budget := e.budgetNode(e.boot, files)
	budget.Programs, budget.Assistant, budget.Email = false, false, 0
	return budget
}
