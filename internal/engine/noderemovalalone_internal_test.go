package engine

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// THE LAST NODE LEFT, EVICTED ITSELF, IS HELPED BY A NEW ONE: it sees to no removal, says so, and a node with an empty database that joins
// beside it takes the removal on and ends it, also where a trim left it only a snapshot to start from, which the evicted node takes.
//
// Mutations: have an evicted node offer no snapshot; have it say that its copy is out of service, which nobody can put right there.
func TestANewNodeEndsTheRemovalThatTheLastEvictedOneLeaves(t *testing.T) {
	t.Parallel()
	for name, trimmed := range map[string]bool{"over whole logs": false, "over a log that was trimmed": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := beforeACopy(t)
			n.together(t)
			gone, left := n.node.Node.ID, n.aged.Node.ID
			a, aback := bootPresent(t, &n.node, n.cfg)
			quietRetention(t, a)
			goesOnWithoutTheFirst(t, a)
			b, bback := bootPresent(t, &n.aged, n.cfg)
			quietRetention(t, b)
			servesEveryLog(t, "the node that goes", a)
			servesEveryLog(t, "the node that is left", b)
			publishAll(t, []*Engine{a, b})
			res, err := a.NodeGate().Evict(t.Context(), GateRequest{Node: left, OpID: statelog.NewOpID(time.Now(), "out"), By: gateOperator, Force: true})
			if err != nil || !res.Complete() {
				t.Fatalf("the eviction of %s = %+v (%v)", left, res, err)
			}
			leaves(t, aback, gone)
			stopNode(a, aback)
			snapshots := filepath.Join(t.TempDir(), "snapshots")
			if trimmed { // IT HOLDS NO SNAPSHOT FROM BEFORE THE TRIM: a file stands where they go. It would take one, since who left isn't
				// evicted and counts still.
				if err := os.WriteFile(snapshots, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				leaves(t, bback, left)
				stopNode(b, bback)
				again := n.aged
				again.Store.SnapshotDir = snapshots
				b, bback = bootPresent(t, &again, n.cfg)
				quietRetention(t, b)
			}

			duty := func(e *Engine) *nodeRemovalsDuty {
				return &nodeRemovalsDuty{claim: e.workerDuty(nodeRemovalsDutyName, nodeRemovalsDutyTTL), declines: e.declinesRemovals,
					giveBack: e.workerGiveBack(nodeRemovalsDutyName), holder: e.dutyHolder(nodeRemovalsDutyName), records: e.backends.Fleet,
					hands: removalByEngine{e}, node: e.id, clock: e.FleetTime}
			}
			waitUntil(t, time.Minute, "the evicted node to leave the removals to another", func() bool {
				b.core.Load().log.publishPositions(t.Context())
				return b.declinesRemovals(t.Context()).key != "" && len(answersNothing(t, b)) > 0
			})
			says := left + " leaves it to another one, since it is evicted itself, and it goes on once a node runs that isn't"
			said, err := b.NodeRemovals().Remove(t.Context(), NodeRemovalAsk{Node: gone, WithoutCopies: true, By: ada})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(said.Warnings, "Nobody sees to it yet: "+says+".") {
				t.Errorf("whoever asks is told %q", said.Warnings)
			}
			alone := duty(b)
			alone.free.span = nodeRemovalsDutyTTL
			if _, err := alone.look(t.Context()); err != nil {
				t.Fatal(err)
			}
			is := removalOf(t, b.backends.Fleet, gone)
			if is.Waits != nobodyTook+says {
				t.Fatalf("the record says %q", is.Waits)
			}

			if trimmed {
				tracker := b.core.Load().log.Domain(worklet.Domain{}.Name())
				waitApplied(t, tracker)
				log, err := bback.Queue.(*jetstream.Queue).DomainLog(t.Context(), tracker.spec.Name)
				if err != nil {
					t.Fatal(err)
				}
				if err := log.Purge(t.Context(), tracker.runner.Committed().Seq); err != nil {
					t.Fatal(err)
				}
			}
			if trimmed {
				s := b.core.Load().log
				if err := os.Remove(snapshots); err != nil {
					t.Fatalf("the premise: before the trim it took a snapshot: %v", err)
				}
				waitUntil(t, snapshotTakeWithin, "a snapshot from after the trim", func() bool {
					s.nudgeSnapshot()
					held := s.snapshot.Load()
					return held != nil && held.Have
				})
			}
			joins := n.aged
			joins.Node.ID, joins.Store.Path = "node-new", filepath.Join(t.TempDir(), "new", "crewlet.db")
			SeedStore(t, &joins)
			c, cback := bootPresent(t, &joins, n.cfg)
			quietRetention(t, c)
			defer func() { t.Logf("%s: %s", c.id, howItJoined(t, c)) }()
			waitUntil(t, 5*time.Minute, "the new node to serve every log", func() bool {
				publishAll(t, []*Engine{b, c})
				return c.StateLogHydrated(t.Context()) && len(answersNothing(t, c)) == 0 // In this order: it has no estate to ask while it adopts one.
			})
			if took := adoptions(t, cback) > 0; trimmed && !took {
				t.Error("the premise: over a trimmed log it took no snapshot")
			}

			takes := duty(c)
			waitUntil(t, 2*time.Minute, "the removal to be over", func() bool {
				if _, err := takes.look(t.Context()); err != nil {
					t.Logf("a look: %v", err)
				}
				is = removalOf(t, c.backends.Fleet, gone)
				return is.Step == coord.RemovalOut
			})
			if is.Waits != "" {
				t.Errorf("once it is over the record says %q", is.Waits)
			}
			retitle(t, c, "op-new", "t-1", "written by the new node")
		})
	}
}
