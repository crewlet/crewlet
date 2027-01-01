package engine

import (
	"context"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// WHAT THIS NODE LACKS OF WHAT THE AGENTS NEED (seatneeds.go): whether a program is on its PATH, a box
// starts, anything signs a model in. Its presence row says it ([node.Config.Lacks]), and every node goes
// by that as it deals the agents out.
//
// A fact of this machine, which nobody else has to agree on, so it is kept in memory and read anew at a
// boot, at each apply and every [lacksInterval], in the runner probe's loop (runnerprobe.go): a cell is a
// thing like the others, and its probe comes before the reading that goes by it.
//
// NO AGENT IS TAKEN ON A COMPANY WHOSE NEEDS WERE NOT LOOKED UP HERE ([Engine.admitsSeats]), or a node
// that has just started, or a model that just moved to another harness, would take agents that fail here.

const (
	// lacksInterval is how often the machine is read: an agent comes soon after a person signed a
	// server in or installed what it lacked there, and a reading is a few looks at files.
	lacksInterval = 15 * time.Second

	// goneAfter is how long what was there is missed before the node says it is gone: long enough that
	// two probes in a row have found a cell so, and a daemon that restarts or a harness that replaces
	// itself moves no agent.
	goneAfter = 2 * runnerProbeInterval
)

// seatLacks is what one reading found missing of what the seats of the company need.
type seatLacks struct {
	of    *Company
	lacks []placement.Thing
}

// lacksReading is this node's latest reading, and what the loop that takes it goes by.
type lacksReading struct {
	latest atomic.Pointer[seatLacks]

	// What follows is the loop's alone.

	// found is when each thing that is asked for was last there.
	found map[placement.Thing]time.Time

	// path is PATH as a run in a direct box has it, nil until it is asked for anew ([Engine.boxPath]),
	// and pathUnread what last kept it from being known.
	path       *string
	pathUnread string
}

// seatLacks is what this node's row says it lacks.
func (e *Engine) seatLacks() []placement.Thing {
	if r := e.lacks.latest.Load(); r != nil {
		return r.lacks
	}
	return nil
}

// lacksProbed reports whether this node lacks something that a probe finds, a cell or a program as a run's
// shell has it: an agent may wait for it, so it is asked for at each reading, as a program is.
func (e *Engine) lacksProbed() bool {
	return slices.ContainsFunc(e.seatLacks(), func(t placement.Thing) bool {
		return t.Kind() == placement.CellThing || t.Kind() == placement.BoxProgramThing
	})
}

// itself is what this node is for whoever asks where an agent may go, whether or not its presence row has
// landed: its profile, and what its machine is without.
func (e *Engine) itself() placement.NodeProfile {
	me := e.profile
	me.Lacks = e.seatLacks()
	return me
}

// admitsSeats is the seat-claim gate: this node has looked up what the running company's seats need,
// and a copy of the company's records serves them ([Engine.StateLogHydrated]).
func (e *Engine) admitsSeats(ctx context.Context) bool {
	if r := e.lacks.latest.Load(); r == nil || r.of != e.Company() {
		log.DebugContext(ctx, "seat_admission_withheld", "reason", "machine_unread",
			"detail", "what the company's seats need of this node is being looked up")
		return false
	}
	return e.StateLogHydrated(ctx)
}

// readLacks reads what this node lacks of what c's seats need, and has the seats claimed that waited
// for it. A node that runs no seats lacks nothing, and looks for nothing.
func (e *Engine) readLacks(ctx context.Context, c *Company) {
	if !e.profile.RunsSeats() {
		e.lacks.latest.Store(&seatLacks{of: c})
		return
	}
	now := time.Now()
	found := map[placement.Thing]time.Time{}
	var missing []placement.Thing // all of it: a row has room for so many
	lacks := placement.Lacking(c.Seats(), func(t placement.Thing) bool {
		at, was := e.lacks.found[t]
		if e.has(ctx, c, t) {
			at, was = now, true
		}
		if was {
			found[t] = at
		}
		if was && now.Sub(at) < goneAfter {
			return true
		}
		missing = append(missing, t)
		return false
	})
	if ctx.Err() != nil {
		return // the node stops: what could not be asked any more is not missing
	}
	e.lacks.found = found
	before := e.lacks.latest.Swap(&seatLacks{of: c, lacks: lacks})
	if before == nil && len(missing) > 0 || before != nil && !slices.Equal(before.lacks, lacks) {
		log.InfoContext(ctx, "node_lacks", "missing", missing,
			"detail", "what the company's agents work with that this node does not have: one whose work runs in "+
				"nothing else is not given to this node, and one whose model is not signed in here goes to a node "+
				"where it is")
	}
	e.nudgeAdmission()
}

// has reports whether t is on this machine now.
func (e *Engine) has(ctx context.Context, c *Company, t placement.Thing) bool {
	switch t.Kind() {
	case placement.CellThing:
		return cellStarts(e.runnerStatus(), config.Placement(t.Name()))
	case placement.ProgramThing:
		_, err := exec.LookPath(t.Name())
		return err == nil
	case placement.BoxProgramThing:
		return onPath(e.boxPath(ctx), t.Name())
	case placement.SignInThing:
		provider, _ := c.Models.Provider(t.Name())
		agent, isHarness := provider.(*harness.Provider)
		return !isHarness || agent.SignedOut(ctx) == nil
	}
	return true
}

// cellStarts reports whether a box starts in cell, as the last probe found.
func cellStarts(probed *coord.RunnerStatus, cell config.Placement) bool {
	if probed == nil {
		return true
	}
	switch cell {
	case config.PlacementDirect:
		return probed.Direct.State == coord.RunnerReady
	case config.PlacementContainer:
		return probed.Container.State == coord.RunnerReady
	case config.PlacementKubernetes:
		return probed.Kubernetes.State == coord.RunnerReady
	}
	return true
}

// onPath reports whether a shell whose PATH is path finds the program called name, and, where path is
// not known, whether the engine does.
func onPath(path, name string) bool {
	if path == "" || strings.ContainsRune(name, filepath.Separator) {
		_, err := exec.LookPath(name)
		return err == nil
	}
	return slices.ContainsFunc(filepath.SplitList(path), func(dir string) bool {
		if !filepath.IsAbs(dir) {
			return false // where the run stands, which no machine has
		}
		_, err := exec.LookPath(filepath.Join(dir, name))
		return err == nil
	})
}

// boxPath is PATH as a run in a direct box has it here ([sandbox.DirectPath]), "" where that is not
// known: a login shell's answer, which stands until the next probe of the cells.
func (e *Engine) boxPath(ctx context.Context) string {
	l := &e.lacks
	if l.path == nil {
		path, err := sandbox.DirectPath(ctx)
		if ctx.Err() != nil {
			return ""
		}
		l.path = &path
		l.pathUnread = sayFailing(ctx, l.pathUnread, err, "direct_box_path_unread", "direct_box_path_read_again",
			"which programs a run in a direct box finds on this node is not known, so this node goes by those "+
				"the engine finds")
	}
	return *l.path
}
