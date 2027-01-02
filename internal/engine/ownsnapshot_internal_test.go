package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// BETWEEN THE SNAPSHOT AND THE REANCHOR THE LOG IS REFUSED, where it was written on past the snapshot's last record in
// the meantime too: by the number the rows stand on it, and only the record there tells that it is another history.
// Followed, the node would read the rest of that history onto rows it never belonged to.
func TestALogWrittenOnPastTheSnapshotIsStillRefusedAfterIt(t *testing.T) {
	t.Parallel()
	n := readsPastACopy(t)
	n.brokerBack(t)
	n.drops(t, false)
	taken, have := newestSnapshot(n.node.Store.SnapshotDirFor())
	tracker, stream := worklet.Domain{}.Name(), worklet.Domain{}.Stream().Name
	if !have {
		t.Fatal("the node keeps no snapshot")
	}
	n.aged.Stream = n.node.Stream
	e, back := bootNode(t, &n.aged, n.cfg)
	waitUntil(t, 20*time.Second, "the older node to admit seats", hydrated(t, e))
	for i := 0; trackerStands(e).Seq < taken.Domains[tracker].Seq+3; i++ {
		retitle(t, e, fmt.Sprintf("op-other-%d", i), "t-1", "written by another node")
	}
	stopNode(e, back)

	e, back = bootNode(t, &n.node, n.cfg)
	waitUntil(t, 20*time.Second, "the loop to read the log to its end", e.core.Load().log.Domain(tracker).runner.Drained)
	own, created, err := e.OwnSnapshotStatus(t.Context(), stream)
	if err != nil || !slices.Contains(own.Decide, stream) {
		t.Fatalf("beforehand it says that %v wait (%v), want %s among them", own.Decide, err, stream)
	}
	if _, err = e.AdoptOwnSnapshot(t.Context(), OwnSnapshotRequest{Stream: stream, By: reanchorOperator,
		Confirm: statelog.ConfirmationOf(created)}); err != nil {
		t.Fatal(err)
	}
	holds := func(when string) {
		t.Helper()
		refusesTheTracker(t, e)
		if title := taskState(t, e, "t-1").title; title != "before the snapshot" {
			t.Fatalf("%s the task reads %q, want what the snapshot holds", when, title)
		}
		view, err := e.ReanchorStatus(t.Context(), stream)
		if err != nil || view.Case != statelog.ReanchorRestored {
			t.Fatalf("%s the status says case %q (%v), want %s", when, view.Case, err, statelog.ReanchorRestored)
		}
	}
	holds("after the snapshot")
	stopNode(e, back)
	e, _ = bootNode(t, &n.node, n.cfg)
	holds("started again")
}

