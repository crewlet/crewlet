package sandbox

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// revertingRunner is a [FakeRunner] that brings a kept box back to its last
// setup ([SetupReverter]) as a runner does: a box whose last launch named no
// memory record is [ErrSetupUnknown]. It notes the record each revert was
// held to and how many of the box's commands had run when it did.
type revertingRunner struct {
	*FakeRunner
	answers SetupReverted // to a revert
	// unknown is a record the runner reads as not the engine's.
	unknown string
	// fails is what a revert held to a record ends with.
	fails map[string]error
	// during runs in each revert, which ends with its error; nil for nothing.
	during func() error

	mu    sync.Mutex
	at    []int
	froms []string
}

func (r *revertingRunner) RevertSetup(_ context.Context, box Sandbox, from string) (SetupReverted, error) {
	if r.during != nil {
		if err := r.during(); err != nil {
			return SetupReverted{}, err
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if fake, ok := box.(*FakeSandbox); ok { // NOT A KUBERNETES CELL'S
		r.at = append(r.at, len(fake.Execs()))
	}
	r.froms = append(r.froms, from)
	if err := r.fails[from]; err != nil {
		return SetupReverted{}, err
	}
	if from == "" || from == r.unknown {
		return SetupReverted{}, fmt.Errorf("%w: rules was not listed whole", ErrSetupUnknown)
	}
	return r.answers, nil
}

func (r *revertingRunner) RevertsSetup() bool { return true }

// reverted is the record each revert so far was held to.
func (r *revertingRunner) reverted() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.froms)
}

// reverting installs a [revertingRunner] over rig's runner on a manager of
// provider, its jobs naming memory records where records says.
func reverting(t *testing.T, rig *coordRig, provider Provider, records bool) (*revertingRunner, *Manager) {
	t.Helper()
	rig.runner.MemoryRecords = records
	reverter := &revertingRunner{FakeRunner: rig.runner, answers: SetupReverted{Lost: []string{"skills"}, Unseen: []string{"rules"}}}
	m, err := NewManager(ManagerOptions{Providers: map[Placement]Provider{Direct: provider},
		Runners: map[string]Runner{"claude-code": reverter}, KeptBoxesMaxBytes: 32 << 30,
		KeptBoxes: rig.coordinator.hostRecords()})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	rig.coordinator.SetManager(m)
	return reverter, m
}

