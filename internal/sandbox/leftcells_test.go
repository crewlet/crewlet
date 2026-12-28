//go:build unix

package sandbox

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
)

// reachesNone is a node whose company runs no local cell.
func reachesNone(Placement) bool { return false }

// restartedOver is the manager of a node started again as engine over root, its company
// running no local cell now.
func restartedOver(t *testing.T, rig *waiterRig, root string, engine EngineID) *Manager {
	t.Helper()
	cells, err := LeftCells(t.Context(), LocalOptions{StateDir: root, Engine: engine}, reachesNone)
	if err != nil {
		t.Fatalf("LeftCells: %v", err)
	}
	manager, err := NewManager(ManagerOptions{Retired: cells, Runners: map[string]Runner{"claude-code": rig.runner}})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	return manager
}

// runsIn records turnID's run as at work in box of cell.
func (r *waiterRig) runsIn(turnID string, box Sandbox, cell Placement) {
	r.t.Helper()
	ctx := r.t.Context()
	if _, err := r.pending.BeginLaunch(ctx, PendingRun{
		TurnID: turnID, AgentHandle: "swe", AgentID: sweID, Role: "SWE", Harness: "claude-code", CreatedAt: r.now,
	}, rigLease); err != nil {
		r.t.Fatalf("BeginLaunch: %v", err)
	}
	if err := r.pending.AttachSandbox(ctx, turnID, BoxRef{
		SandboxID: box.ID(), CommandID: "cmd-1", Placement: string(cell), Harness: "claude-code",
		PauseTTLSec: DefaultPauseTTL.Seconds(),
	}, rigLease); err != nil {
		r.t.Fatalf("AttachSandbox: %v", err)
	}
	r.suspend(turnID)
}