// THE SNAPSHOT IS PUT BACK WHOLE, SO NO OTHER LOG MAY LOSE BY IT: one that holds all since is read again to where it
// was and is asked nothing, and over one trimmed past the snapshot it is refused beforehand, by name, and changes nothing.
func TestANodesSnapshotCostsNoOtherLogAnything(t *testing.T) {
	t.Parallel()
	for name, trimmed := range map[string]bool{"read again from its log": false, "trimmed past the snapshot": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, n := t.Context(), readsPastACopy(t, "before-the-snapshot")
			other, otherStream := iamdomain.Domain{}.Name(), iamdomain.Domain{}.Stream().Name
			tracker, stream := worklet.Domain{}.Name(), worklet.Domain{}.Stream().Name
			e, back := bootNode(t, &n.node, n.cfg)
			waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
			for _, op := range []string{"one", "two", "three"} {
				writesIdentity(t, e, op)
			}
			e.core.Load().log.publishPositions(ctx)
			stopNode(e, back)
			n.trackerBack(t)
			n.drops(t, false)

			e, back = bootNode(t, &n.node, n.cfg)
			s := e.core.Load().log
			for _, domain := range []string{tracker, other} {
				waitUntil(t, 20*time.Second, "the loop to read "+domain+" to its end", s.Domain(domain).runner.Drained)
			}
			at := s.Domain(other).runner.Committed()
			taken, _ := newestSnapshot(s.snapshotDir)
			if had := taken.Domains[other].Seq; had == 0 || had+2 > at.Seq {
				t.Fatalf("the other log stands at %d and the snapshot at %d, want it further", at.Seq, had)
			}
			if trimmed {
				if err := s.Domain(other).log.Purge(ctx, taken.Domains[other].Seq+2); err != nil {
					t.Fatal(err)
				}
			}
			own, _, err := e.OwnSnapshotStatus(ctx, stream)
			view, viewErr := e.ReanchorStatus(ctx, stream)
			if viewErr != nil {
				t.Fatal(viewErr)
			}
			ask := OwnSnapshotRequest{Stream: stream, Confirm: statelog.ConfirmationOf(view.CreatedAt), By: reanchorOperator}
			if trimmed {
				if err == nil || !strings.Contains(err.Error(), otherStream) || view.OwnSnapshot == nil ||
					!strings.Contains(view.OwnSnapshot.Refused, otherStream) {
					t.Fatalf("the status says %v and offers %+v, want a refusal that names %s", err, view.OwnSnapshot, otherStream)
				}
				if _, err = e.AdoptOwnSnapshot(ctx, ask); err == nil || !strings.Contains(err.Error(), otherStream) {
					t.Fatalf("it went back over a log that lost its records (%v)", err)
				}
				if now := s.Domain(other).runner.Committed(); now != at || s.Domain(tracker).runner.LostRead() == nil {
					t.Fatalf("refused, it moved the other log from %v to %v, or stopped asking", at, now)
				}
				writesIdentity(t, e, "refused")
				return
			}
			want := ReadAgain{Stream: otherStream, After: taken.Domains[other].Seq, To: at.Seq}
			if err != nil || !slices.Contains(own.Again, want) || slices.Contains(own.Decide, otherStream) {
				t.Fatalf("beforehand it says %+v (%v), want %+v read again", own, err, want)
			}
			if _, err = e.AdoptOwnSnapshot(ctx, ask); err != nil {
				t.Fatal(err)
			}
			for _, when := range []string{"after it", "started again"} {
				s = e.core.Load().log
				runner := s.Domain(other).runner
				waitUntil(t, 20*time.Second, "the other log to be read again "+when, func() bool { return runner.Committed().Seq >= at.Seq })
				refusesTheTracker(t, e)
				if finding := runner.StreamIdentity(); finding != nil || runner.LostRead() != nil {
					t.Fatalf("%s the other log is refused: %v", when, finding)
				}
				writesIdentity(t, e, strings.ReplaceAll(when, " ", "-"))
				if when == "after it" {
					stopNode(e, back)
					e, back = bootNode(t, &n.node, n.cfg)
				}
			}
		})
	}
}

// beforeTheHold is a register in which something happens right before a hold is put, once.
type beforeTheHold struct {
	wrappedFleet
	happens atomic.Pointer[func()]
}

func (b *beforeTheHold) PutHold(ctx context.Context, h coord.TrimHold) error {
	if happens := b.happens.Swap(nil); happens != nil {
		(*happens)()
	}
	return b.wrappedFleet.PutHold(ctx, h)
}

