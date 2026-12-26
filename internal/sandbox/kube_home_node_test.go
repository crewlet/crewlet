package sandbox

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/configplane"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/executorkeep"
)

// KeptHomesNode is a node's coordinator over homes, the kubernetes cell the
// external suite builds on its stand-in cluster: what drops and takes a kept
// home in production, so a case about why one went runs it on the real claims.
// The session each home is kept for stays kept until [KeptHomesNode.Release].
type KeptHomesNode struct {
	rig     *coordRig
	manager *Manager
	meter   *keptMeterSpy

	// BeforeTake runs once, as the next take reaches the home's record: after
	// the launch read it waiting.
	BeforeTake func()
	// NoLead is a launch whose lead was read before the home was kept, and
	// KeptOn the node its base turn's end named as keeping its box.
	NoLead bool
	KeptOn string
	// Cells are the cells the seat's launch can land in, the kubernetes one
	// alone unset, and Fence and Draining what its waits for the cluster ask.
	Cells           []Placement
	Fence, Draining func() error
	// unread is what the last lead's read could not learn of the home, which the
	// launch after it is handed.
	unread *HomeUnread
	// unanswered is an API server whose record writes land with no answer, and
	// which then lists no record.
	unanswered bool
}

// hookedHomes is a node's kubernetes cell, its records the node's to hook.
type hookedHomes struct {
	*KubeHomes
	node *KeptHomesNode
}

func (h hookedHomes) KeptRecords() KeptBoxes { return hookedRecords{h.KubeHomes.KeptRecords(), h.node} }

var _ SelfRecording = hookedHomes{}

func (h hookedHomes) TakeRecords() KeptBoxes { return hookedRecords{h.KubeHomes.TakeRecords(), h.node} }

type hookedRecords struct {
	KeptBoxes
	node *KeptHomesNode
}

func (r hookedRecords) Take(ctx context.Context, kept KeptBox, by, handed string) (executorkeep.BoxLoss, error) {
	if hook := r.node.BeforeTake; hook != nil {
		r.node.BeforeTake = nil
		hook()
	}
	return r.KeptBoxes.Take(ctx, kept, by, handed)
}

func (r hookedRecords) Keep(ctx context.Context, box KeptBox) error {
	err := r.KeptBoxes.Keep(ctx, box)
	if err == nil && r.node.unanswered {
		err = context.DeadlineExceeded
	}
	return err
}

func (r hookedRecords) List(ctx context.Context) ([]KeptBox, error) {
	if r.node.unanswered {
		return nil, context.DeadlineExceeded
	}
	return r.KeptBoxes.List(ctx)
}

// KeepUnanswered is r's keep by its turn's ending, each write of its record
// landing with no answer and no record read after: the error the ending reclaims
// the box on.
func (n *KeptHomesNode) KeepUnanswered(t *testing.T, r KeptBox) error {
	t.Helper()
	n.unanswered = true
	defer func() { n.unanswered = false }()
	_, store := keeperAndRecordsIn(n.manager, Kubernetes)
	return n.rig.coordinator.recordKept(t.Context(), n.manager, store, r)
}

// EndUnread is the ending of r's turn run again after an attempt cut between its
// keep and its row's mark, no record read: the whole ending, its row deleted last.
func (n *KeptHomesNode) EndUnread(t *testing.T, r KeptBox) {
	t.Helper()
	if _, err := n.rig.pending.BeginLaunch(t.Context(), PendingRun{
		TurnID: r.Turn, AgentHandle: r.Handle, AgentID: sweID, Role: "SWE", Harness: r.Harness,
		ConversationKey: "chat:D1", CreatedAt: n.rig.now, LaunchNode: n.rig.coordinator.node,
		Placement: string(r.Placement),
	}, Fence{}); err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	if err := n.rig.pending.AttachSandbox(t.Context(), r.Turn, BoxRef{
		SandboxID: r.Box, CommandID: "cmd-" + r.Turn, Harness: r.Harness, Placement: string(r.Placement),
		Node: n.rig.coordinator.node, PauseTTLSec: DefaultPauseTTL.Seconds(),
	}, Fence{}); err != nil {
		t.Fatalf("AttachSandbox: %v", err)
	}
	run := decideSettled(t, n.rig, r.Turn, CaptureLanded)
	n.unanswered = true
	defer func() { n.unanswered = false }()
	if err := n.rig.coordinator.finishEnding(t.Context(), run, rigLease, true, true); err != nil || !n.rig.gone(r.Turn) {
		t.Fatalf("the ending = %v, want its row deleted", err)
	}
}