// A CELL THAT LEFT BOXES ON A HOST COMES BACK FOR THEM, and no other: not for a root
// with none, nor with another engine's alone, nor one something reaches already. The
// container cell comes back over the runtime that holds a box; where the host has none
// that does, the direct cell does, by which the box is said.
//
// NOT PARALLEL: a runtime is found on the process's PATH.
//
// Mutations, each red: count another engine's boxes; bring back a cell that is reached;
// take any runtime for the one that holds a box; bring back nothing for a box whose
// runtime is gone, or that says not whose it is; bring one back for a box being made.
func TestTheCellThatLeftBoxesOnAHostComesBack(t *testing.T) {
	mine := engineOf()
	docker := func(t *testing.T, root string) buildRuntime {
		runtime := newBuildRuntime(t, "docker", root)
		cell := runtime.cell(root, nil)
		cell.opts.Engine = mine
		mustCreate(t, cell, Spec{TurnID: "t-1", Placement: Container})
		return runtime
	}
	for name, tc := range map[string]struct {
		leave   func(t *testing.T, root string) (path string)
		reached []Placement
		want    []Placement
	}{
		"no box": {leave: func(*testing.T, string) string { return "" }},
		"a direct box": {want: []Placement{Direct}, leave: func(t *testing.T, root string) string {
			mustCreate(t, directOf(t, root, mine), Spec{TurnID: "t-1"})
			return ""
		}},
		"a direct box, in a cell that is reached": {reached: []Placement{Direct}, leave: func(t *testing.T, root string) string {
			mustCreate(t, directOf(t, root, mine), Spec{TurnID: "t-1"})
			return ""
		}},
		"another engine's": {leave: func(t *testing.T, root string) string {
			mustCreate(t, directOf(t, root, engineOf()), Spec{TurnID: "t-1"})
			return ""
		}},
		"a box that says not whose it is": {want: []Placement{Direct}, leave: func(t *testing.T, root string) string {
			box := mustCreate(t, directOf(t, root, mine), Spec{TurnID: "t-1"})
			if err := os.Remove(layoutOf(t, box).makerFile()); err != nil {
				t.Fatal(err)
			}
			ageBox(t, box, 2*minReapAge)
			return ""
		}},
		"a box somebody is making": {leave: func(t *testing.T, root string) string {
			box := mustCreate(t, directOf(t, root, engineOf()), Spec{TurnID: "t-1"})
			if err := os.Remove(layoutOf(t, box).makerFile()); err != nil {
				t.Fatal(err)
			}
			return ""
		}},
		"a container box": {want: []Placement{Container}, leave: func(t *testing.T, root string) string {
			return docker(t, root).dir
		}},
		"a container box, in a cell that is reached": {reached: []Placement{Container}, leave: func(t *testing.T, root string) string {
			return docker(t, root).dir
		}},
		"a container box whose runtime is gone": {want: []Placement{Direct}, leave: func(t *testing.T, root string) string {
			docker(t, root)
			return ""
		}},
		"a container box in the runtime's other daemon": {want: []Placement{Direct}, leave: func(t *testing.T, root string) string {
			cell := newBuildRuntime(t, "docker", root).cell(root, map[string]string{"DOCKER_HOST": "tcp://build.example.com:2376"})
			cell.opts.Engine = mine
			mustCreate(t, cell, Spec{TurnID: "t-1", Placement: Container})
			return newBuildRuntime(t, "docker", root).dir
		}},
		"a container box whose runtime had its address given": {want: []Placement{Container}, leave: func(t *testing.T, root string) string {
			runtime := newBuildRuntime(t, "docker", root)
			cell := runtime.cell(root, respelt)
			cell.opts.Engine = mine
			mustCreate(t, cell, Spec{TurnID: "t-1", Placement: Container})
			return runtime.dir
		}},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			found := tc.leave(t, root)
			if found == "" {
				found = t.TempDir() // A host with no runtime.
			}
			t.Setenv("PATH", found)
			cells, err := LeftCells(t.Context(), LocalOptions{StateDir: root, Engine: mine},
				func(p Placement) bool { return slices.Contains(tc.reached, p) })
			if got := slices.Sorted(maps.Keys(cells)); err != nil || !slices.Equal(got, tc.want) {
				t.Errorf("LeftCells = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

// A ROOT THAT CANNOT BE READ IS NOT AN EMPTY ONE, nor is one read by an engine that
// cannot tell which it is: either is an error, which its caller asks past later.
//
// Mutations, each red: answer no cells for a root that does not list, or for an id
// that does not read.
func TestARootThatCannotBeReadIsNotAnEmptyOne(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	boxes := filepath.Join(root, "boxes")
	if err := os.WriteFile(boxes, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if cells, err := LeftCells(t.Context(), LocalOptions{StateDir: root, Engine: engineOf()}, reachesNone); err == nil {
		t.Errorf("a root that does not list has the cells %v", cells)
	}
	if err := os.Remove(boxes); err != nil {
		t.Fatal(err)
	}
	mustCreate(t, directOf(t, root, engineOf()), Spec{TurnID: "t-1"})
	unread := errors.New("the id could not be read")
	lost := func() (uuid.UUID, error) { return uuid.Nil, unread }
	if cells, err := LeftCells(t.Context(), LocalOptions{StateDir: root, Engine: lost}, reachesNone); !errors.Is(err, unread) {
		t.Errorf("an engine that cannot tell which it is has the cells %v, %v", cells, err)
	}
}

// A RUNTIME THAT DOES NOT ANSWER HAS NOT SAID IT HOLDS NO BOX: that is an error, which
// its caller asks past later, beside the cell the root's direct boxes bring back.
//
// NOT PARALLEL: a runtime is found on the process's PATH.
//
// Mutations, each red: take no answer for a runtime that is gone; answer no cells beside
// the error; ask it box by box.
func TestARuntimeThatDoesNotAnswerIsAskedForItsBoxesAgain(t *testing.T) {
	root, mine := t.TempDir(), engineOf()
	runtime := newBuildRuntime(t, "docker", root)
	cell := runtime.cell(root, respelt)
	cell.opts.Engine = mine
	for _, turn := range []string{"t-1", "t-2"} {
		mustCreate(t, cell, Spec{TurnID: turn, Placement: Container})
	}
	t.Setenv("PATH", runtime.dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	cells := func() ([]Placement, error) {
		left, err := LeftCells(t.Context(), LocalOptions{StateDir: root, Engine: mine}, reachesNone)
		return slices.Sorted(maps.Keys(left)), err
	}

	runtime.having(t, "silent")
	before := runtime.listings(t)
	if got, err := cells(); err == nil || len(got) != 0 {
		t.Errorf("LeftCells = %v, %v; want no cell told, and why", got, err)
	}
	if asked := runtime.listings(t) - before; asked != 1 {
		t.Errorf("the runtime was asked %d times, want once", asked)
	}
	mustCreate(t, directOf(t, root, mine), Spec{TurnID: "t-direct"})
	if got, err := cells(); err == nil || !slices.Equal(got, []Placement{Direct}) {
		t.Errorf("LeftCells = %v, %v; want the direct cell, and why no other", got, err)
	}
	runtime.lacking(t, "silent")
	if got, err := cells(); err != nil || !slices.Equal(got, []Placement{Container, Direct}) {
		t.Errorf("once it answers, LeftCells = %v, %v; want both cells", got, err)
	}
}

// A NODE'S RUNS OUTLIVE THE RESTART THAT DROPPED THEIR CELL: a job still running in it
// is collected, a parked one keeps its box to its pause TTL, and the box of a run no
// row names goes. No new box is made there.
//
// Mutations, each red: start the manager without the retired cells; provision through
// one of them.
func TestARunOutlivesARestartThatDroppedItsCell(t *testing.T) {
	t.Parallel()
	rig := newWaiterRig(t)
	root := t.TempDir()
	mine := engineOf()
	before := directOf(t, root, mine)
	boxOf := func(turn string) Sandbox { return mustCreate(t, before, Spec{TurnID: turn}) }
	working, parked, orphan := boxOf("t-working"), boxOf("t-parked"), boxOf("t-gone")
	rig.runsIn("t-working", working, Direct)
	rig.runsIn("t-parked", parked, Direct)
	rig.park("t-parked")

	rig.manager = restartedOver(t, rig, root, mine)
	rig.current.Store(rig.manager)
	if fired := rig.tick(); fired != 0 {
		t.Errorf("a job still at work in the dropped cell fired %d completions", fired)
	}
	if !gone(layoutOf(t, orphan)) {
		t.Error("the box of a run no row names outlived the sweep")
	}
	if gone(layoutOf(t, parked)) {
		t.Error("a parked run's box went inside its pause TTL")
	}

	rig.runner.Finish(Result{Success: true})
	if fired := rig.tick(); fired != 1 {
		t.Errorf("the finished job of the dropped cell fired %d completions, want 1", fired)
	}
	rig.now = rig.now.Add(DefaultPauseTTL + time.Minute)
	rig.tick()
	if !gone(layoutOf(t, parked)) {
		t.Error("a parked run's box outlived its pause TTL")
	}
	var refused *ConfigError
	_, _, err := rig.manager.Acquire(t.Context(), Spec{Placement: Direct, Harness: "claude-code", TurnID: "t-new"}, nil)
	if !errors.As(err, &refused) {
		t.Errorf("a run launched in a cell the company does not run answered %v, want the configuration's refusal", err)
	}
}

// A CELL CONFIGURED AGAIN HAS ONE BACKEND, the one configured: the retired one goes,
// and what is found left there later does not bring a second.
//
// Mutations, each red: keep the retired backend beside the configured one; retire a
// cell that is configured, or one that is retired already.
func TestACellConfiguredAgainHasOneBackend(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	root := t.TempDir()
	mine := engineOf()
	runners := map[string]Runner{"claude-code": rig.runner}
	manager := func(opts ManagerOptions) *Manager {
		opts.Runners = runners
		m, err := NewManager(opts)
		if err != nil {
			t.Fatalf("NewManager: %v", err)
		}
		return m
	}
	backends := func(when string, want ...*Local) {
		t.Helper()
		if got := rig.coordinator.Manager().here(); !slices.Equal(got, want) {
			t.Errorf("%s the root has the backends %p, want %p", when, got, want)
		}
	}
	left, again, configured := directOf(t, root, mine), directOf(t, root, mine), directOf(t, root, mine)
	rig.coordinator.manager = manager(ManagerOptions{Providers: map[Placement]Provider{Kubernetes: NewFakeProvider()}})
	rig.coordinator.Retire(map[Placement]Provider{Direct: left})
	backends("once its boxes are found", left)
	rig.coordinator.Retire(map[Placement]Provider{Direct: again})
	backends("found again", left)
	rig.coordinator.SetManager(manager(ManagerOptions{Providers: map[Placement]Provider{Direct: configured}}))
	backends("configured again", configured)
	rig.coordinator.Retire(map[Placement]Provider{Direct: again})
	backends("found once configured", configured)
}

// THE ORPHAN REAPER NEEDS NO LAUNCH where no box is made any more: what a crash left
// with neither a run nor a check goes by the manager's own call.
//
// Mutation: reap the configured cells' alone, and the box stays.
func TestTheOrphanReaperRunsWithoutALaunch(t *testing.T) {
	t.Parallel()
	rig := newWaiterRig(t)
	root := t.TempDir()
	mine := engineOf()
	before := directOf(t, root, mine)
	orphan, fresh := mustCreate(t, before, Spec{}), mustCreate(t, before, Spec{})
	ageBox(t, orphan, 2*DefaultHostGrace)

	restartedOver(t, rig, root, mine).ReapOrphans(t.Context())
	if !gone(layoutOf(t, orphan)) {
		t.Error("a box that names nothing and nothing uses outlived the host grace")
	}
	if gone(layoutOf(t, fresh)) {
		t.Error("a box used within the host grace was reaped")
	}
}
