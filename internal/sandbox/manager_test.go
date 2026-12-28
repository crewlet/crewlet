package sandbox

import (
	"context"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord/memory"
)

func specManager(t *testing.T, opts ManagerOptions) *Manager {
	t.Helper()
	if opts.Providers == nil {
		opts.Providers = map[Placement]Provider{Direct: NewFakeProvider()}
	}
	opts.Runners = map[string]Runner{"claude-code": NewFakeRunner("claude-code")}
	m, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	return m
}

func ptr[T any](v T) *T { return &v }

// THE ONLY ENGINE-SIDE BOUND ON A RUNAWAY HARNESS (a job is never stopped on a
// clock, and no box has a timer), so its three states must
// survive the overlay: the pointer lets a seat escape a company-wide cap,
// where "no cap" and "say nothing" would both be zero.
func TestTheRoundCapOverlaysTheProviderDefault(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		company int
		seat    *int
		want    int
	}{
		{"nothing anywhere is uncapped", 0, nil, 0},
		{"the company default reaches a silent seat", 40, nil, 40},
		{"a seat's own cap wins", 40, ptr(120), 120},
		{"a seat opts out of the company cap", 40, ptr(0), 0},
		{"a seat can cap where the company did not", 0, ptr(25), 25},
		// Config refuses it too; a negative here would render
		// `--max-turns -3`, which the harness reads as its own flag.
		{"a negative is clamped, never passed on", 40, ptr(-3), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := specManager(t, ManagerOptions{DefaultMaxTurns: tc.company})
			got := m.BuildSpec(SpecInput{MaxTurns: tc.seat})
			if got.MaxTurns != tc.want {
				t.Fatalf("MaxTurns = %d, want %d", got.MaxTurns, tc.want)
			}
		})
	}
}

// The cap has to reach the runner, the only place it acts: a field carried
// but set by nobody looks wired and caps nothing.
func TestTheResolvedCapReachesTheHarness(t *testing.T) {
	t.Parallel()
	rig := newWaiterRig(t)
	rig.manager = specManager(t, ManagerOptions{DefaultMaxTurns: 40})
	rig.manager.providers = map[Placement]Provider{Direct: rig.provider}
	rig.manager.runners = map[string]Runner{"claude-code": rig.runner}

	req := launchReq("t1")
	req.Spec = rig.manager.BuildSpec(SpecInput{Harness: "claude-code"})
	if _, err := rig.launchVia(t.Context(), rig.manager, req); err != nil {
		t.Fatalf("Launch: %v", err)
	}

	started := rig.runner.Started()
	if len(started) != 1 {
		t.Fatalf("started %d runs, want 1", len(started))
	}
	if started[0].Limits.MaxTurns != 40 {
		t.Fatalf("the harness was given MaxTurns = %d, want the resolved 40",
			started[0].Limits.MaxTurns)
	}
}

// A NEW BOX WANTS ROOM WHERE THIS NODE MAKES IT: under the local cells' one root,
// beside whichever other cell the company configured, and nowhere on this host
// where every cell makes its boxes elsewhere.
//
// Mutation: answer for the default cell alone, and a company whose default is a
// cluster has its host's boxes nowhere.
func TestWhereANodeMakesBoxesAndTheRoomOneWants(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	local, err := NewLocal(LocalOptions{Placement: Direct, StateDir: root})
	if err != nil {
		t.Fatal(err)
	}
	both := specManager(t, ManagerOptions{DefaultPlacement: Kubernetes,
		Providers: map[Placement]Provider{Direct: local, Kubernetes: NewFakeProvider()}})
	if dir, wants := both.HostRoom(); dir != root || wants != keptFreeFloor {
		t.Errorf("a new box wants %d bytes under %q, want %d under %s", wants, dir, keptFreeFloor, root)
	}
	elsewhere := specManager(t, ManagerOptions{DefaultPlacement: Kubernetes,
		Providers: map[Placement]Provider{Kubernetes: NewFakeProvider()}})
	if dir, wants := elsewhere.HostRoom(); dir != "" || wants != 0 {
		t.Errorf("a node that makes no box here wants %d bytes under %q for one", wants, dir)
	}
}

// ONLY A CELL OF THE CATALOGUE IN FORCE MAKES CLOSED BOXES, containers or pods: not the
// engine's own machine, not a stand-in, and not a cell that the company has dropped.
//
// Mutations: answer with the retired cell's backend, as [Manager.Provider] does; have no pods
// from a cell that keeps homes.
func TestOnlyACellInForceMakesClosedBoxes(t *testing.T) {
	t.Parallel()
	direct, container, pods := &Local{opts: LocalOptions{Placement: Direct}}, &Local{opts: LocalOptions{Placement: Container}}, &KubeBoxes{}
	both := specManager(t, ManagerOptions{DefaultPlacement: Direct,
		Providers: map[Placement]Provider{Direct: direct, Container: container}})
	if got, ok := both.ClosedBoxes(); !ok || got != container {
		t.Errorf("closed boxes come from %p, %t; want the container cell's %p", got, ok, container)
	}
	if got, ok := both.ClosedPods(); ok {
		t.Errorf("a company without a cluster has pods from %p", got)
	}
	for _, cell := range []Provider{pods, &KubeHomes{KubeBoxes: pods}} {
		m := specManager(t, ManagerOptions{DefaultPlacement: Kubernetes, Providers: map[Placement]Provider{Kubernetes: cell}})
		if got, ok := m.ClosedPods(); !ok || got != pods {
			t.Errorf("a %T has its pods from %p, %t; want %p", cell, got, ok, pods)
		}
	}
	dropped := specManager(t, ManagerOptions{DefaultPlacement: Direct, Providers: map[Placement]Provider{Direct: direct}})
	dropped.retired = map[Placement]Provider{Container: container, Kubernetes: pods}
	for name, m := range map[string]*Manager{
		"the cells were dropped": dropped,
		"stand-ins": specManager(t, ManagerOptions{Providers: map[Placement]Provider{
			Container: NewFakeProvider(), Kubernetes: NewFakeProvider()}}),
		"no catalogue": nil,
	} {
		_, boxes := m.ClosedBoxes()
		if _, isPods := m.ClosedPods(); boxes || isPods {
			t.Errorf("%s: there are closed boxes, %t, or pods, %t", name, boxes, isPods)
		}
	}
}

