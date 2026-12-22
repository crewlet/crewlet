package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/maintenance"
	"github.com/crewlet/crewlet/internal/secrets"
)

// ring has the rig's node hold the key id alone, as a node of another keyring.
func (r *pendingRig) ring(id string) {
	r.t.Helper()
	cipher := valueRing(r.t, id)
	r.cipher = func() secrets.Cipher { return cipher }
}

// others is the fleet's other live nodes.
func (r *pendingRig) others(nodes map[string]*coord.HarnessReads) {
	r.nodes = func(context.Context) (map[string]*coord.HarnessReads, error) { return nodes, nil }
}

func (r *pendingRig) turns() {
	r.t.Helper()
	if err := r.turn(r.t.Context()); err != nil {
		r.t.Fatal(err)
	}
}

// WHAT THE DUTY'S HOLDER CANNOT OPEN IS APPLIED BY A NODE THAT CAN, on that
// node's own turn once its oldest has waited an hour, and not before: until then
// it is the duty's.
//
// Mutations, each red: turn only on the duty's holder; take what has not waited;
// stop at a set that does not open here.
func TestEveryNodeAppliesWhatItOpens(t *testing.T) {
	t.Parallel()
	r := newPendingRig(t)
	r.log.err = errNoNodeServes
	r.ring("k2")
	first := capturedOf(1, 10)
	first.Handle, first.Provenance.Turn, first.Launch, first.MintedAt = "ana", "t0", "l", r.now
	if err := r.file(t.Context(), r.writes.OpID(first), first); err != nil {
		t.Fatal(err)
	}
	r.ring("k1")
	r.now = r.now.Add(time.Minute)
	r.take(r.run("t1"))
	r.log.err = nil

	// The duty's holder, which has neither key.
	r.ring("k3")
	r.now = r.now.Add(harnessPendingTurnAge)
	if _, err := r.sweep(t.Context()); !errors.Is(err, errPendingNotHere) || len(r.heads()) != 2 {
		t.Fatalf("the duty's sweep answered %v with %d waiting, want that it opens neither", err, len(r.heads()))
	}
	r.ring("k1")
	r.turns()
	if len(r.heads()) != 2 {
		t.Fatalf("%d wait after a turn an hour from the take, want both: it is the duty's until then", len(r.heads()))
	}
	r.now = r.now.Add(time.Minute)
	r.turns()
	if heads, said := r.heads(), r.says("t1"); len(heads) != 1 || heads[0].ID.Handle != "ana" || len(said) != 0 {
		t.Errorf("after the turn %+v wait and the run says %v, want ana's alone and nothing", heads, said)
	}
}

// fullOfKeyGone fills seat swe's bound with captures sealed under k1 and leaves
// the rig a node that holds k2 alone, a day and more later.
func fullOfKeyGone(t *testing.T) *pendingRig {
	t.Helper()
	r := newPendingRig(t)
	r.log.err = errNoNodeServes
	r.take(r.run("t1"))
	for i := range coord.MaxHarnessPendingCaptures - 1 {
		c := capturedOf(1, 10)
		c.Provenance.Turn, c.Launch, c.MintedAt = fmt.Sprintf("f%d", i), "l", r.now
		if err := r.file(t.Context(), r.writes.OpID(c), c); err != nil {
			t.Fatal(err)
		}
	}
	r.log.err = nil
	r.ring("k2")
	r.now = r.now.Add(harnessPendingOrphan + time.Hour)
	return r
}