// A TRIM BETWEEN THE CHECK AND THE HOLD IS SEEN: under the hold every log is looked at again, and one that lost what the
// snapshot needs, or whose trim has only said that it will take it, stops the command with nothing changed.
func TestATrimBeforeTheSnapshotsHoldStopsIt(t *testing.T) {
	t.Parallel()
	for name, purged := range map[string]bool{"purged": true, "said and not purged yet": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, n := t.Context(), readsPastACopy(t, "before-the-snapshot")
			other, otherStream := iamdomain.Domain{}.Name(), iamdomain.Domain{}.Stream().Name
			tracker, stream := worklet.Domain{}.Name(), worklet.Domain{}.Stream().Name
			e, back := bootNode(t, &n.node, n.cfg)
			waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
			for _, op := range []string{"one", "two", "three"} {
				writesIdentity(t, e, op)
			}
			e.core.Load().log.publishPositions(ctx)
			stopNode(e, back)
			n.trackerBack(t)
			n.drops(t, false)

			register := &beforeTheHold{}
			e, _ = bootNodeWith(t, &n.node, n.cfg, func(b *Backends) {
				register.wrappedFleet = b.Fleet
				b.Fleet = register
			})
			quietRetention(t, e)
			s := e.core.Load().log
			for _, domain := range []string{tracker, other} {
				waitUntil(t, 20*time.Second, "the loop to read "+domain+" to its end", s.Domain(domain).runner.Drained)
			}
			_, created, err := e.OwnSnapshotStatus(ctx, stream)
			if err != nil {
				t.Fatalf("before the trim it can't go back: %v", err)
			}
			at := s.Domain(other).runner.Committed()
			taken, _ := newestSnapshot(s.snapshotDir)
			to := taken.Domains[other].Seq + 2
			stats, err := s.Domain(other).log.Stats(ctx)
			if err != nil {
				t.Fatal(err)
			}
			trims := func() {
				failed := coordtest.SetFloor(ctx, register, coord.TrimFloor{Domain: other, Floor: to, Generation: at.Generation, Removed: to,
					RemovedFrom: stats.CreatedAt, At: time.Now().UTC()})
				if failed == nil && purged {
					failed = s.Domain(other).log.Purge(ctx, to)
				}
				if failed != nil {
					t.Errorf("trim: %v", failed)
				}
			}
			register.happens.Store(&trims)
			_, err = e.AdoptOwnSnapshot(ctx, OwnSnapshotRequest{Stream: stream, Confirm: statelog.ConfirmationOf(created), By: reanchorOperator})
			if why, told := statelog.Tell(err); !told || !strings.Contains(why, otherStream) || !strings.Contains(why, "reanchor -stream "+stream) {
				t.Fatalf("trimmed as it began, it answers %v, want a refusal that names %s and the way on", err, otherStream)
			}
			if register.happens.Load() != nil {
				t.Fatal("no hold was put, so nothing was staged")
			}
			if now := s.Domain(other).runner.Committed(); now != at || s.Domain(tracker).runner.LostRead() == nil {
				t.Fatalf("refused, it moved the other log from %v to %v, or stopped asking", at, now)
			}
			if held := joinHolds(t, register, n.node.Node.ID); len(held) != 0 {
				t.Fatalf("refused, it still holds the trim: %+v", held)
			}
			writesIdentity(t, e, "refused")
		})
	}
}