// NewKeptHomesNode is a node of homes at now, its conversation's last turn t1
// having left a kept session.
func NewKeptHomesNode(t *testing.T, homes *KubeHomes, now time.Time) *KeptHomesNode {
	t.Helper()
	rig := newCoordRig(t)
	n := &KeptHomesNode{rig: rig, meter: &keptMeterSpy{}}
	m, err := NewManager(ManagerOptions{Providers: map[Placement]Provider{Kubernetes: hookedHomes{homes, n}},
		Runners: map[string]Runner{"claude-code": rig.runner}, KeptBoxes: newKeptStore()})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	rig.now = now
	rig.coordinator.SetManager(m)
	logbook := newConversationLog()
	logbook.endedTurn(t, "t1", "s-t1", "t1's")
	rig.coordinator.restore = logbook
	rig.coordinator.kept.heads = headsSpy{}
	rig.coordinator.kept.meter = n.meter
	rig.coordinator.keep = &sessionKeep{policy: SessionPolicy{Keep: true, KeptOnRead: true},
		now: func() time.Time { return rig.now }}
	n.manager = m
	return n
}

// RevertsSetup gives the node's harness a memory its takes bring back to the
// box's last setup ([SetupReverter]), and reads the memory record named unknown
// as not the engine's. during is the
// runner's ([revertingRunner]).
func (n *KeptHomesNode) RevertsSetup(t *testing.T, unknown string, during func() error) {
	t.Helper()
	kube, err := n.manager.Provider(Kubernetes)
	if err != nil {
		t.Fatalf("the kubernetes cell: %v", err)
	}
	m, err := NewManager(ManagerOptions{Providers: map[Placement]Provider{Kubernetes: kube},
		Runners: map[string]Runner{"claude-code": &revertingRunner{FakeRunner: n.rig.runner, unknown: unknown,
			during: during}},
		KeptBoxes: n.manager.KeptBoxes()})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	n.manager = m
	n.rig.coordinator.SetManager(m)
}

// BesideContainers puts a container cell of this node's beside the kubernetes
// one.
func (n *KeptHomesNode) BesideContainers(t *testing.T) { n.besideContainers(t) }

func (n *KeptHomesNode) besideContainers(t *testing.T) (*keepingProvider, *keptStore) {
	t.Helper()
	disk, store := newKeepingProvider(n.rig.provider), newKeptStore()
	kube, err := n.manager.Provider(Kubernetes)
	if err != nil {
		t.Fatalf("the kubernetes cell: %v", err)
	}
	m, err := NewManager(ManagerOptions{Providers: map[Placement]Provider{Kubernetes: kube, Container: disk},
		Runners: map[string]Runner{"claude-code": n.rig.runner}, KeptBoxesMaxBytes: 32 << 30, KeptBoxes: store})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	n.manager, n.rig.coordinator.node = m, "node-1"
	n.rig.coordinator.SetManager(m)
	return disk, store
}

// KeepOnDisk is [KeptHomesNode.BesideContainers] with the box base kept waiting
// on this node's disk, as base's end names it. It answers the box's record on
// the host, and whether the box is still there.
func (n *KeptHomesNode) KeepOnDisk(t *testing.T, base string) func() (KeptBox, bool) {
	t.Helper()
	disk, store := n.besideContainers(t)
	n.KeptOn = "node-1"
	box, err := disk.Create(t.Context(), Spec{Placement: Container, TurnID: base})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := store.Keep(t.Context(), KeptBox{Box: box.ID(), Turn: base, Handle: "swe", Harness: "claude-code",
		Placement: Container, SetupKey: disk.key, KeptAt: n.rig.now,
		BoxSince: coord.StoredOn[coord.InRuns](n.rig.now)}); err != nil {
		t.Fatalf("Keep: %v", err)
	}
	return func() (KeptBox, bool) {
		r, _ := store.record(box.ID())
		return r, disk.Box(box.ID()) != nil
	}
}