// A KEPT BOX IS BROUGHT BACK TO ITS LAST SETUP BEFORE ITS STEPS RUN AGAIN, so
// the steps run over what a new box's would and the job lists what they left
// afresh (Made), naming the scopes the revert lost; a box whose last setup
// listing is unknown is not taken: the turn starts in a new box, counted
// `setup_unknown`, and the kept one is reclaimed with no step run in it.
//
// Mutations, each red: run the steps before the revert; take a box whose last
// listing is unknown; take one that names no record, to revert it to nothing.
func TestAKeptBoxIsBroughtBackToItsLastSetupBeforeItsStepsRunAgain(t *testing.T) {
	t.Parallel()
	const step = "echo every-box-step"
	for name, c := range map[string]struct {
		records bool // the box's record names its memory's
		unread  bool // which is not the engine's
		kept    bool
		reverts int
		count   string
	}{
		"reverted":            {records: true, kept: true, reverts: 1, count: "in_place/"},
		"its record unread":   {records: true, unread: true, reverts: 1, count: "fresh/setup_unknown"},
		"no record, so never": {count: "fresh/setup_unknown"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, _, meter, _ := keepingNode(t, 32<<30)
				reverter, m := reverting(t, rig, provider, c.records)
				launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
				run0 := rig.get("t2")
				if stamped, err := rig.pending.StampCapture(t.Context(), "t2",
					SessionCapture{LaunchSeq: run0.LaunchSeq, CaptureSeq: 1, Launch: run0.LaunchID,
						State: CaptureLanded, Final: true}); err != nil || !stamped {
					t.Fatalf("StampCapture = %v, %v", stamped, err)
				}
				run := rig.get("t2")
				box := run.SandboxID
				if c.unread {
					reverter.unknown = run.Launch.MemoryLaunch
				}
				if !rig.coordinator.settleNoted(t.Context(), run, nil) || !rig.gone("t2") {
					t.Fatal("the turn's settled ending did not finish")
				}
				kept := provider.Box(box)
				before := len(kept.Execs())

				req := continuingBase("t3", frozenReadOf(logbook, logbook.endedTurn(t, "t2", "s-t2", "t2's")))
				req.Session = runnerWrote(t, rig, req.Base, req.Turn.TurnID, nil)
				req.Given = gives(Given{Setup: []SetupStep{{Name: "every-box", Commands: []string{step}}}})
				if _, err := rig.coordinator.Launch(t.Context(), m, req); err != nil {
					t.Fatalf("launching t3: %v", err)
				}
				ran := slices.IndexFunc(kept.Execs()[before:], func(e FakeExec) bool { return e.Command == step })
				reverter.mu.Lock()
				at := slices.Clone(reverter.at)
				reverter.mu.Unlock()
				switch {
				case len(at) != c.reverts:
					t.Fatalf("the take reverted the kept box %d times, want %d", len(at), c.reverts)
				case c.kept && (ran < 0 || before+ran < at[0]):
					t.Errorf("the step ran at command %d of the kept box, the revert at %d: want the revert first",
						before+ran, at[0])
				case !c.kept && ran >= 0:
					t.Error("a step ran in a kept box whose last setup listing is unknown")
				}
				if got := rig.get("t3").SandboxID; (got == box) != c.kept {
					t.Errorf("t3 ran in %s, the kept box being %s: want it taken %v", got, box, c.kept)
				}
				started := rig.runner.Started()
				want := MemorySetup{Made: true}
				if c.kept {
					want.Reverted = reverter.answers
				}
				if got := started[len(started)-1].MemorySetup; !reflect.DeepEqual(got, want) {
					t.Errorf("t3's runner was told its listing comes from %+v, want %+v", got, want)
				}
				if said := meter.said(); said[len(said)-1] != c.count {
					t.Errorf("t3's box was counted %v, want %s last", said, c.count)
				}
				if last := started[len(started)-1]; !c.kept && last.Brief != leadWords["SetupUnknown"] {
					t.Errorf("t3 was handed %q, want the lead naming its last box's setup unknown", last.Brief)
				}
				if !c.kept && !slices.Contains(provider.KilledIDs(), box) {
					t.Error("the kept box whose last listing is unknown was not reclaimed")
				}
			})
		})
	}
}

// A KEPT BOX IS BROUGHT BACK TO THE SETUP OF THE LAST LAUNCH IN IT, never an
// earlier one's: each take's revert is held to the memory record of the job
// the box was kept from, as its keep wrote it and its take read it back, so a
// step run in every box keeps what the launch before it updated.
//
// Mutations, each red: revert against no record; keep a box under an earlier
// launch's record.
func TestAKeptBoxIsBroughtBackToItsLastLaunchsSetup(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, _, _, _ := keepingNode(t, 32<<30)
		reverter, m := reverting(t, rig, provider, true)
		var want []string
		ended := logbook.endedTurn(t, "b1", "s-base", "b1's")
		for _, turn := range []string{"t2", "t3"} {
			var kept KeptBox
			kept, ended = keptFor(t, rig, m, logbook, turn, ended)
			if kept.MemoryLaunch == "" || slices.Contains(want, kept.MemoryLaunch) {
				t.Fatalf("%s's box was kept under memory record %q, want its own launch's", turn, kept.MemoryLaunch)
			}
			want = append(want, kept.MemoryLaunch)
		}
		launchBase(t, rig, m, logbook, "t4", ended, nil)
		if got := reverter.reverted(); !slices.Equal(got, want) {
			t.Errorf("the takes reverted against %v, want each kept box's last launch's %v", got, want)
		}
	})
}

