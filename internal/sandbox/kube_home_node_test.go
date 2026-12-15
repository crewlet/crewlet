package sandbox

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/configplane"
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
}

// NewKeptHomesNode is a node of homes at now, its conversation's last turn t1
// having left a kept session.
func NewKeptHomesNode(t *testing.T, homes *KubeHomes, now time.Time) *KeptHomesNode {
	t.Helper()
	rig := newCoordRig(t)
	m, err := NewManager(ManagerOptions{Providers: map[Placement]Provider{Kubernetes: homes},
		Runners: map[string]Runner{"claude-code": rig.runner}})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	rig.now = now
	rig.coordinator.SetManager(m)
	logbook, meter := newConversationLog(), &keptMeterSpy{}
	logbook.endedTurn(t, "t1", "s-t1", "t1's")
	rig.coordinator.restore = logbook
	rig.coordinator.kept.store, rig.coordinator.kept.heads = newKeptStore(), headsSpy{}
	rig.coordinator.kept.meter = meter
	rig.coordinator.keep = &sessionKeep{policy: SessionPolicy{Keep: true, KeptOnRead: true},
		now: func() time.Time { return rig.now }}
	return &KeptHomesNode{rig: rig, manager: m, meter: meter}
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
	n.rig.coordinator.dropKept(t.Context(), r, reason)
}

// Take is turn's launch taking the home base left, made with setup: why it
// starts in a new box, "" where it took the home, and how its box was counted.
func (n *KeptHomesNode) Take(t *testing.T, base, turn string, spec Spec, setup ...SetupStep) (
	executorkeep.BoxLoss, string) {

	t.Helper()
	req := launchReq(turn)
	req.Spec, req.Setup = spec, setup
	req.Session = &SessionContinuation{Base: true, Brief: leadWords["Brief"], Replaced: leadWords["Replaced"]}
	opened := PendingRun{TurnID: turn, AgentHandle: "swe",
		Base: &ConversationBase{Session: &BaseSession{Turn: base}}}
	before := len(n.meter.said())
	took := n.rig.coordinator.takeKept(t.Context(), n.manager, req, opened)
	counted := n.meter.said()[before:]
	if len(counted) != 1 {
		t.Fatalf("the launch's box was counted %v, want once", counted)
	}
	return took.reason, counted[0]
}

// Left is what a launch's lead reads of the home base left.
func (n *KeptHomesNode) Left(t *testing.T, base string) (KeptBox, bool) {
	t.Helper()
	r, found, err := n.rig.coordinator.KeptBoxOf(t.Context(), base)
	if err != nil {
		t.Fatalf("KeptBoxOf(%s): %v", base, err)
	}
	return r, found
}
