//go:build unix

package sandbox

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// engineOf is an engine's id on its host, the same at every ask.
func engineOf() EngineID {
	id := uuid.New()
	return func() (uuid.UUID, error) { return id, nil }
}

// directOf is engine's direct cell over root.
func directOf(t *testing.T, root string, engine EngineID) *Local {
	t.Helper()
	local, err := NewLocal(LocalOptions{Placement: Direct, StateDir: root, Engine: engine})
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	return local
}

// madeBy records on a box a case plants by hand that l made it, as a launch does.
func madeBy(t *testing.T, l *Local, layout boxLayout) {
	t.Helper()
	if err := os.MkdirAll(layout.records(), 0o700); err != nil {
		t.Fatal(err)
	}
	made, err := l.maker()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeMaker(layout, made); err != nil {
		t.Fatal(err)
	}
}

// managerOver is a manager of the one cell l.
func managerOver(t *testing.T, l *Local) *Manager {
	t.Helper()
	m, err := NewManager(ManagerOptions{
		Providers: map[Placement]Provider{l.opts.Placement: l}, DefaultPlacement: l.opts.Placement,
		Runners: map[string]Runner{"claude-code": NewFakeRunner("claude-code")},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	return m
}

// AN ENGINE'S SWEEP TAKES ITS OWN BOXES ALONE from a root two engines share: a run
// is in no row of the other's, so its box would read as one no run names and go
// under its job. Its checks' and its kept boxes' the same.
//
// Mutations, each red: list a box whoever made it, among the runs' or among the
// checks'; list a kept box whoever keeps it; record no engine on a box.
func TestAnEngineSweepsOnlyItsOwnBoxesOffASharedRoot(t *testing.T) {
	t.Parallel()
	rig := newWaiterRig(t)
	root := t.TempDir()
	mine, theirs := engineOf(), engineOf()
	here, there := directOf(t, root, mine), directOf(t, root, theirs)
	orphan := mustCreate(t, here, Spec{TurnID: "t-gone"})
	running := mustCreate(t, there, Spec{TurnID: "t-theirs"})
	checked := mustCreate(t, here, Spec{Check: "attempt-1"})
	mustCreate(t, there, Spec{Check: "attempt-theirs"})

	manager := managerOver(t, here)
	boxes, err := manager.HostBoxes(t.Context())
	if err != nil || len(boxes) != 1 || boxes[0].SandboxID != orphan.ID() {
		t.Errorf("HostBoxes = %+v, %v; want this engine's %s alone", boxes, err, orphan.ID())
	}
	checks, err := manager.CheckBoxes(t.Context())
	if err != nil || len(checks) != 1 || checks[0].SandboxID != checked.ID() {
		t.Errorf("CheckBoxes = %+v, %v; want this engine's %s alone", checks, err, checked.ID())
	}
	rig.manager = manager
	rig.current.Store(manager)
	rig.tick()
	if !gone(layoutOf(t, orphan)) {
		t.Error("the box of this engine that no run names outlived its sweep")
	}
	if gone(layoutOf(t, running)) {
		t.Error("another engine's box went with this one's sweep")
	}

	at := time.Now().UTC()
	for whose, engine := range map[string]EngineID{"mine": mine, "theirs": theirs} {
		files, err := NewKeptFiles(root, engine)
		if err != nil {
			t.Fatal(err)
		}
		if err := files.Keep(t.Context(), keptRecord("box-"+whose, "turn-"+whose, at)); err != nil {
			t.Fatal(err)
		}
	}
	files, err := NewKeptFiles(root, mine)
	if err != nil {
		t.Fatal(err)
	}
	if kept, err := files.List(t.Context()); err != nil || len(kept) != 1 || kept[0].Box != "box-mine" {
		t.Errorf("the kept boxes are %+v, %v; want this engine's alone", kept, err)
	}
}

// AN ENGINE THAT CANNOT TELL WHICH ONE IT IS JUDGES NO BOX, and makes none, which
// nobody could tell for its own later: the launch and the cell's readiness say why,
// and the next box is made once the id reads, with no restart.
//
// Mutations, each red: take an unread id for the engine alone on its root; make
// the box without its record; call the cell ready.
func TestAnEngineThatCannotTellWhichItIsTouchesNoBox(t *testing.T) {
	t.Parallel()
	rig := newWaiterRig(t)
	root := t.TempDir()
	left := mustCreate(t, directOf(t, root, nil), Spec{TurnID: "t-gone"})
	unread := errors.New("the id could not be read")
	readable := false
	mine := engineOf()
	lost := func() (uuid.UUID, error) {
		if !readable {
			return uuid.Nil, unread
		}
		return mine()
	}
	local := directOf(t, root, lost)
	manager := managerOver(t, local)

	if boxes, err := manager.HostBoxes(t.Context()); len(boxes) != 0 || err == nil || !strings.Contains(err.Error(), unread.Error()) {
		t.Errorf("HostBoxes = %+v, %v; want none, and why", boxes, err)
	}
	if checks, err := manager.CheckBoxes(t.Context()); len(checks) != 0 || err == nil {
		t.Errorf("CheckBoxes = %+v, %v; want none, and why", checks, err)
	}
	if lefts, err := manager.Left(t.Context()); len(lefts) != 0 || err == nil {
		t.Errorf("Left = %+v, %v; want none, and why", lefts, err)
	}
	rig.manager = manager
	rig.current.Store(manager)
	rig.tick()
	if gone(layoutOf(t, left)) {
		t.Error("a box went, of an engine this one could not tell from itself")
	}
	if _, err := local.Create(t.Context(), Spec{TurnID: "t-new"}); err == nil || !strings.Contains(err.Error(), unread.Error()) {
		t.Errorf("Create = %v; want it refused, and why", err)
	}
	for cell, probe := range map[string]CellProbe{"direct": ProbeDirect(root, lost),
		"container": ProbeContainer(t.Context(), nil, "docker", nil, lost)} {
		if probe.Ready || probe.Fix == "" || !strings.Contains(probe.Detail, unread.Error()) {
			t.Errorf("the %s cell reads %+v; want it not ready, and why", cell, probe)
		}
	}
	if boxes := boxesUnder(t, local); len(boxes) != 1 {
		t.Errorf("%d boxes lie under the root, want the one that did before", len(boxes))
	}
	files, err := NewKeptFiles(root, lost)
	if err != nil {
		t.Fatal(err)
	}
	if err := files.Keep(t.Context(), keptRecord("box-1", "turn-1", time.Now().UTC())); !errors.Is(err, unread) {
		t.Errorf("Keep = %v, want it refused", err)
	}
	if kept, err := files.List(t.Context()); !errors.Is(err, unread) {
		t.Errorf("List = %+v, %v; want it refused", kept, err)
	}

	readable = true
	mustCreate(t, local, Spec{TurnID: "t-new"})
	if probe := ProbeDirect(root, lost); !probe.Ready {
		t.Errorf("once the id reads the cell is %+v", probe)
	}
}

// ONLY THE RUNTIME THAT HOLDS A BOX'S CONTAINER ENDS THE BOX: another one, or the
// same with other settings, never had it and says it is gone, and its files would
// go under a job still running. One that does not say which is left as well.
//
// THE SAME ONE WITH ITS ADDRESS WRITTEN OUT holds it, and lists it.
//
// Mutations, each red: ask whichever runtime this node has, in a kill, a connect,
// a take, a scrub or the listing; take a box without the record for this runtime's;
// go by the settings alone.
func TestABoxIsEndedOnlyThroughTheRuntimeThatHoldsIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		runtime  string
		declared map[string]string
		unsaid   bool
		reached  bool
	}{
		"the same runtime":            {runtime: "docker", reached: true},
		"the same, its address given": {runtime: "docker", declared: respelt, reached: true},
		"another runtime":             {runtime: "podman"},
		"the same, on another daemon": {runtime: "docker", declared: map[string]string{"DOCKER_HOST": "tcp://build.example.com:2376"}},
		"a box that does not say":     {runtime: "docker", unsaid: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			held := newBuildRuntime(t, "docker", root)
			box := mustCreate(t, held.cell(root, nil), Spec{TurnID: "t-1", Placement: Container})
			layout := layoutOf(t, box)
			if tc.unsaid {
				if err := os.Remove(layout.makerFile()); err != nil {
					t.Fatal(err)
				}
			}
			asked := held
			if !tc.reached && !tc.unsaid {
				asked = newBuildRuntime(t, tc.runtime, root)
			}
			local := asked.cell(root, tc.declared)

			boxes, err := managerOver(t, local).HostBoxes(t.Context())
			if err != nil || (len(boxes) == 1) != tc.reached {
				t.Errorf("HostBoxes = %+v, %v; want it listed: %v", boxes, err, tc.reached)
			}
			if _, err := local.Connect(t.Context(), box.ID()); errors.Is(err, errRuntimeElsewhere) == tc.reached {
				t.Errorf("Connect = %v; want it reached: %v", err, tc.reached)
			}
			kept := KeptBox{Box: box.ID(), Turn: "t-1", Placement: Container}
			if tc.reached {
				if _, outcome, err := local.TakeBox(t.Context(), kept, Spec{TurnID: "t-2"}); err != nil ||
					outcome != executorkeep.BoxInPlace {
					t.Errorf("TakeBox = %q, %v; want it in place", outcome, err)
				}
			} else {
				if _, _, err := local.TakeBox(t.Context(), kept, Spec{TurnID: "t-2"}); !errors.Is(err, errRuntimeElsewhere) {
					t.Errorf("TakeBox = %v; want it refused", err)
				}
				if _, err := local.ScrubTaken(t.Context(), kept, nil); !errors.Is(err, errRuntimeElsewhere) {
					t.Errorf("ScrubTaken = %v; want it refused", err)
				}
			}
			err = local.Kill(t.Context(), box.ID())
			if (err == nil) != tc.reached || !tc.reached && !errors.Is(err, errRuntimeElsewhere) {
				t.Errorf("Kill = %v; want it reached: %v", err, tc.reached)
			}
			if absent(err) {
				t.Errorf("Kill = %v, which reads as a box that is not there", err)
			}
			if gone(layout) != tc.reached || held.holds(layout) == tc.reached {
				t.Errorf("its files are gone: %v, its container kept: %v; want it ended: %v", gone(layout),
					held.holds(layout), tc.reached)
			}
		})
	}
}