// WHAT NO LIVE NODE OPENS ENDS WHERE IT WOULD COST THE SEAT ITS NEXT, and only
// there: at the seat's bound the oldest is dropped, named on its run, and the new
// capture waits. It is left, and the new one refused, while a live node may open
// it (one that holds its key, or a build too old to say), while the nodes cannot
// be read, and until this node's turns have found it so for an hour: a day since
// the take is not a day in which it could be applied.
//
// Mutations, each red: end it by its age alone; take a silent node as one that
// cannot; end it at the first turn; end it where the nodes are not read; do not
// ask them again as it ends.
func TestWhatNoLiveNodeOpensEndsAtTheSeatsBound(t *testing.T) {
	t.Parallel()
	lacks := map[string]*coord.HarnessReads{"n2": {Version: 1, Keys: []string{"k2"}}}
	stands := func(r *pendingRig) {
		r.turns()
		r.now = r.now.Add(harnessPendingOrphanStood)
		r.turns()
	}
	for name, c := range map[string]struct {
		arrange func(*pendingRig)
		ends    bool
	}{
		"no live node holds its key": {func(r *pendingRig) { r.others(lacks); stands(r) }, true},
		"this node is alone":         {stands, true},
		"another holds its key": {func(r *pendingRig) {
			r.others(map[string]*coord.HarnessReads{"n2": {Version: 1, Keys: []string{"k1"}}})
			stands(r)
		}, false},
		"another is too old to say": {func(r *pendingRig) {
			r.others(map[string]*coord.HarnessReads{"n2": lacks["n2"], "n3": nil})
			stands(r)
		}, false},
		"found so only now": {func(r *pendingRig) { r.others(lacks); r.turns() }, false},
		"never found so":    {func(r *pendingRig) { r.others(lacks) }, false},
		"its key back as it ends": {func(r *pendingRig) {
			r.others(lacks)
			stands(r)
			r.others(map[string]*coord.HarnessReads{"n2": {Version: 1, Keys: []string{"k1"}}})
		}, false},
		"the nodes not read as it ends": {func(r *pendingRig) {
			r.others(lacks)
			stands(r)
			r.nodes = func(context.Context) (map[string]*coord.HarnessReads, error) {
				return nil, errors.New("the store is silent")
			}
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := fullOfKeyGone(t)
			c.arrange(r)
			before := r.heads()
			left := r.take(r.run("t2"))
			after := r.heads()
			first := slices.ContainsFunc(after, func(h coord.HarnessPendingHead) bool { return h.Turn == "t1" })
			if !c.ends {
				if len(after) != len(before) || !first || r.says("t1")["t1.md"] != executorkeep.LeftPending ||
					len(left.Files) != 1 || left.Files[0].Why != executorkeep.LeftUnapplied {
					t.Errorf("%d waited and %d do, the oldest %v; the new one came to %+v, want all left and it refused",
						len(before), len(after), first, left)
				}
				return
			}
			if len(after) != len(before) || first || r.says("t1")["t1.md"] != executorkeep.LeftUnapplied {
				t.Errorf("%d waited and %d do, the oldest %v, its run saying %v; want it alone ended by name",
					len(before), len(after), first, r.says("t1"))
			}
			if len(left.Files) != 1 || left.Files[0].Why != executorkeep.LeftPending {
				t.Errorf("the new one came to %+v, want it to wait", left)
			}
		})
	}
}

// SHORT OF THE BOUND NOTHING IS ENDED, however long no node has opened it: its
// key may come back, and it costs the seat nothing yet. Mutation: end it once it
// has stood.
func TestWhatNoLiveNodeOpensWaitsWhileThereIsRoom(t *testing.T) {
	t.Parallel()
	r := newPendingRig(t)
	r.log.err = errNoNodeServes
	r.take(r.run("t1"))
	r.log.err = nil
	r.ring("k2")
	r.now = r.now.Add(harnessPendingOrphan + time.Hour)
	r.turns()
	r.now = r.now.Add(harnessPendingOrphanStood)
	r.turns()
	if left := r.take(r.run("t2")); len(left.Files) != 1 || left.Files[0].Why != executorkeep.LeftPending ||
		len(r.heads()) != 2 {
		t.Errorf("the new one came to %+v with %d waiting, want both to wait", left, len(r.heads()))
	}
}

// WHILE NOTHING CAN BE APPLIED NO CAPTURE IS FOUND ORPHANED: an upgrade that held
// every node back does not count towards the hour. Mutation: leave the gate out of
// a turn.
func TestAnUpgradesTimeIsNotTimeACaptureStood(t *testing.T) {
	t.Parallel()
	r := fullOfKeyGone(t)
	reads := harnessReaders{reads: true}
	r.writes.readers = func(context.Context, bool) harnessReaders { return reads }
	r.turns()
	reads = harnessReaders{below: "node n2"}
	r.now = r.now.Add(harnessPendingOrphanStood)
	r.turns()
	reads = harnessReaders{reads: true}
	r.turns()
	for _, h := range r.heads() {
		if stood := r.orphans.stood(h.ID.OpID, r.now); stood != 0 {
			t.Fatalf("%s has stood %s across an upgrade, want its time to start again", h.Turn, stood)
		}
	}
}

