package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// aloneFleet is a register that names no node but only while alone, and doesn't answer while dark.
type aloneFleet struct {
	wrappedFleet
	only        string
	alone, dark atomic.Bool
}

func (f *aloneFleet) ReadablePositions(ctx context.Context) ([]coord.NodePositions, []string, error) {
	if f.dark.Load() {
		return nil, nil, errors.New("the register doesn't answer")
	}
	rows, unread, err := f.wrappedFleet.ReadablePositions(ctx)
	if f.alone.Load() {
		rows = slices.DeleteFunc(rows, func(row coord.NodePositions) bool { return row.NodeID != f.only })
	}
	return rows, unread, err
}

// withoutItsRows starts n's node on a broker restored from the older copy, without its rows, or without both of its databases:
// its own snapshot, from before the restore, ends past the tracker's log. Trimmed, that log was cut to its newest record
// since, so the node can't read it from its start. Nothing asks for a join but the case.
func withoutItsRows(t *testing.T, n *lostRead, both, trimmed bool) (*Engine, *Backends, *aloneFleet) {
	t.Helper()
	n.brokerBack(t)
	n.drops(t, both)
	register := &aloneFleet{only: n.node.Node.ID}
	e, back := bootNodeWith(t, &n.node, n.cfg, func(b *Backends) {
		register.wrappedFleet = b.Fleet
		b.Fleet = register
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
		t.Fatalf("the premise: the node took %d snapshot(s) while another one was counted", got)
	}
	return e, back, register
}

// A NODE THAT NOBODY ELSE CAN HELP GOES BACK TO ITS OWN SNAPSHOT BY ITSELF, once, and says which logs wait for a reanchor
// then; no write is taken over the rows that hold more than the log. While another data node is counted, or whether one is
// can't be read, it leaves that to an operator, and the line names both ways on. By then the logs that still begin at their
// first record were read, so its database isn't empty.
//
// Mutations: go back beside another node; take a register that can't be read for one that names nobody; never go back;
// go back where nothing is missing either.
func TestANodeWithNobodyElseGoesBackToItsOwnSnapshot(t *testing.T) {
	logs := captureLogs(t)
	n := readsPastACopy(t, "beside")
	e, back, register := withoutItsRows(t, n, false, true)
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

	// ANOTHER NODE IS COUNTED: the one that wrote what the copy holds.
	if err := e.rejoin(t.Context(), s); !errors.Is(err, errNoDonor) || adoptions(t, back) != 0 {
		t.Fatalf("beside another node it answers %v and adopted %d, want no donor and nothing", err, adoptions(t, back))
	}
	kept := said("statelog_own_snapshot_not_put_back")
	if len(kept) == 0 {
		t.Fatal("beside another node nothing says why its own snapshot stays")
	}
	for _, way := range []string{"another node has a snapshot", "crewlet retention adopt-snapshot"} {
		if why, _ := kept[len(kept)-1]["reason"].(string); !strings.Contains(why, way) {
			t.Errorf("beside another node it says %q, want %q named", why, way)
		}
	}

	// WHO IS COUNTED CAN'T BE READ, right as it asks.
	register.alone.Store(true)
	register.dark.Store(true)
	s.recovering.Lock()
	s.haltAppliers()
	alone, err := e.goesBackAlone(t.Context(), s)
	s.launchAppliers(s.run)
	s.recovering.Unlock()
	register.dark.Store(false)
	if alone || err != nil || adoptions(t, back) != 0 {
		t.Fatalf("with a register that can't be read it went back: %v (%v)", alone, err)
	}

	// NOBODY ELSE IS, and somebody writes all the while, first over rows that lack what the log removed.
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

	// ONCE, however often it asks or a beat looks while its logs wait.
	for range 2 {
		if err := e.rejoin(t.Context(), s); err != nil {
			t.Fatalf("asked again, it answers %v", err)
		}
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
