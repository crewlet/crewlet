package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// besideFleet runs onHold, once it is set, as a hold is put.
type besideFleet struct {
	wrappedFleet
	onHold atomic.Pointer[func()]
}

func (f *besideFleet) PutHold(ctx context.Context, h coord.TrimHold) error {
	err := f.wrappedFleet.PutHold(ctx, h)
	if then := f.onHold.Swap(nil); then != nil {
		(*then)()
	}
	return err
}

// besideNodes is the other data node of these cases, "node-beside", by its presence alone, and dark a store that can't list
// who runs.
type besideNodes struct {
	coord.Backend
	dark atomic.Bool
}

func (b *besideNodes) ListLive(ctx context.Context, class coord.Class) ([]coord.Lease, error) {
	if b.dark.Load() {
		return nil, errors.New("the presence leases can't be listed")
	}
	return b.Backend.ListLive(ctx, class)
}

func (b *besideNodes) starts(t *testing.T) {
	t.Helper()
	claimPresences(t, b.Backend, map[string][]string{"node-beside": {"data"}})
}

func (b *besideNodes) stops(t *testing.T) {
	t.Helper()
	released := askStore(t, "end the other node's presence", func(ctx context.Context) (bool, error) {
		lease, err := b.Backend.Get(ctx, coord.NodeResource("node-beside"))
		if err != nil || lease == nil {
			return false, err
		}
		return b.Backend.Release(ctx, lease.Resource, lease.Owner, lease.Epoch)
	})
	if !released {
		t.Fatal("the other node held no presence to end")
	}
}