// THE HOST GRACE IS THE MANAGER'S, NOT A RUN CAP: set, it is what the manager
// answers and leaves the round cap as it was; unset, it is [DefaultHostGrace].
//
// Mutation: read the grace from the round cap, or drop the default, and this
// fails.
func TestTheHostGraceAndTheRoundCapAreSeparateKnobs(t *testing.T) {
	t.Parallel()
	m := specManager(t, ManagerOptions{HostGrace: 90 * time.Second, DefaultMaxTurns: 7})
	if got := m.HostGrace(); got != 90*time.Second {
		t.Fatalf("HostGrace = %v, want the configured 90s", got)
	}
	if spec := m.BuildSpec(SpecInput{}); spec.MaxTurns != 7 {
		t.Fatalf("MaxTurns = %d, want 7", spec.MaxTurns)
	}
	if got := specManager(t, ManagerOptions{}).HostGrace(); got != DefaultHostGrace {
		t.Fatalf("an unset HostGrace = %v, want DefaultHostGrace's %v", got, DefaultHostGrace)
	}
}

// A RELOAD THAT DROPS A CELL KEEPS THE BOXES ALREADY ON IT REACHABLE, AND
// PROVISIONS NOTHING NEW THERE.
//
// A run's placement is on its row: answered "not configured", a job still
// running there would be settled failed with its box never reclaimed, and a
// paused one never killed. A nil manager (providers.sandbox removed) keeps
// the last one, for the runs it can no longer launch but must finish.
func TestAReloadKeepsTheBoxesAlreadyOnADroppedCellReachable(t *testing.T) {
	t.Parallel()
	direct, container := NewFakeProvider(), NewFakeProvider()
	both := specManager(t, ManagerOptions{
		Providers:        map[Placement]Provider{Direct: direct, Container: container},
		DefaultPlacement: Direct,
	})
	coordinator, err := NewCoordinator(CoordinatorOptions{
		Fleet:   fleetOf(nil),
		Pushes:  &pushSpy{},
		Answers: rigAnswers(),
		Lease:   leased(rigLease),
		Queue:   &recorder{}, Pending: NewCoordStore(memory.NewFleet(), fleetOf(time.Now)),
		Manager: both, Resume: resumeNothing{}, Audience: &audienceSpy{},
	})
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	running, err := container.Create(t.Context(), Spec{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// THE RELOAD: the container cell is gone, and direct is rebuilt.
	rebuilt := NewFakeProvider()
	coordinator.SetManager(specManager(t, ManagerOptions{
		Providers: map[Placement]Provider{Direct: rebuilt},
	}))
	current := coordinator.Manager()

	reached, err := current.Provider(Container)
	if err != nil || reached != Provider(container) {
		t.Fatalf("the dropped cell answers (%v, %v), want the backend its box "+
			"was made on", reached, err)
	}
	if _, _, err := current.Reconnect(t.Context(), Container, running.ID(),
		"claude-code"); err != nil {
		t.Errorf("a box on the dropped cell cannot be reconnected to: %v", err)
	}
	if _, _, err := current.Acquire(t.Context(), Spec{Placement: Container,
		Harness: "claude-code"}, nil); err == nil {
		t.Error("a new box was provisioned on a cell the catalogue no longer configures")
	}
	if got := current.Placements(); len(got) != 1 || got[0] != Direct {
		t.Errorf("the operator surface lists %v, want the configured cell alone", got)
	}
	if provider, _ := current.Provider(Direct); provider != Provider(rebuilt) {
		t.Error("a cell the reload configured again is not served by its new backend")
	}

	// AND A LATER RELOAD KEEPS CARRYING IT, rather than forgetting it at
	// the second swap.
	coordinator.SetManager(specManager(t, ManagerOptions{
		Providers: map[Placement]Provider{Direct: NewFakeProvider()},
	}))
	if reached, _ := coordinator.Manager().Provider(Container); reached != Provider(container) {
		t.Error("the second reload forgot the backend of a cell the first one dropped")
	}

	// A REVISION WITH NO CATALOGUE CHANGES NOTHING.
	before := coordinator.Manager()
	coordinator.SetManager(nil)
	if coordinator.Manager() != before {
		t.Error("a revision with no providers.sandbox replaced the manager the " +
			"runs in flight are finished through")
	}
}

// resumeNothing is a resumer for a coordinator whose resume is not the subject.
type resumeNothing struct{}

func (resumeNothing) Resume(context.Context, ResumeRequest) error { return nil }