// A RUNTIME THAT DOES NOT ANSWER SAYS NOTHING OF A BOX made through one set up
// otherwise: neither that it is gone nor that it is another's. The box stays, unlisted
// and unsaid, until the runtime answers, once for all of them.
//
// Mutations, each red: take no answer for the box's runtime, or for another; wrap a
// missing command's error; ask it box by box; say nothing of it.
func TestARuntimeThatDoesNotAnswerLosesNoBox(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		quiet, back func(t *testing.T, r buildRuntime)
	}{
		"its daemon silent": {
			quiet: func(t *testing.T, r buildRuntime) { r.having(t, "silent") },
			back:  func(t *testing.T, r buildRuntime) { r.lacking(t, "silent") },
		},
		"its command missing": {
			quiet: func(t *testing.T, r buildRuntime) { mustRename(t, r.path, r.path+".aside") },
			back:  func(t *testing.T, r buildRuntime) { mustRename(t, r.path+".aside", r.path) },
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			held := newBuildRuntime(t, "docker", root)
			var boxes []Sandbox
			for _, turn := range []string{"t-1", "t-2", "t-3"} {
				boxes = append(boxes, mustCreate(t, held.cell(root, nil), Spec{TurnID: turn, Placement: Container}))
			}
			local := held.cell(root, respelt)
			manager := managerOver(t, local)
			id := boxes[0].ID()
			kept := KeptBox{Box: id, Turn: "t-1", Placement: Container}

			tc.quiet(t, held)
			if listed, err := manager.HostBoxes(t.Context()); len(listed) != 0 || err == nil {
				t.Errorf("HostBoxes = %+v, %v; want none, and why", listed, err)
			}
			if left, err := manager.Left(t.Context()); len(left) != 0 || err == nil {
				t.Errorf("Left = %+v, %v; want none, and why", left, err)
			}
			for step, err := range map[string]error{
				"Connect":    second(local.Connect(t.Context(), id)),
				"TakeBox":    third(local.TakeBox(t.Context(), kept, Spec{TurnID: "t-4"})),
				"ScrubTaken": second(local.ScrubTaken(t.Context(), kept, nil)),
				"Kill":       local.Kill(t.Context(), id),
			} {
				if err == nil || errors.Is(err, errRuntimeElsewhere) || errors.Is(err, ErrBoxGone) || absent(err) {
					t.Errorf("%s = %v; want it not told, neither gone nor another runtime's", step, err)
				}
			}
			for _, box := range boxes {
				if layout := layoutOf(t, box); gone(layout) || !held.holds(layout) {
					t.Errorf("box %s is gone: %v, its container kept: %v", box.ID(), gone(layout), held.holds(layout))
				}
			}

			tc.back(t, held)
			before := held.listings(t)
			if listed, err := manager.HostBoxes(t.Context()); len(listed) != len(boxes) || err != nil {
				t.Errorf("once it answers, HostBoxes = %+v, %v; want all %d", listed, err, len(boxes))
			}
			if asked := held.listings(t) - before; asked != 1 {
				t.Errorf("the runtime was asked %d times for one pass, want once", asked)
			}
		})
	}
}