// Launching opens turn's row as its launch does before it has a box: launching,
// naming none.
func (n *KeptHomesNode) Launching(t *testing.T, turn string) {
	t.Helper()
	run, err := n.rig.pending.BeginLaunch(t.Context(), PendingRun{
		TurnID: turn, AgentHandle: "swe", AgentID: sweID, Role: "SWE", Harness: "claude-code",
		ConversationKey: "chat:D1", CreatedAt: n.rig.now, LaunchNode: n.rig.coordinator.node,
		Placement: string(Kubernetes),
	}, Fence{})
	if err != nil || run.Status != StatusLaunching || run.SandboxID != "" {
		t.Fatalf("BeginLaunch = %s, box %q, %v; want it launching, with none", run.Status, run.SandboxID, err)
	}
}

// Ended ends turn's row and deletes it, as the seat's next holder ends a launch
// its last left.
func (n *KeptHomesNode) Ended(t *testing.T, turn string) {
	t.Helper()
	finish(t, n.rig, turn)
}

// Sweep is one pass of the node's waiter over the boxes on its host
// ([Waiter.sweep]).
func (n *KeptHomesNode) Sweep(t *testing.T) {
	t.Helper()
	manager := func() *Manager { return n.manager }
	waiter, err := NewWaiter(WaiterOptions{Fleet: fleetOf(nil), Queue: n.rig.queue, Pending: n.rig.pending,
		Manager: manager, Kept: n.rig.coordinator, Readings: nodeReadings(t, manager)})
	if err != nil {
		t.Fatalf("NewWaiter: %v", err)
	}
	waiter.sweep(t.Context(), n.manager, nil, "")
}

// CapturedLogs is what the process logs from here to t's end, for a case that
// runs alone: the logger is the process's.
func CapturedLogs(t *testing.T) func() string {
	t.Helper()
	return captureLogs(t).String
}

// Pass moves the node's clocks, its runs bucket's among them, on by d.
func (n *KeptHomesNode) Pass(d time.Duration) { n.rig.now = n.rig.now.Add(d) }

// Release lets every kept session go, as a seat's budget or the retention does.
func (n *KeptHomesNode) Release() { n.rig.coordinator.restore = newConversationLog() }

// Relaunched records that the seat's newest launch here made key, under the
// revision activated at.
func (n *KeptHomesNode) Relaunched(key string, at time.Time) {
	n.rig.coordinator.kept.mu.Lock()
	defer n.rig.coordinator.kept.mu.Unlock()
	n.rig.coordinator.kept.keys["swe"] = launchKey{key: key, activated: configplane.ActivationStamp(at)}
}

// Watch is one pass of the node's watch over the kept homes.
func (n *KeptHomesNode) Watch(t *testing.T) {
	t.Helper()
	n.rig.coordinator.WatchKept(t.Context())
}

// Drop lets r go for reason, as a watch that read r before did.
func (n *KeptHomesNode) Drop(t *testing.T, r KeptBox, reason executorkeep.BoxLoss) {
	t.Helper()
	n.rig.coordinator.dropKept(t.Context(), n.rig.coordinator.mgr(), r, reason)
}

// Take is turn's launch taking the home base left, made with setup: why it
// starts in a new box, "" where it took the home, and how its box was counted.
func (n *KeptHomesNode) Take(t *testing.T, base, turn string, spec Spec, setup ...SetupStep) (
	executorkeep.BoxLoss, string) {

	t.Helper()
	before := len(n.meter.said())
	_, reason, err := n.TakeUnder(t.Context(), base, turn, spec, setup...)
	if err != nil {
		t.Fatalf("the take ended its launch: %v", err)
	}
	counted := n.meter.said()[before:]
	if len(counted) != 1 {
		t.Fatalf("the launch's box was counted %v, want once", counted)
	}
	return reason, counted[0]
}