// ANOTHER DATA NODE THAT READ AS FAR IS THE BETTER WAY ON, and the refusal names it before the reanchor that gives up.
//
// Mutations: read the register whole or not at all; go by the rows that read alone; say nothing of a row that was never read.
func TestARefusedSnapshotNamesANodeThatReadAsFar(t *testing.T) {
	t.Parallel()
	ctx, n := t.Context(), readsPastACopy(t)
	n.brokerBack(t)
	n.drops(t, false)
	e, back := bootNode(t, &n.node, n.cfg)
	s := e.core.Load().log
	running := s.Domain(worklet.Domain{}.Name())
	taken, have := newestSnapshot(s.snapshotDir)
	if !have {
		t.Fatal("the node has no snapshot")
	}
	name, at := running.domain.Name(), taken.Domains[running.domain.Name()]
	refusal := func() string {
		t.Helper()
		logs, _, err := s.ownLogs(ctx)
		if err != nil {
			t.Fatal(err)
		}
		log := logs[name]
		log.First = at.Seq + 5
		logs[name] = log
		_, err = s.ownSnapshotFits(ctx, running, taken, logs)
		why, _ := statelog.Tell(err)
		return why
	}
	if why := refusal(); !strings.Contains(why, "-discard") || strings.Contains(why, "Another data node") {
		t.Fatalf("alone, it says %q", why)
	}
	for peer, seq := range map[string]uint64{"node-further": at.Holds.Seq, "node-shorter": at.Holds.Seq - 1} {
		if err := back.Fleet.PutPositions(ctx, coord.NodePositions{NodeID: peer, At: time.Now().UTC(),
			Domains: map[string]coord.DomainPosition{name: {Seq: seq, StreamCreatedAt: at.StreamCreatedAt}}}); err != nil {
			t.Fatal(err)
		}
	}
	if why := refusal(); !strings.Contains(why, `"node-further"`) || strings.Contains(why, "node-shorter") {
		t.Fatalf("beside a node that read as far, it says %q", why)
	}

	// ONCE ITS ROW CAN'T BE READ it is named by what that last said, and a node that this one never read is one that may have.
	if _, err := s.readRegister(ctx); err != nil {
		t.Fatal(err)
	}
	unreadRow(t, back, "node-further", false)
	if why := refusal(); !strings.Contains(why, `"node-further"`) || strings.Contains(why, "node-shorter") {
		t.Errorf("beside the row of a node that had read as far, gone bad since, it says %q", why)
	}
	if err := back.Fleet.PutPositions(ctx, coord.NodePositions{NodeID: "node-further", At: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	unreadRow(t, back, "node-unknown", false)
	if why := refusal(); strings.Contains(why, "Another data node") || !strings.Contains(why, "Whether another data node read as far can't be told: "+
		"node-unknown's row in the positions register can't be read. Start node-unknown") || !strings.Contains(why, "If none did: Go on from the log") {
		t.Errorf("beside a row that this node never read, it says %q", why)
	}
}

// A NODE GOES BACK TO ITS OWN SNAPSHOT on an operator's word, and gives nothing up by it: the rows hold what neither
// the log nor the lost database's successor had, the snapshot stays, and the reanchor that has to follow asks about
// what came after it alone. The log then takes writes again.
func TestANodeGoesBackToItsOwnSnapshotAndKeepsWhatItHeld(t *testing.T) {
	t.Parallel()
	n := readsPastACopy(t)
	n.brokerBack(t)
	n.drops(t, false)
	e, back := bootNode(t, &n.node, n.cfg)
	s, stream, tracker := e.core.Load().log, worklet.Domain{}.Stream().Name, worklet.Domain{}.Name()
	waitUntil(t, 20*time.Second, "the loop to read the log to its end", s.Domain(tracker).runner.Drained)
	view, err := e.ReanchorStatus(t.Context(), stream)
	if err != nil || view.OwnSnapshot == nil {
		t.Fatalf("the status names no snapshot to go back to: %+v (%v)", view, err)
	}
	ask := OwnSnapshotRequest{Stream: stream, Confirm: "2001-01-01T00:00:00Z", By: reanchorOperator}
	if _, err = e.AdoptOwnSnapshot(t.Context(), ask); err == nil {
		t.Fatal("it went back on a confirmation of another log")
	}
	ask.Confirm = statelog.ConfirmationOf(view.CreatedAt)
	got, err := e.AdoptOwnSnapshot(t.Context(), ask)
	if err != nil || got.Read != view.OwnSnapshot.Read {
		t.Fatalf("it went back to %+v (%v), want %v", got, err, view.OwnSnapshot.Read)
	}
	if !slices.Contains(got.Decide, stream) {
		t.Fatalf("it says that %v wait, want %s among them", got.Decide, stream)
	}
	refusesTheTracker(t, e)
	if title := taskState(t, e, "t-1").title; title != "before the snapshot" {
		t.Fatalf("the task reads %q, want what the snapshot holds", title)
	}
	n.manifests(t)
	if _, err = e.AdoptOwnSnapshot(t.Context(), ask); err == nil {
		t.Fatal("it went back a second time, to what its rows hold already")
	}

	// EVERY LOG IT REACHES PAST waits for its own word, over a restart too.
	stopNode(e, back)
	e, _ = bootNode(t, &n.node, n.cfg)
	refusesTheTracker(t, e)
	for _, log := range got.Decide {
		view, err := e.ReanchorStatus(t.Context(), log)
		if err != nil || view.Case != statelog.ReanchorRestored {
			t.Fatalf("%s is to be re-anchored as %q (%v), want %s", log, view.Case, err, statelog.ReanchorRestored)
		}
		plan, err := e.Reanchor(t.Context(), ReanchorRequest{Stream: log, By: reanchorOperator, Discard: true,
			Confirm: statelog.ConfirmationOf(view.CreatedAt)})
		if err != nil || log == stream && plan.ReadBefore == nil {
			t.Fatalf("%s is re-anchored as %+v (%v), want what came after the snapshot named", log, plan, err)
		}
	}
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	if title := taskState(t, e, "t-1").title; title != "before the snapshot" {
		t.Fatalf("re-anchored, the task reads %q, want what the snapshot held", title)
	}
	retitle(t, e, "op-again", "t-1", "written again")
}

// A NODE THAT LOST NOTHING KEEPS ITS ROWS: its snapshot is older than they are, and is refused for that.
func TestAHealthyNodeDoesNotGoBack(t *testing.T) {
	t.Parallel()
	n := readsPastACopy(t)
	e, _ := bootNode(t, &n.node, n.cfg)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	stream := worklet.Domain{}.Stream().Name
	view, err := e.ReanchorStatus(t.Context(), stream)
	if err != nil || view.OwnSnapshot != nil {
		t.Fatalf("the status names a snapshot to go back to: %+v (%v)", view.OwnSnapshot, err)
	}
	_, err = e.AdoptOwnSnapshot(t.Context(), OwnSnapshotRequest{Stream: stream, By: reanchorOperator,
		Confirm: statelog.ConfirmationOf(view.CreatedAt)})
	if why, told := statelog.Tell(err); !told || !strings.Contains(why, "nothing to go back for") {
		t.Fatalf("it went back, or was refused as %v", err)
	}
	if title := taskState(t, e, "t-1").title; title != n.last {
		t.Fatalf("the task reads %q, want %q", title, n.last)
	}
}

// NO BEAT THAT A SWAP OVERTAKES TAKES THE QUESTION BACK: what it held to the log is the rows before. The new ones can hold all that was
// read and still lie past their log's end, which the next beat finds first. That one is asked for at once.
//
// Mutations: judge again within the same beat; judge by where the rows stand by then, not as the beat began; ask for no other beat.
func TestABeatThatASwapOvertakesTakesNoQuestionBack(t *testing.T) {
	t.Parallel()
	n := readsPastACopy(t)
	n.brokerBack(t)
	n.drops(t, true)
	SeedStore(t, &n.node)
	e, _ := bootNodeWith(t, &n.node, n.cfg, func(back *Backends) { back.Fleet = readBetween{back.Fleet} })
	s, stream := e.core.Load().log, worklet.Domain{}.Stream().Name
	running := s.Domain(worklet.Domain{}.Name())
	waitUntil(t, 20*time.Second, "the loop to read the log to its end", running.runner.Drained)
	_, created, err := e.OwnSnapshotStatus(t.Context(), stream)
	if err != nil {
		t.Fatal(err)
	}
	over := make(chan struct{})
	t.Cleanup(func() { <-over }) // once the heartbeat is let go, which the swap waits for at its end
	standsStill(t, s)
	run, ended := context.WithCancel(s.run)
	ended()
	s.run = run // which every loop that is launched from here on ends by, before it reads anything
	inPlace, was := make(chan struct{}), s.replaced
	s.replaced = func() { was(); close(inPlace) }
	swaps := sync.OnceFunc(func() {
		go func() {
			defer close(over)
			_, swapErr := e.AdoptOwnSnapshot(context.WithoutCancel(t.Context()), OwnSnapshotRequest{Stream: stream, By: reanchorOperator,
				Confirm: statelog.ConfirmationOf(created)})
			if swapErr != nil {
				t.Errorf("the swap: %v", swapErr)
			}
		}()
		<-inPlace
	})
	look := looksAt(t.Context(), []*runningLog{running}, nil)[0]
	if look.err != nil {
		t.Fatal(look.err)
	}
	s.judgesReadAgain(onRead(t.Context(), swaps), running, look.stance)
	swaps()
	if running.runner.LostRead() == nil {
		t.Errorf("a beat took the question back, and nothing had held the new rows to the log: it refuses with %v", running.runner.StreamIdentity())
	}
	if len(s.heartbeatNudge) != 1 {
		t.Error("no beat is asked for, so the question stands to the next tick")
	}
	// And a beat that looked at the log before the swap and comes to the question after it.
	s.beatOn(t.Context(), running, look, beatReading{at: time.Now(), rowsErr: errors.New("not asked for here")})
	if running.runner.LostRead() == nil {
		t.Error("a beat that had looked at the log before the swap took the question back")
	}
}