// A RUNTIME THAT THE ENGINE DOESN'T FIND MAKES NO BOX ANOTHER'S, whichever holds it: the box is handed
// back, whatever is asked of it fails by what is missing and what to do, and it goes on once that is there
// again. A run whose box can't be had is given up after a minute, and its container would work on. Whether a
// box of the other runtime is a cell's can't be told until that cell's own is found.
//
// Mutations, each red: take the runtime that isn't there for docker, or for any; start its command all
// the same.
func TestABoxWaitsForARuntimeThatIsNotFound(t *testing.T) {
	for name, other := range map[string]string{"docker": "podman", "podman": "docker"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			held := newBuildRuntime(t, name, root)
			box := mustCreate(t, held.cell(root, nil), Spec{TurnID: "t-1", Placement: Container})
			layout := layoutOf(t, box)
			lateCell := func(wanted string) *Local {
				return &Local{opts: LocalOptions{Placement: Container, Image: "img"}, root: root,
					cli: containerCLI{late: &lateRuntime{wanted: wanted}}}
			}
			again := lateCell("")
			asked := func(when string, want error) {
				t.Helper()
				reached, err := again.Connect(t.Context(), box.ID())
				if err != nil {
					t.Fatalf("%s, Connect = %v; want the box", when, err)
				}
				_, err = reached.Exec(t.Context(), "true", ExecOptions{})
				if !errors.Is(err, want) || want != nil && !errors.As(err, new(*LocalError)) {
					t.Errorf("%s, Exec = %v; want %v, and what to do about it", when, err, want)
				}
			}

			t.Setenv("PATH", t.TempDir())
			asked("with its runtime not found", exec.ErrNotFound)
			_, err := lateCell(other).Connect(t.Context(), box.ID())
			if err == nil || errors.Is(err, errRuntimeElsewhere) || errors.Is(err, ErrBoxGone) {
				t.Errorf("for a cell of %s, which isn't found either, Connect = %v; want that it can't be told", other, err)
			}
			if err := again.Kill(t.Context(), box.ID()); !errors.Is(err, exec.ErrNotFound) {
				t.Errorf("Kill = %v; want what is missing", err)
			}
			if gone(layout) || !held.holds(layout) {
				t.Errorf("the box is gone: %v, its container kept: %v; want both kept", gone(layout), held.holds(layout))
			}
			t.Setenv("PATH", held.dir)
			asked("found again", nil)
		})
	}
}