// A SEALED BOX IS BROUGHT BACK TO ITS LAST LAUNCH'S SETUP AS A KEPT ONE IS:
// its row names the record its box was kept under, and the restore's revert
// is held to it before the steps run again, the job listing afresh. A row
// naming none is refused before its take and restore, a record not the
// engine's once restored: either way the turn starts in a new box, counted
// `setup_unknown` and handed the lead that says so, and the row is released
// as a mismatch is, for no turn restores it.
//
// Mutations, each red: seal a box naming no record; restore without the
// revert; take a restore whose revert answers the listing unknown; take or
// restore a row naming no record; keep a row no restore can use; hand the run
// the lead of any new box.
func TestASealedBoxIsBroughtBackToItsLastLaunchsSetup(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		records, foreign, restored bool
		reverts                    int
		count, release             string
	}{
		"reverted":         {records: true, restored: true, reverts: 1, count: "restored/", release: "restored"},
		"naming no record": {count: "fresh/setup_unknown", release: "mismatch"},
		"its record not the engine's": {records: true, foreign: true, reverts: 1, count: "fresh/setup_unknown",
			release: "mismatch"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, _, meter, _, sealed := sealingNode(t, 32<<30)
				reverter, m := reverting(t, rig, provider, c.records)
				kept, ended := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"))
				if c.foreign {
					reverter.unknown = kept.MemoryLaunch
				}
				evict(t, rig)
				row, named := sealed.row("t2")
				if !named || row.MemoryLaunch != kept.MemoryLaunch {
					t.Fatalf("the sealed box names memory record %q (%v), want its kept box's %q", row.MemoryLaunch,
						named, kept.MemoryLaunch)
				}
				restoringTurn(t, rig, m, logbook, "t3", ended, &row, nil)
				if got := reverter.reverted(); len(got) != c.reverts || (c.reverts > 0 && got[0] != kept.MemoryLaunch) {
					t.Errorf("the restore reverted against %v, want the sealed box's %s %d times", got,
						kept.MemoryLaunch, c.reverts)
				}
				box := rig.get("t3").SandboxID
				if restored := provider.restoredFrom(box) != ""; restored != c.restored {
					t.Errorf("t3 ran in a restored box: %v, want %v", restored, c.restored)
				}
				started := rig.runner.Started()
				last := started[len(started)-1]
				want := MemorySetup{Made: true}
				if c.restored {
					want.Reverted = reverter.answers
				}
				if !reflect.DeepEqual(last.MemorySetup, want) {
					t.Errorf("t3's runner was told its listing comes from %+v, want %+v", last.MemorySetup, want)
				}
				if !c.restored && last.Brief != leadWords["SetupUnknown"] {
					t.Errorf("t3 was handed %q, want the lead naming its last box's setup unknown", last.Brief)
				}
				if said := meter.said(); said[len(said)-1] != c.count {
					t.Errorf("t3's box was counted %v, want %s last", said, c.count)
				}
				if got := sealed.releases(); !slices.Equal(got, []string{"t2/" + c.release}) {
					t.Errorf("the sealed box was released %v, want once, %s", got, c.release)
				}
			})
		})
	}
}

// A BOX NOT TAKEN FOR ITS UNKNOWN SETUP SAYS WHAT MADE IT SO, kept or sealed: a directory the
// setup fills past a listing costs every turn its box, and the log is where a person finds it.
//
// Mutations, each red: log either refusal without the revert's error.
func TestABoxNotTakenForItsUnknownSetupSaysWhy(t *testing.T) {
	logs := captureLogs(t)
	for name, sealed := range map[string]bool{"kept": false, "sealed": true} {
		t.Run(name, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, _, _, _, seals := sealingNode(t, 32<<30)
				reverter, m := reverting(t, rig, provider, true)
				kept, ended := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"))
				reverter.unknown = kept.MemoryLaunch
				if sealed {
					evict(t, rig)
					row, named := seals.row("t2")
					if !named {
						t.Fatal("the kept box was not sealed")
					}
					restoringTurn(t, rig, m, logbook, "t3", ended, &row, nil)
				} else {
					launchBase(t, rig, m, logbook, "t3", ended, nil)
				}
				if box := rig.get("t3").SandboxID; box == kept.Box || provider.restoredFrom(box) != "" {
					t.Errorf("t3 ran in %s, the last turn's box, want a new one", box)
				}
			})
			said := false
			for line := range strings.Lines(logs.String()) {
				said = said || strings.Contains(line, "sandbox_"+name+"_setup_unknown") && strings.Contains(line, "rules was not listed whole")
			}
			if !said {
				t.Errorf("no sandbox_%s_setup_unknown names what made the setup unknown:\n%s", name, logs.String())
			}
		})
	}
}