// withoutItsRows starts n's node on a broker restored from the older copy, without its rows, or without both of its databases:
// its own snapshot, from before the restore, ends past the tracker's log. Trimmed, that log was cut to its newest record
// since, so the node can't read it from its start. Another data node runs from before it starts. Nothing asks for a join but
// the case.
func withoutItsRows(t *testing.T, n *lostRead, both, trimmed bool) (*Engine, *Backends, *besideNodes) {
	t.Helper()
	n.brokerBack(t)
	n.drops(t, both)
	beside := &besideNodes{}
	e, back := bootNodeWith(t, &n.node, n.cfg, func(b *Backends) {
		beside.Backend = b.Coord
		b.Coord, b.Fleet = beside, &besideFleet{wrappedFleet: b.Fleet}
		beside.starts(t)
		if !trimmed {
			return
		}
		stream, err := jetStreamOn(t, b).Stream(t.Context(), worklet.Domain{}.Stream().Name)
		if err != nil {
			t.Fatal(err)
		}
		if err = stream.Purge(t.Context(), natsjs.WithPurgeSequence(stream.CachedInfo().State.LastSeq)); err != nil {
			t.Fatal(err)
		}
	})
	quietRetention(t, e)
	s := e.core.Load().log
	quietHeartbeat(s)
	waitUntil(t, 60*time.Second, "a join under way to end", func() bool {
		s.rejoinMu.Lock()
		defer s.rejoinMu.Unlock()
		return !s.rejoining
	})
	stats, err := s.Domain(worklet.Domain{}.Name()).log.Stats(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	taken, have := newestSnapshot(s.snapshotDir)
	if at := taken.Domains[worklet.Domain{}.Name()].Seq; !have || trimmed != (stats.FirstSeq > 1) || at <= stats.LastSeq {
		t.Fatalf("the premise: the tracker's log holds %d to %d and the snapshot ends at %d, want it trimmed: %v, and the snapshot past it",
			stats.FirstSeq, stats.LastSeq, at, trimmed)
	}
	if got := adoptions(t, back); got != 0 {
		t.Fatalf("the premise: the node took %d snapshot(s) while another one ran", got)
	}
	return e, back, beside
}

// A NODE THAT NOBODY ELSE CAN HELP GOES BACK TO ITS OWN SNAPSHOT BY ITSELF, once, and says which logs wait for a reanchor
// then; no write is taken over the rows that hold more than the log. While another data node runs, one that started as the
// snapshot was copied too, or whether one does can't be read, it leaves that to an operator, and the line names both ways
// on. NODES THAT STOPPED LONG AGO DON'T KEEP IT, though the register has their rows until they are evicted. By then the logs
// that still begin at their first record were read, so its database isn't empty.
//
// Mutations: go back beside another node; take a listing that fails for one that names nobody; look for others only before
// the copy; count the register's rows; never go back; go back where nothing is missing either; say a fault of the node's own
// disk as no donor.
func TestANodeWithNobodyElseGoesBackToItsOwnSnapshot(t *testing.T) {
	logs := captureLogs(t)
	n := readsPastACopy(t, "beside")
	e, back, beside := withoutItsRows(t, n, false, true)
	s, stream, tracker := e.core.Load().log, worklet.Domain{}.Stream().Name, worklet.Domain{}.Name()
	waitUntil(t, 20*time.Second, "a log to be read from its first record", func() bool {
		return slices.ContainsFunc(s.running(), func(r *runningLog) bool { return r.runner.Drained() && r.runner.Committed().Seq > 0 })
	})
	said := func(msg string) (out []map[string]any) {
		t.Helper()
		for _, line := range logs.records(t) {
			if line["msg"] == msg {
				out = append(out, line)
			}
		}
		return out
	}

	// ANOTHER NODE RUNS.
	if err := e.rejoin(t.Context(), s); !errors.Is(err, errNoDonor) || adoptions(t, back) != 0 {
		t.Fatalf("beside another node it answers %v and adopted %d, want no donor and nothing", err, adoptions(t, back))
	}
	kept := said("statelog_own_snapshot_not_put_back")
	if len(kept) == 0 {
		t.Fatal("beside another node nothing says why its own snapshot stays")
	}
	for _, way := range []string{"node-beside", "another node has a snapshot", "crewlet retention adopt-snapshot"} {
		if why, _ := kept[len(kept)-1]["reason"].(string); !strings.Contains(why, way) {
			t.Errorf("beside another node it says %q, want %q named", why, way)
		}
	}

	// WHO RUNS CAN'T BE LISTED, or a node starts while the snapshot is copied.
	beside.stops(t)
	starts := func() { beside.starts(t) }
	for name, c := range map[string]struct {
		before, after func()
		says          string
	}{
		"no listing": {func() { beside.dark.Store(true) }, func() { beside.dark.Store(false) }, "couldn't be read"},
		"one starts": {func() { back.Fleet.(*besideFleet).onHold.Store(&starts) }, func() { beside.stops(t) }, "node-beside"},
	} {
		c.before()
		s.recovering.Lock()
		s.haltAppliers()
		need, err := s.replayable(t.Context(), s.openLogs())
		if err != nil {
			t.Fatal(err)
		}
		outcome, err := e.goesBackAlone(t.Context(), s, joinNoDonor, need, func(context.Context) error { return nil })
		s.launchAppliers(s.run)
		s.recovering.Unlock()
		c.after()
		if outcome != joinNoDonor || err != nil || adoptions(t, back) != 0 {
			t.Fatalf("%s: it ends as %q (%v) and adopted %d, want no donor and nothing", name, outcome, err, adoptions(t, back))
		}
		if kept = said("statelog_own_snapshot_not_put_back"); !strings.Contains(kept[len(kept)-1]["reason"].(string), c.says) {
			t.Errorf("%s: it says %q, want %q in it", name, kept[len(kept)-1]["reason"], c.says)
		}
	}

	// THE ROWS OF TWO NODES THAT STOPPED ARE STILL THERE.
	rows, _, err := s.fleet.ReadablePositions(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	gone := slices.IndexFunc(rows, func(row coord.NodePositions) bool { return row.NodeID != s.nodeID })
	if gone < 0 {
		t.Fatal("the premise: the register names no node but this one")
	}
	another := rows[gone]
	another.NodeID = "node-longer-gone"
	if err = s.fleet.PutPositions(t.Context(), another); err != nil {
		t.Fatal(err)
	}
	if others, err := e.recipients(t.Context(), s); err != nil || others < 2 {
		t.Fatalf("the premise: %d other node(s) counted (%v), want the two that stopped", others, err)
	}

	// NOBODY ELSE RUNS, AND ITS DISK TAKES NO COPY: that is a fault of its own, not that no donor is there, which would have a
	// person look for another node. Something in the copy's place that can't be removed stands for the disk.
	inTheWay := e.backends.Store.ReplicatedFile() + statelog.AdoptPartSuffix
	if err = os.MkdirAll(filepath.Join(inTheWay, "kept"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err = e.rejoin(t.Context(), s); !errors.Is(err, errJoinUnable) || !strings.Contains(err.Error(), inTheWay) || adoptions(t, back) != 0 {
		t.Fatalf("with no place for the copy it answers %v and adopted %d, want a fault of its own that names %s", err, adoptions(t, back), inTheWay)
	}
	if err = os.RemoveAll(inTheWay); err != nil {
		t.Fatal(err)
	}

	// NOBODY ELSE RUNS, and somebody writes all the while, first over rows that lack what the log removed.
	s.publishPositions(t.Context())
	health, err := s.health(t.Context(), s.Domain(tracker), s.readFloors(t.Context()))
	if err != nil || health.Refusal(time.Now()) != statelog.RefuseBelowFloor {
		t.Fatalf("the premise: a read is refused as %q (%v), want %s", health.Refusal(time.Now()), err, statelog.RefuseBelowFloor)
	}
	writing, stop := context.WithCancel(t.Context())
	taken, asked := make(chan int, 1), make(chan struct{})
	first := sync.OnceFunc(func() { close(asked) })
	go func() {
		count := 0
		defer func() { taken <- count }()
		tick := time.NewTicker(2 * time.Millisecond) //fixedwait:liveness
		defer tick.Stop()
		for {
			select {
			case <-writing.Done():
				return
			case <-tick.C:
			}
			title := "over the snapshot"
			if _, err := e.native.Load().writer.UpdateTask(writing, statelog.NewOpID(time.Now(), "over"), "t-1", "ENG",
				worklet.NoIfMatch, worklet.TaskPatch{Title: &title}, worklet.ChangeFields, nil); err == nil {
				count++
			}
			first()
		}
	}()
	<-asked
	err = e.rejoin(t.Context(), s)
	s.publishPositions(t.Context()) // the beat that judges the rows
	refusesTheTracker(t, e)
	stop()
	if got := <-taken; got != 0 {
		t.Errorf("%d write(s) were taken while the node went back past the log's end, want none", got)
	}
	if err != nil || adoptions(t, back) != 1 {
		t.Fatalf("with nobody else it answers %v and adopted %d, want its own snapshot", err, adoptions(t, back))
	}
	if title := taskState(t, e, "t-1").title; title != "before the snapshot" {
		t.Fatalf("the task reads %q, want what the snapshot holds", title)
	}
	n.manifests(t)
	view, err := e.ReanchorStatus(t.Context(), stream)
	if err != nil || view.Case != statelog.ReanchorRestored {
		t.Fatalf("the log is to be re-anchored as %q (%v), want %s", view.Case, err, statelog.ReanchorRestored)
	}
	went := said("statelog_own_snapshot_put_back")
	if len(went) != 1 {
		t.Fatalf("it says %d time(s) that it went back, want once", len(went))
	}
	if decide, _ := went[0]["decide"].([]any); !slices.Contains(decide, any(stream)) {
		t.Errorf("it says that %v wait for a reanchor, want %s among them", decide, stream)
	}

	// ONCE, however often it asks or a beat looks while its logs wait. With nothing missing the snapshot isn't even weighed.
	weighed := len(said("statelog_own_snapshot_not_put_back"))
	for range 2 {
		if err := e.rejoin(t.Context(), s); !errors.Is(err, errNothingTaken) {
			t.Fatalf("asked again, it answers %v, want %v", err, errNothingTaken)
		}
	}
	if got := len(said("statelog_own_snapshot_not_put_back")); got != weighed {
		t.Errorf("asked twice more with nothing missing it weighed its snapshot %d time(s), want none", got-weighed)
	}
	s.rejoinMu.Lock()
	s.rejoin = func(ctx context.Context) error { return e.rejoin(ctx, s) }
	s.rejoinMu.Unlock()
	for range 4 {
		s.rejoinMu.Lock()
		s.rejoinAfter = time.Time{} // every beat may ask
		s.rejoinMu.Unlock()
		s.publishPositions(t.Context())
		waitUntil(t, 60*time.Second, "a join under way to end", func() bool {
			s.rejoinMu.Lock()
			defer s.rejoinMu.Unlock()
			return !s.rejoining
		})
	}
	if got := adoptions(t, back); got != 1 || s.Domain(tracker).runner.Committed().Seq == 0 {
		t.Errorf("asked twice more and over four beats it went back %d time(s), want the one", got)
	}
}

// A SNAPSHOT THAT ITS LOG LEFT STAYS WHERE IT MAY BE THE ONLY COPY: a node whose two databases are empty replaces it by none
// of its own rows, though it has read every log to its end and a donor's look at the snapshot asks for a new one. The
// snapshot itself says what the node had read.
//
// Mutation: read no snapshot for what this node had read.
func TestASnapshotItsLogLeftIsNotReplacedByAnEmptyNodes(t *testing.T) {
	t.Parallel()
	n := readsPastACopy(t)
	e, _, _ := withoutItsRows(t, n, true, false)
	s := e.core.Load().log
	before, _ := newestSnapshot(s.snapshotDir)
	if len(s.leftByItsLog(t.Context(), before)) == 0 {
		t.Fatal("the premise: a log still goes on from the snapshot")
	}
	for _, running := range s.running() {
		waitUntil(t, 20*time.Second, "the loop to read "+running.spec.Name+" to its end", running.runner.Drained)
	}
	s.publishPositions(t.Context())
	snap, err := e.snapshotterOf(s, s.snapshotDir, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if others, err := e.recipients(t.Context(), s); err != nil || others == 0 {
		t.Fatalf("the premise: %d other node(s) counted (%v), want one, or no snapshot is taken at all", others, err)
	}
	_, err = snap.Take(t.Context())
	if why, _ := statelog.Skipped(err); why != statelog.SkipReadBefore {
		t.Errorf("an empty node's take answers %v, want it skipped as %s", err, statelog.SkipReadBefore)
	}
	if now, have := newestSnapshot(s.snapshotDir); !have || !now.TakenAt.Equal(before.TakenAt) {
		t.Errorf("the node holds the snapshot of %s, want the one of %s kept", now.TakenAt, before.TakenAt)
	}
}

// A DONOR THAT DRAINS STILL COUNTS: it gave up its presence, so no listing shows it, and serves peers until it stops. While
// its rows cover what this node lacks, its next snapshot is one to take, and going back to the own one instead would leave a
// log to re-anchor. Once it is gone, nobody else can help.
//
// Mutation: go back whatever the join ended as.
func TestANodeWaitsForADonorThatDrains(t *testing.T) {
	n := readsPastACopy(t, "beside")
	e, back, beside := withoutItsRows(t, n, false, true)
	s, tracker := e.core.Load().log, worklet.Domain{}.Name()
	beside.stops(t)

	left, _ := newestSnapshot(s.snapshotDir)
	row := coord.NodePositions{NodeID: "node-draining", At: time.Now().UTC(), SnapshotBytes: left.Bytes, Domains: map[string]coord.DomainPosition{}}
	for _, running := range s.running() {
		stats, err := running.log.Stats(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		row.Domains[running.domain.Name()] = coord.DomainPosition{Seq: stats.LastSeq, Generation: running.runner.Committed().Generation,
			StreamCreatedAt: stats.CreatedAt}
	}
	if err := s.fleet.PutPositions(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	donor, err := statelog.NewDonor(statelog.DonorDeps{NodeID: row.NodeID,
		Dial: func(context.Context) (*nats.Conn, error) {
			return back.Queue.(interface{ DialOwned() (*nats.Conn, error) }).DialOwned()
		},
		Newest: func() (statelog.Manifest, bool) { return left, true },
		Left:   func(context.Context, statelog.Manifest) []string { return []string{tracker} },
		Path:   func(m statelog.Manifest) string { return filepath.Join(s.snapshotDir, m.Artifact) },
		Holds:  holdsNothing})
	if err != nil {
		t.Fatal(err)
	}
	serving, stop := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() { served <- donor.Serve(serving) }()
	t.Cleanup(stop)
	waitUntil(t, 20*time.Second, "the draining node's donor to serve", donor.Serving)

	if err := e.rejoin(t.Context(), s); !errors.Is(err, errNoDonor) || adoptions(t, back) != 0 {
		t.Fatalf("beside a draining donor whose rows cover it, it answers %v and adopted %d, want no donor and nothing", err, adoptions(t, back))
	}

	stop()
	<-served
	if err := e.rejoin(t.Context(), s); err != nil || adoptions(t, back) != 1 {
		t.Fatalf("with that one gone it answers %v and adopted %d, want its own snapshot", err, adoptions(t, back))
	}
}

// A WAY BACK THAT LEAVES NO DATABASE OPEN IS SAID AS THAT, and any other failure leaves what the join came to. A fault of the
// node's own disk is staged in [TestANodeWithNobodyElseGoesBackToItsOwnSnapshot].
//
// Mutation: leave every failure at the join's own answer.
func TestAWayBackThatFailsIsSaidAsWhatItLeft(t *testing.T) {
	t.Parallel()
	for err, want := range map[error]joinOutcome{
		statelog.ErrEstateNotRestored:                 "",
		errors.New("the artefact hashes differently"): joinUnfit,
	} {
		if got := joinUnfit.afterOwn(fmt.Errorf("put back: %w", err)); got != want {
			t.Errorf("a join left unfit whose way back fails by %v ends as %q, want %q", err, got, want)
		}
	}
}