// TakeUnder is [KeptHomesNode.Take] under ctx: whether the launch has the home,
// why it starts in a new box where it goes on without it, and the error it ends
// with where it does not go on.
func (n *KeptHomesNode) TakeUnder(ctx context.Context, base, turn string, spec Spec, setup ...SetupStep) (
	bool, executorkeep.BoxLoss, error) {

	req := launchReq(turn)
	req.Spec, req.given.Setup = spec, setup
	req.Spec.Harness = "claude-code"
	req.Session = &SessionContinuation{Base: true, Brief: leadWords["Brief"], Replaced: leadWords["Replaced"]}
	opened := PendingRun{TurnID: turn, AgentHandle: "swe",
		Base: &ConversationBase{Session: &BaseSession{Turn: base, KeptOn: n.KeptOn}}}
	if req.Session.HomeUnread = n.unread; n.NoLead || n.unread != nil {
		req.Session.Brief = ""
	}
	req.Fence, req.Draining = n.Fence, n.Draining
	req.holds = &launchHolds{of: &n.rig.coordinator.boxClaims}
	defer req.holds.end()
	req.handed = &launchHanded{c: n.rig.coordinator}
	// AS ITS LAUNCH ASKS FIRST ([Coordinator.Launch]).
	if err := n.rig.coordinator.lostAtLead(ctx, n.manager, req, opened); err != nil {
		return false, "", err
	}
	took := n.rig.coordinator.takeKept(ctx, n.manager, req, opened)
	return took.box != nil, took.reason, took.err
}

// OpensNoSet has the node open no box's set from here on, as one whose keyring went does.
func (n *KeptHomesNode) OpensNoSet(why error) {
	n.rig.coordinator.keep.(*sessionKeep).openBoxErr = why
}

// GivenBack waits for every home the node is giving back.
func (n *KeptHomesNode) GivenBack() { n.rig.coordinator.keeping.Wait() }

// Left is what a launch's lead reads of the home base left.
func (n *KeptHomesNode) Left(t *testing.T, base string) (KeptBox, bool) {
	t.Helper()
	r, found, err := n.rig.coordinator.KeptBoxOf(t.Context(), base, "", n.reader())
	if err != nil {
		t.Fatalf("KeptBoxOf(%s): %v", base, err)
	}
	return r, found
}

// runsUnread is a coordination store that does not answer its runs' clock.
type runsUnread struct{ PendingStore }

func (runsUnread) RunsNow(context.Context) (coord.StoreNow[coord.InRuns], error) {
	return coord.StoreNow[coord.InRuns]{}, errRefusedCall
}

// RunsUnread has the runs' clock not answer the node until the function it
// returns is called, and is the error it answers.
func (n *KeptHomesNode) RunsUnread() (repair func(), answers error) {
	was := n.rig.coordinator.pending
	n.rig.coordinator.pending = runsUnread{was}
	return func() { n.rig.coordinator.pending = was }, errRefusedCall
}

// LeadRead is the error a launch's lead reads the box base left with, its end
// having named keptOn, handed to the next take as the engine hands it.
func (n *KeptHomesNode) LeadRead(t *testing.T, base, keptOn string) error {
	t.Helper()
	_, _, err := n.rig.coordinator.KeptBoxOf(t.Context(), base, keptOn, n.reader())
	n.unread = nil
	errors.As(err, &n.unread)
	return err
}

// StopRun has a person stop turn's run while it launches, as the stop's own
// decision notes it here.
func (n *KeptHomesNode) StopRun(turn string) {
	n.rig.coordinator.noteLaunchStop(PendingRun{TurnID: turn, AgentHandle: "swe", Status: StatusLaunching,
		Stop: &RunStop{By: "jane"}})
}

func (n *KeptHomesNode) reader() HomeReader {
	cells := n.Cells
	if cells == nil {
		cells = []Placement{Kubernetes}
	}
	return HomeReader{Cells: cells, Fence: n.Fence, Draining: n.Draining}
}