// A BOX HELD TO TWO RECORDS IS REFUSED BY BOTH OR BY NEITHER: where its last launch's and the
// one begun since both leave its setup unknown, the refusal says why by each, for the first is
// often the one that explains it. Where the second asking fails otherwise, as in a box that did
// not answer, that failure decides, and the box is no box of an unknown setup.
//
// Mutations, each red: answer the second's refusal alone; join the first to any failure.
func TestABoxHeldToTwoRecordsIsRefusedByBoth(t *testing.T) {
	t.Parallel()
	byLast := fmt.Errorf("%w: rules was not listed whole", ErrSetupUnknown)
	bySince := fmt.Errorf("%w: its record is another", ErrSetupUnknown)
	silent := errors.New("the box did not answer")
	for name, c := range map[string]struct {
		since   error
		unknown bool
		says    []string
	}{
		"both leave it unknown": {since: bySince, unknown: true, says: []string{
			"by the record of its last launch: " + byLast.Error(),
			"by that of the launch begun since: " + bySince.Error()}},
		"the second fails otherwise": {since: silent, says: []string{silent.Error()}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reverter := &revertingRunner{FakeRunner: NewFakeRunner("claude-code"),
				fails: map[string]error{"last": byLast, "since": c.since}}
			m, err := NewManager(ManagerOptions{Providers: map[Placement]Provider{Direct: NewFakeProvider()},
				Runners: map[string]Runner{"claude-code": reverter}})
			if err != nil {
				t.Fatalf("NewManager: %v", err)
			}
			_, _, _, err = revertTaken(t.Context(), m, "claude-code", nil, "last", "since")
			if got := reverter.reverted(); !slices.Equal(got, []string{"last", "since"}) {
				t.Fatalf("the box was held to %v, want its last launch's record, then the one begun since", got)
			}
			if !errors.Is(err, c.since) || errors.Is(err, ErrSetupUnknown) != c.unknown {
				t.Errorf("the revert ended with %v, a box of an unknown setup: %v; want %v", err,
					errors.Is(err, ErrSetupUnknown), c.unknown)
			}
			for _, want := range c.says {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("the revert ended with %v, want it to say %q", err, want)
				}
			}
		})
	}
}

// A BOX DELETED AS IT IS GIVEN BACK SAYS WHAT MADE ITS SETUP UNKNOWN, by each record it was
// held to: its conversation's next turn is told only that it was.
//
// Mutation: delete it without a line.
func TestABoxDeletedAsItIsGivenBackSaysWhy(t *testing.T) {
	logs := captureLogs(t)
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, store, _, _ := keepingNode(t, 32<<30)
		reverter, m := reverting(t, rig, provider, true)
		kept, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
		rig.runner.ProcessErr = errJobNotStarted
		rig.runner.Begun = func(context.Context) {
			reverter.mu.Lock()
			defer reverter.mu.Unlock()
			reverter.fails = map[string]error{
				kept.MemoryLaunch:         fmt.Errorf("%w: rules was not listed whole", ErrSetupUnknown),
				FakeMemoryLaunch("cmd-2"): fmt.Errorf("%w: skills was not listed whole", ErrSetupUnknown),
			}
		}
		if _, err := rig.coordinator.Launch(t.Context(), m, nextTurn(t, rig, logbook, "t3", base)); err == nil {
			t.Fatal("the launch did not fail")
		}
		synctest.Wait()
		if r, _ := store.record(kept.Box); r.Gone != executorkeep.BoxSetupUnknown {
			t.Errorf("the box is recorded as %+v, want it deleted as one whose setup is unknown", r)
		}
	})
	said := false
	for line := range strings.Lines(logs.String()) {
		said = said || strings.Contains(line, "sandbox_kept_setup_unknown") &&
			strings.Contains(line, "rules was not listed whole") && strings.Contains(line, "skills was not listed whole")
	}
	if !said {
		t.Errorf("no sandbox_kept_setup_unknown names both causes:\n%s", logs.String())
	}
}