func second[T any](_ T, err error) error { return err }

func third[T, U any](_ T, _ U, err error) error { return err }

func mustRename(t *testing.T, from, to string) {
	t.Helper()
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
}

// A BOX WHOSE RUN CANNOT BE READ IS ITS OWN ENGINE'S TO REAP: it may be a run's
// that is parked, which nothing runs in, and only that engine's grace bounds it.
//
// Mutations, each red: reap one whoever made it; reap none.
func TestABoxWhoseRunCannotBeReadIsReapedByItsOwnEngineAlone(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	mine := engineOf()
	here := directOf(t, root, mine)
	spoilt := func(engine EngineID) boxLayout {
		box := mustCreate(t, directOf(t, root, engine), Spec{TurnID: "t-1"})
		layout := layoutOf(t, box)
		if err := os.WriteFile(layout.runFile(), []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
		ageBox(t, box, 2*DefaultHostGrace)
		return layout
	}
	own, other := spoilt(mine), spoilt(engineOf())
	mustCreate(t, here, Spec{TurnID: "t-new"})
	if !gone(own) {
		t.Error("this engine's idle box whose run cannot be read outlived the host grace")
	}
	if gone(other) {
		t.Error("another engine's box whose run cannot be read was reaped")
	}
}

// WHAT NOTHING HERE REMOVES IS SAID, and why, and what somebody here removes is
// not: a run's box, a check's, and one that names neither.
//
// Mutations, each red: drop any case of leftWhy; say another engine's as a box to
// see to; say a box its sweep takes.
func TestABoxNothingRemovesIsSaidWithItsReason(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	mine := engineOf()
	here := directOf(t, root, mine)
	runtime := newBuildRuntime(t, "podman", root)
	spoil := func(at string) {
		t.Helper()
		if err := os.WriteFile(at, []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string]LeftBox{}
	left := func(box Sandbox, why string, others bool) {
		want[box.ID()] = LeftBox{SandboxID: box.ID(), Path: layoutOf(t, box).root, Why: why, Others: others}
	}
	contained := func(box Sandbox, why, cli string) {
		left(box, why, false)
		w := want[box.ID()]
		w.Container, w.CLI = ContainerPrefix+box.ID(), cli
		want[box.ID()] = w
	}

	mustCreate(t, here, Spec{TurnID: "t-1"})
	mustCreate(t, here, Spec{Check: "attempt-1"})
	mustCreate(t, here, Spec{})
	mustCreate(t, directOf(t, root, engineOf()), Spec{})
	left(mustCreate(t, directOf(t, root, engineOf()), Spec{TurnID: "t-theirs"}), "another engine", true)
	unread := mustCreate(t, here, Spec{TurnID: "t-unread"})
	spoil(layoutOf(t, unread).runFile())
	left(unread, "what it was made for cannot be read", false)
	unsaid := mustCreate(t, here, Spec{TurnID: "t-unsaid"})
	if err := os.Remove(layoutOf(t, unsaid).makerFile()); err != nil {
		t.Fatal(err)
	}
	left(unsaid, "does not say which engine", false)
	garbled := mustCreate(t, here, Spec{TurnID: "t-garbled"})
	spoil(layoutOf(t, garbled).makerFile())
	left(garbled, "what made it cannot be read", false)
	cell := runtime.cell(root, nil)
	cell.opts.Engine = mine
	contained(mustCreate(t, cell, Spec{TurnID: "t-contained", Placement: Container}), "podman", "podman")
	unsaid = mustCreate(t, cell, Spec{TurnID: "t-contained-unsaid", Placement: Container})
	if err := os.Remove(layoutOf(t, unsaid).makerFile()); err != nil {
		t.Fatal(err)
	}
	contained(unsaid, "does not say which engine", "")

	got, err := managerOver(t, here).Left(t.Context())
	if err != nil {
		t.Fatalf("Left: %v", err)
	}
	for _, box := range got {
		w, ok := want[box.SandboxID]
		if !ok || box.Path != w.Path || box.Others != w.Others || !strings.Contains(box.Why, w.Why) ||
			box.Container != w.Container || box.CLI != w.CLI {
			t.Errorf("says %+v, want %+v", box, w)
		}
		delete(want, box.SandboxID)
	}
	for _, w := range want {
		t.Errorf("does not say %+v", w)
	}

	// On a node that runs the container cell alone.
	alone := t.TempDir()
	run := mustCreate(t, directOf(t, alone, mine), Spec{TurnID: "t-direct"})
	cell = newBuildRuntime(t, "docker", alone).cell(alone, nil)
	cell.opts.Engine = mine
	m := managerOver(t, cell)
	if boxes, err := m.HostBoxes(t.Context()); err != nil || len(boxes) != 0 {
		t.Errorf("HostBoxes = %+v, %v; want none this node could end", boxes, err)
	}
	if got, err := m.Left(t.Context()); err != nil || len(got) != 1 || got[0].SandboxID != run.ID() || got[0].Others ||
		!strings.Contains(got[0].Why, "direct cell") {
		t.Errorf("Left = %+v, %v; want the direct box, and why", got, err)
	}
}

// A BOX REMOVED WHILE IT IS READ IS NOBODY'S TO SEE TO, and is not said.
//
// Mutation: say what the first reads found.
func TestABoxRemovedWhileItIsReadIsNotSaid(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	mine := engineOf()
	layout := layoutOf(t, mustCreate(t, directOf(t, root, mine), Spec{TurnID: "t-1"}))
	engine, err := mine()
	if err != nil {
		t.Fatal(err)
	}
	stands := true
	reached := func(Placement, string) (bool, error) {
		if !stands {
			if err := removeBox(layout); err != nil {
				t.Fatal(err)
			}
		}
		return false, nil
	}
	if box, err := leftBox(layout, engine, reached); err != nil || box.Why == "" {
		t.Fatalf("the premise: leftBox = %+v, %v; want the standing box said", box, err)
	}
	stands = false
	if box, err := leftBox(layout, engine, reached); err != nil || box.Why != "" {
		t.Errorf("leftBox = %+v, %v; want nothing of a box that went", box, err)
	}
}

// A LEFT BOX IS SAID WITH HOW TO REMOVE IT, its container by name: with its directory
// alone gone, nothing finds the container again.
//
// Mutations, each red: name no container; give its command for a direct box.
func TestALeftBoxIsSaidWithItsContainer(t *testing.T) {
	root := t.TempDir()
	mine := engineOf()
	here := directOf(t, root, mine)
	cell := newBuildRuntime(t, "podman", root).cell(root, nil)
	cell.opts.Engine = mine
	contained := mustCreate(t, cell, Spec{TurnID: "t-contained", Placement: Container})
	var unsaid []Sandbox
	for _, box := range []Sandbox{
		mustCreate(t, cell, Spec{TurnID: "t-unsaid", Placement: Container}),
		mustCreate(t, here, Spec{TurnID: "t-direct"}),
	} {
		if err := os.Remove(layoutOf(t, box).makerFile()); err != nil {
			t.Fatal(err)
		}
		unsaid = append(unsaid, box)
	}

	logs := captureLogs(t)
	var left LeftBoxes
	left.Say(t.Context(), managerOver(t, here), time.Now(), false)
	for box, want := range map[Sandbox]string{
		contained: "remove its container with `podman rm -f " + ContainerPrefix + contained.ID() + "` and delete its directory",
		unsaid[0]: "remove its container with the `rm -f` of the runtime it is in and delete its directory",
		unsaid[1]: "once nothing runs in it, delete its directory",
	} {
		var line string
		for l := range strings.Lines(logs.String()) {
			if strings.Contains(l, "msg=sandbox_box_left") && strings.Contains(l, "sandbox_id="+box.ID()) {
				line = l
			}
		}
		if !strings.Contains(line, want) || strings.Contains(line, "container="+ContainerPrefix+box.ID()) == (box == unsaid[1]) {
			t.Errorf("box %s is said as %q, want %q", box.ID(), line, want)
		}
	}
}

// A BOX THAT IS LEFT IS SAID ONCE AND THEN ONCE A DAY, a box to see to as a
// warning of its own, and another engine's in one line for all of them. One that
// is gone and back is said anew, and a pass that could not list forgets nothing.
//
// Mutations, each red: say it on every pass; say it once for good; say another
// engine's box by box; forget what was said where the root was not listed.
func TestALeftBoxIsSaidOnceADay(t *testing.T) {
	logs := captureLogs(t)
	root := t.TempDir()
	engine, unread := engineOf(), false
	here := directOf(t, root, func() (uuid.UUID, error) {
		if unread {
			return uuid.Nil, errors.New("the id could not be read")
		}
		return engine()
	})
	manager := managerOver(t, here)
	unsaid := mustCreate(t, here, Spec{TurnID: "t-unsaid"})
	if err := os.Remove(layoutOf(t, unsaid).makerFile()); err != nil {
		t.Fatal(err)
	}
	there := directOf(t, root, engineOf())
	mustCreate(t, there, Spec{TurnID: "t-1"})
	mustCreate(t, there, Spec{TurnID: "t-2"})

	var left LeftBoxes
	start := time.Now()
	says := func(after time.Duration, boxes, others int) {
		t.Helper()
		before := logs.String()
		left.Say(t.Context(), manager, start.Add(after), false)
		said := strings.TrimPrefix(logs.String(), before)
		if b, o := strings.Count(said, "msg=sandbox_box_left"), strings.Count(said, "msg=sandbox_boxes_of_another_engine"); b != boxes || o != others {
			t.Errorf("after %v: %d boxes and %d engines said, want %d and %d:\n%s", after, b, o, boxes, others, said)
		}
	}
	says(0, 1, 1)
	says(15*time.Minute, 0, 0)
	unread = true
	says(30*time.Minute, 0, 0)
	if !strings.Contains(logs.String(), "msg=sandbox_boxes_left_unlisted") {
		t.Errorf("nothing says that the boxes could not be told apart:\n%s", logs)
	}
	unread = false
	says(45*time.Minute, 0, 0)
	says(24*time.Hour, 1, 1)
	says(25*time.Hour, 0, 0)

	aside := filepath.Join(t.TempDir(), "aside")
	at := layoutOf(t, unsaid).root
	if err := os.Rename(at, aside); err != nil {
		t.Fatal(err)
	}
	says(26*time.Hour, 0, 0)
	if err := os.Rename(aside, at); err != nil {
		t.Fatal(err)
	}
	says(27*time.Hour, 1, 0)
}

// ANOTHER ENGINE'S BOXES BESIDE AN ID DRAWN AT THIS START may be the node's own from
// before, and are said as a warning that names that cause. At any later start they may
// be so still, and are not said to be another's to remove for certain.
//
// Mutations, each red: say them alike whether the id is new or not; say flatly that
// their engine removes them.
func TestBoxesBesideANewEngineIDAreSaidWithTheirCause(t *testing.T) {
	root := t.TempDir()
	mustCreate(t, directOf(t, root, engineOf()), Spec{TurnID: "t-before"})
	manager := managerOver(t, directOf(t, root, engineOf()))
	for _, drawn := range []bool{true, false} {
		logs := captureLogs(t)
		var left LeftBoxes
		left.Say(t.Context(), manager, time.Now(), drawn)
		said := logs.String()
		if !strings.Contains(said, "msg=sandbox_boxes_of_another_engine") ||
			strings.Contains(said, "level=WARN") != drawn || strings.Contains(said, "drew its engine id at this start") != drawn ||
			strings.Contains(said, "if that engine still runs, it removes them") == drawn {
			t.Errorf("with a new id: %v, it says:\n%s", drawn, said)
		}
	}
}