// A NODE TAKES ITS FIRST TURN AT ITS OWN INSTANT AND ONE EACH INTERVAL AFTER,
// until it is stopped. Mutations, each red: take the first at once; take one
// alone.
func TestANodesTurnsComeEachInterval(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		start, done := time.Now(), make(chan struct{})
		var at []time.Duration
		go func() {
			defer close(done)
			takeTurns(ctx, 4*time.Minute, func(context.Context) { at = append(at, time.Since(start)) })
		}()
		time.Sleep(4*time.Minute + 2*maintenance.Interval + time.Second)
		synctest.Wait()
		stop()
		<-done
		if want := []time.Duration{4 * time.Minute, 4*time.Minute + maintenance.Interval,
			4*time.Minute + 2*maintenance.Interval}; !slices.Equal(at, want) {
			t.Errorf("turns came at %v, want %v", at, want)
		}
	})
}

// WHAT THE OTHER NODES CAN OPEN IS READ OFF THEIR STATUS RECORDS: this node's own
// is left out, a live node with no counted record is one that does not say, and
// the alarm names the oldest capture's key that nobody says it holds.
//
// Mutations, each red: count this node; leave a silent node out; name a key
// another node holds.
func TestTheLiveNodesSayWhatTheyOpen(t *testing.T) {
	t.Parallel()
	backend, fleet := coordmem.New(), coordmem.NewFleet()
	for node, keys := range map[string][]string{"n1": {"k1"}, "n2": {"k2"}, "n3": nil} {
		lease, _, err := backend.TryAcquire(t.Context(), coord.NodeResource(node), coord.AcquireOptions{
			Owner: node + ":1", TTL: time.Hour, Preferred: node, Ungated: true})
		if err != nil || lease == nil {
			t.Fatalf("%s's presence: %v", node, err)
		}
		if keys == nil {
			continue
		}
		if err := coordtest.PutNodeStatus(t.Context(), fleet, coord.NodeStatusRecord{Node: node, Epoch: lease.Epoch,
			At: time.Now(), HarnessReads: &coord.HarnessReads{Version: 1, Keys: keys}}); err != nil {
			t.Fatal(err)
		}
	}
	e := &Engine{backends: &Backends{Coord: backend, Fleet: fleet}, testNode: "n1"}
	nodes, err := e.liveHarnessReads(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	silent, listed := nodes["n3"]
	if len(nodes) != 2 || nodes["n2"] == nil || !slices.Equal(nodes["n2"].Keys, []string{"k2"}) || !listed || silent != nil {
		t.Fatalf("read %+v, want n2's key and n3 not saying", nodes)
	}
	now := time.Now()
	heads := []coord.HarnessPendingHead{
		{ID: coord.HarnessPendingID{OpID: "c", TakenAt: now}, Keys: []string{"k8"}},
		{ID: coord.HarnessPendingID{OpID: "b", TakenAt: now.Add(-time.Hour)}, Keys: []string{"k2", "k9"}},
		{ID: coord.HarnessPendingID{OpID: "a", TakenAt: now.Add(-2 * time.Hour)}, Keys: []string{"k1"}},
	}
	if got := missingKey(heads, valueRing(t, "k1"), nodes); got != "k9" {
		t.Errorf("the missing key is %q, want k9: k1 is this node's, k2 is n2's and k8 is newer", got)
	}
	if got := missingKey(heads[2:], valueRing(t, "k1"), nodes); got != "" {
		t.Errorf("the missing key is %q where this node holds it, want none", got)
	}
}

// A NODE SAYS EVERY KEY OF ITS RING, by id alone, and one with no keyring says
// that it holds none. Mutation: say the active key alone.
func TestANodeSaysEveryKeyOfItsRing(t *testing.T) {
	t.Parallel()
	e := &Engine{boot: &config.Bootstrap{Secrets: config.Secrets{ActiveKeyID: "k2",
		Keys: []config.SecretKey{{ID: "k1", Material: "m1"}, {ID: "k2", Material: "m2"}}}}}
	if got := e.harnessReads(); got.Version != coord.HarnessPendingVersion || !slices.Equal(got.Keys, []string{"k1", "k2"}) {
		t.Errorf("it says %+v, want both ids at this build's version", got)
	}
	if got := (&Engine{boot: &config.Bootstrap{}}).harnessReads(); got == nil || len(got.Keys) != 0 {
		t.Errorf("without a keyring it says %+v, want that it holds none", got)
	}
}
