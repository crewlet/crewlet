package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/worklet"
)

// lostRead is one node that read its tracker's log further than an older copy of the broker reaches, stopped.
type lostRead struct {
	node config.Bootstrap
	cfg  *config.Company

	// copied is the older copy, kept the title the task had last in it, and last the one it had as the node stopped.
	copied, kept, last string

	// aged is a node whose rows are that copy's.
	aged config.Bootstrap
}

// readsPastACopy stages one, with a snapshot of its own taken between the copy and its last writes, and beside writes to
// the identity log before that snapshot.
func readsPastACopy(t *testing.T, beside ...string) *lostRead {
	t.Helper()
	n := beforeACopy(t)
	n.readsOn(t, beside...)
	return n
}

// beforeACopy stages that node as the copy is taken, and the other one beside it.
func beforeACopy(t *testing.T) *lostRead {
	t.Helper()
	d := stageRestoredBroker(t)
	n := &lostRead{node: d.b, cfg: d.cfg, copied: filepath.Join(brokertest.TempDir(t), "older"), kept: "in the copy",
		last: "after the snapshot 3"}
	copyStoppedBroker(t, n.copied, n.node.Stream.StoreDir)
	n.aged = n.node
	n.aged.Node.ID, n.aged.Store.Path = "node-aged", filepath.Join(t.TempDir(), "aged", "crewlet.db")
	if err := os.CopyFS(filepath.Dir(n.aged.Store.Path), os.DirFS(filepath.Dir(n.node.Store.Path))); err != nil {
		t.Fatal(err)
	}
	return n
}

// goesOnWithoutTheFirst evicts the node that wrote what the copy holds: it isn't coming back, and by its last row it may
// still serve each log as it is, so a reanchor would wait for it. WHERE THE CASE IS ABOUT e ALONE.
func goesOnWithoutTheFirst(t *testing.T, e *Engine) {
	t.Helper()
	res, err := e.NodeGate().Evict(t.Context(), GateRequest{Node: "node-a", OpID: statelog.NewOpID(time.Now(), "gone-for-good"),
		By: gateOperator, Force: true})
	if err != nil || !res.Complete() {
		t.Fatalf("the eviction of who is gone = %+v (%v), want every log to hold it", res, err)
	}
}

// bootsApart starts the node with its own snapshot loop kept to another directory. So does every start of it before
// [lostRead.readsOn] has taken the node's one snapshot: a loop that gets a turn leaves one in the node's directory, and
// beside a recent one none is taken.
func (n *lostRead) bootsApart(t *testing.T) (*Engine, *Backends) {
	t.Helper()
	apart := n.node
	apart.Store.SnapshotDir = filepath.Join(t.TempDir(), "elsewhere")
	e, back := bootNode(t, &apart, n.cfg)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	return e, back
}

// readsOn is the node reading on from there, up to its last writes.
func (n *lostRead) readsOn(t *testing.T, beside ...string) {
	t.Helper()
	e, back := n.bootsApart(t)
	retitle(t, e, "op-before", "t-1", "before the snapshot")
	for _, op := range beside {
		writesIdentity(t, e, op)
	}
	s := e.core.Load().log
	for _, running := range s.running() {
		endsInABarrier(t, running)
	}
	s.publishPositions(t.Context())
	snap := donatesTo(t, s, n.node.Store.SnapshotDirFor())
	var err error
	defer func() {
		if t.Failed() {
			t.Logf("its snapshot: %v", err)
		}
	}()
	waitUntil(t, 30*time.Second, "its snapshot", func() bool {
		s.publishPositions(t.Context())
		_, err = snap.Take(t.Context())
		return err == nil
	})
	for i := range 4 {
		retitle(t, e, fmt.Sprintf("op-after-%d", i), "t-1", fmt.Sprintf("after the snapshot %d", i))
	}
	s.publishPositions(t.Context())
	stopNode(e, back)
}

// donatesTo is a snapshotter of s's rows into dir that counts one other node. NEVER INTO THE
// DIRECTORY OF s'S OWN SNAPSHOT LOOP: two that take at once write over each other's copy.
func donatesTo(t *testing.T, s *stateLog, dir string) *statelog.Snapshotter {
	t.Helper()
	if dir == s.snapshotDir {
		t.Fatalf("%s's own snapshot loop writes to %s: boot it with another Store.SnapshotDir", s.nodeID, dir)
	}
	domains := make([]statelog.Registered, 0)
	for _, r := range s.registered() {
		domains = append(domains, r)
	}
	snap, err := statelog.NewSnapshotter(statelog.SnapshotDeps{Domains: domains, File: s.estate(), Dir: dir, NodeID: s.nodeID,
		EngineVersion: "v0.0.0-test", Interval: 24 * time.Hour,
		Recipients: func(context.Context) (int, error) { return 1, nil }})
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

// endsInABarrier is one linearizable read of a log, whose barrier is then the last record there: so ends every log that
// somebody read and nobody wrote to.
func endsInABarrier(t *testing.T, running *runningLog) {
	t.Helper()
	if !running.domain.ClaimsIdentity() {
		return
	}
	if _, err := running.reader.Read(t.Context(), statelog.Query{Level: statelog.ReadLinearizable},
		func(*sql.Tx) error { return nil }); err != nil {
		t.Fatalf("a linearizable read of %s: %v", running.spec.Name, err)
	}
	waitApplied(t, running)
}

// writesIdentity writes one record to the identity log, a second one beside the tracker's.
func writesIdentity(t *testing.T, e *Engine, op string) {
	t.Helper()
	w, err := e.IAMWriter().InvalidateAll(t.Context(), statelog.NewOpID(time.Now(), op), op)
	if err == nil {
		err = e.WaitReached(t.Context(), w.Result.Position)
	}
	if err != nil {
		t.Fatalf("a write to the identity log: %v", err)
	}
}

// identityWrites is how often e's rows say that each of [writesIdentity]'s was applied.
func identityWrites(t *testing.T, e *Engine) map[string]int {
	t.Helper()
	out := map[string]int{}
	if err := e.backends.Store.Replicated().Read(t.Context(), func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(t.Context(), `SELECT reason, COUNT(*) FROM iam_history WHERE op = ? GROUP BY reason`,
			string(iamdomain.OpInvalidate))
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var reason string
			var n int
			if err := rows.Scan(&reason, &n); err != nil {
				return err
			}
			out[reason] = n
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// brokerBack puts the whole broker back from the older copy, and the advisor's log as it stood: a node that is slow writes
// an alarm there by itself, and whether the copy lacks one, which a node rightly asks about, may not be up to the machine.
func (n *lostRead) brokerBack(t *testing.T) {
	t.Helper()
	advisor, left := advisordomain.Domain{}.Stream().Name, n.node.Stream.StoreDir
	restoreBroker(t, n.copied, &n.node)
	kept, restored := streamDir(t, left, advisor), streamDir(t, n.node.Stream.StoreDir, advisor)
	if err := errors.Join(os.RemoveAll(restored), os.CopyFS(restored, os.DirFS(kept))); err != nil {
		t.Fatalf("keep the advisor's log: %v", err)
	}
}

// trackerBack puts the tracker's log alone back from it, as `nats stream restore` does.
func (n *lostRead) trackerBack(t *testing.T) {
	t.Helper()
	streams := func(root string) string {
		found, err := filepath.Glob(filepath.Join(root, "jetstream", "*", "streams", worklet.Domain{}.Stream().Name))
		if err != nil || len(found) != 1 {
			t.Fatalf("the tracker's log under %s: %v (%v)", root, found, err)
		}
		return found[0]
	}
	whole := filepath.Join(brokertest.TempDir(t), "whole")
	copyStoppedBroker(t, whole, n.node.Stream.StoreDir)
	old := streams(whole)
	if err := os.RemoveAll(old); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(old, os.DirFS(streams(n.copied))); err != nil {
		t.Fatal(err)
	}
	n.node.Stream.StoreDir = whole
}

// drops removes the node's replicated database, and its own too where both, and puts empty ones there.
func (n *lostRead) drops(t *testing.T, both bool) {
	t.Helper()
	n.removes(t, store.ReplicatedPath(n.node.Store.Path, n.node.Store.ReplicatedPath))
	if both {
		n.removes(t, n.node.Store.Path)
	}
}

// removes deletes the databases at files, with what lies beside each.
func (n *lostRead) removes(t *testing.T, files ...string) {
	t.Helper()
	for _, file := range files {
		found, err := filepath.Glob(file + "*")
		if err != nil || len(found) == 0 {
			t.Fatalf("no database at %s (%v)", file, err)
		}
		for _, one := range found {
			if err := os.RemoveAll(one); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// manifests is the manifests of the node's snapshots.
func (n *lostRead) manifests(t *testing.T) []string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(n.node.Store.SnapshotDirFor(), "*.json"))
	if err != nil || len(found) == 0 {
		t.Fatalf("the node keeps no snapshot (%v)", err)
	}
	return found
}

// forgetsSnapshots removes them.
func (n *lostRead) forgetsSnapshots(t *testing.T) {
	t.Helper()
	if err := os.RemoveAll(n.node.Store.SnapshotDirFor()); err != nil {
		t.Fatal(err)
	}
}

// spoils makes each manifest one that can't be read.
func (n *lostRead) spoils(t *testing.T) {
	t.Helper()
	for _, file := range n.manifests(t) {
		if err := os.WriteFile(file, []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// refusesTheTracker holds e to answering nothing from its tracker's log, neither a read nor a write.
func refusesTheTracker(t *testing.T, e *Engine) {
	t.Helper()
	s := e.core.Load().log
	s.publishPositions(t.Context())
	health, err := s.health(t.Context(), s.Domain(worklet.Domain{}.Name()), s.readFloors(t.Context()))
	if err != nil || health.Refusal(time.Now()) != statelog.RefuseWrongStream {
		t.Fatalf("a read is refused as %q (%v), want %s", health.Refusal(time.Now()), err, statelog.RefuseWrongStream)
	}
	title := "over the question"
	if _, err = e.native.Load().writer.UpdateTask(t.Context(), statelog.NewOpID(time.Now(), "open"), "t-1", "ENG", worklet.NoIfMatch,
		worklet.TaskPatch{Title: &title}, worklet.ChangeFields, nil); err == nil {
		t.Fatal("a write is taken over an open question")
	}
}

// asksNothing holds e to asking about no log what it had read, and to no word of its own that it did.
func asksNothing(t *testing.T, e *Engine) {
	t.Helper()
	s := e.core.Load().log
	for _, running := range s.running() {
		if lost := running.runner.LostRead(); lost != nil {
			t.Fatalf("the node asks about %+v on %s, and nothing is lost", lost, running.spec.Name)
		}
	}
	known, err := statelog.ReadTo(t.Context(), s.db)
	if err != nil {
		t.Fatal(err)
	}
	for stream, read := range known {
		if read.Unread != nil {
			t.Fatalf("the node wrote that it asked about %s: %v", stream, read.Unread)
		}
	}
}

// remembersAsked is whether e's own database says that nobody can say how far it had read the tracker's log.
func remembersAsked(t *testing.T, e *Engine) bool {
	t.Helper()
	known, err := statelog.ReadTo(t.Context(), e.core.Load().log.db)
	if err != nil {
		t.Fatal(err)
	}
	return known[worklet.Domain{}.Stream().Name].Unread != nil
}

// A QUESTION OVER THE NODE'S OWN ROW WAITS FOR SOMEBODY, also where the log is whole and a snapshot of its reads: the node writes
// over that row, so nothing else ever says what it held.
//
// Mutations: take a snapshot's word for the row's; forget which of them couldn't be read.
func TestAQuestionOverTheNodesOwnRowStaysOverItsRestarts(t *testing.T) {
	t.Parallel()
	for name, snapshot := range map[string]bool{"beside a snapshot that reads": true, "with no snapshot": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := readsPastACopy(t)
			n.drops(t, true)
			if !snapshot {
				n.forgetsSnapshots(t)
			}
			SeedStore(t, &n.node)
			e, back := bootNodeWith(t, &n.node, n.cfg, func(back *Backends) { unreadRow(t, back, n.node.Node.ID, false) })
			for i, start := range []string{"started", "started again", "and once more"} {
				if i > 0 {
					stopNode(e, back)
					e, back = bootNode(t, &n.node, n.cfg)
				}
				s := e.core.Load().log
				running := s.Domain(worklet.Domain{}.Name())
				waitUntil(t, 20*time.Second, "the loop to read the log to its end", running.runner.Drained)
				s.publishPositions(t.Context())
				lost := running.runner.LostRead()
				if lost == nil || lost.By != statelog.WitnessRegister || lost.Unread == "" {
					t.Fatalf("%s the node asks %+v, want the question over its row", start, lost)
				}
				if err := running.runner.StreamIdentity(); !errors.Is(err, statelog.ErrReadBefore) ||
					!strings.Contains(err.Error(), "its row in the positions register") || strings.Contains(err.Error(), "repair that file") {
					t.Fatalf("%s the refusal says %v, want its row named and no file to repair", start, err)
				}
			}
			stopNode(e, back)
		})
	}
}

// A NODE THAT HAD READ MORE THAN ITS ROWS AND THE LOG NOW REACH ANSWERS NOTHING FROM THEM until somebody decides, by
// whichever witness is left, and says which: its database was lost and the log came back from an older copy. Served, it
// would give the numbers of the records that are gone out again, and nobody would hear of them.
func TestANodeAsksWhereItHadReadMoreThanIsLeft(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		lose    func(*testing.T, *lostRead)
		witness statelog.ReadWitness
		unread  bool
	}{
		"its own database remembers": {func(t *testing.T, n *lostRead) {
			n.brokerBack(t)
			n.drops(t, false)
			n.forgetsSnapshots(t)
		}, statelog.WitnessNode, false},
		"one log came back alone, and the register remembers": {func(t *testing.T, n *lostRead) {
			n.trackerBack(t)
			n.drops(t, true)
			n.forgetsSnapshots(t)
		}, statelog.WitnessRegister, false},
		"its snapshot remembers": {func(t *testing.T, n *lostRead) {
			n.brokerBack(t)
			n.drops(t, true)
		}, statelog.WitnessSnapshot, false},
		"its snapshot's manifest can't be read": {func(t *testing.T, n *lostRead) {
			n.brokerBack(t)
			n.drops(t, true)
			n.spoils(t)
		}, statelog.WitnessSnapshot, true},
		"its row in the register can't be read": {func(t *testing.T, n *lostRead) {
			n.brokerBack(t)
			n.drops(t, true)
			n.forgetsSnapshots(t)
		}, statelog.WitnessRegister, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := readsPastACopy(t)
			c.lose(t, n)
			if c.witness != statelog.WitnessNode {
				SeedStore(t, &n.node)
			}
			e, back := bootNodeWith(t, &n.node, n.cfg, func(back *Backends) {
				if c.unread && c.witness == statelog.WitnessRegister {
					unreadRow(t, back, n.node.Node.ID, false)
				}
			})
			s, tracker := e.core.Load().log, worklet.Domain{}.Name()
			running := s.Domain(tracker)
			lost := running.runner.LostRead()
			if lost == nil || lost.By != c.witness || (lost.Unread != "") != c.unread {
				t.Fatalf("the node started with %+v, want the question by %s", lost, c.witness)
			}
			// WHILE IT IS OPEN the loop reads what the log has, and nothing is answered from it.
			if remembersAsked(t, e) != c.unread {
				t.Fatalf("its own database says that it asked: %v, want %v", !c.unread, c.unread)
			}
			waitUntil(t, 20*time.Second, "the loop to read the log to its end", running.runner.Drained)
			refusesTheTracker(t, e)
			if again := running.runner.LostRead(); again == nil || again.By != c.witness {
				t.Fatalf("a beat later the node asks %+v, want the question by %s", again, c.witness)
			}
			title := "over the question"
			if _, err := e.native.Load().writer.UpdateTask(t.Context(), "op-open", "t-1", "ENG", worklet.NoIfMatch,
				worklet.TaskPatch{Title: &title}, worklet.ChangeFields, nil); !errors.Is(err, statelog.ErrReadBefore) {
				t.Fatalf("a write is answered %v, want %v", err, statelog.ErrReadBefore)
			}
			if halt, stands := running.runner.Halted(time.Now()); !stands || halt.Cause != statelog.StopReadBefore {
				t.Fatalf("the log stands as %+v (%v), want %s", halt, stands, statelog.StopReadBefore)
			}

			// IT ASKS AGAIN after a restart, over the rows it has read meanwhile.
			stopNode(e, back)
			e, back = bootNode(t, &n.node, n.cfg)
			s = e.core.Load().log
			running = s.Domain(tracker)
			if again := running.runner.LostRead(); again == nil || (again.Unread != "") != c.unread || c.unread && again.By != c.witness {
				t.Fatalf("started again, the node asks %+v, want what it asked before", again)
			}
			s.publishPositions(t.Context())
			if running.runner.LostRead() == nil {
				t.Fatal("a beat took the question back, and nobody had decided")
			}
			names := lost.Read.String()
			if c.unread {
				names = "can't be read"
				if c.witness == statelog.WitnessRegister {
					names = "couldn't be read"
				}
			}

			goesOnWithoutTheFirst(t, e)
			stream := worklet.Domain{}.Stream().Name
			view, err := e.ReanchorStatus(t.Context(), stream)
			if err != nil || view.Case != statelog.ReanchorLost {
				t.Fatalf("the status says case %q (%v), want %s", view.Case, err, statelog.ReanchorLost)
			}
			ask := ReanchorRequest{Stream: stream, Confirm: statelog.ConfirmationOf(view.CreatedAt), By: reanchorOperator}
			if _, err = e.Reanchor(t.Context(), ask); err == nil || !strings.Contains(err.Error(), "discard flag") ||
				!strings.Contains(err.Error(), names) {
				t.Fatalf("asked with no flag it says %v, want %q in it and the flag that gives it up", err, names)
			}
			ask.Discard = true
			plan, err := e.Reanchor(t.Context(), ask)
			if err != nil || plan.Case != statelog.ReanchorLost || (plan.ReadBefore == nil) != c.unread {
				t.Fatalf("with the flag it goes on as %+v (%v), want case %s", plan, err, statelog.ReanchorLost)
			}
			if lost := running.runner.LostRead(); lost != nil {
				t.Fatalf("decided, the question still stands: %+v", lost)
			}
			if remembersAsked(t, e) {
				t.Fatal("decided, its own database still says that nobody can say")
			}
			waitUntil(t, 20*time.Second, "the node to read on in its generation", running.runner.Drained)
			if got := taskState(t, e, "t-1").title; got != n.kept {
				t.Fatalf("the task reads %q, want %q, which the log kept", got, n.kept)
			}
			retitle(t, e, "op-decided", "t-1", "decided")
			s.publishPositions(t.Context())
			stopNode(e, back)
			e, _ = bootNode(t, &n.node, n.cfg)
			if lost := e.core.Load().log.Domain(tracker).runner.LostRead(); lost != nil {
				t.Fatalf("started again after the decision, the node asks again: %+v", lost)
			}
		})
	}
}

// A LOG THAT WAS BUILT AGAIN HOLDS NOTHING OF WHAT THE NODE HAD READ, and beside an empty database neither its number nor
// its beginning shows it: the node asks there too.
func TestANodeAsksWhereItsLogWasBuiltAgain(t *testing.T) {
	t.Parallel()
	n := readsPastACopy(t)
	n.forgetsSnapshots(t)
	tracker := worklet.Domain{}
	e, back := bootNode(t, &n.node, n.cfg)
	was := trackerStands(e)
	js := jetStreamOn(t, back)
	e.StopInstead()
	e.Stop(context.Background())
	if err := js.DeleteStream(t.Context(), tracker.Stream().Name); err != nil { // the next start builds it anew
		t.Fatal(err)
	}
	back.Close(context.Background())
	n.drops(t, false)

	e, _ = bootNode(t, &n.node, n.cfg)
	lost := e.core.Load().log.Domain(tracker.Name()).runner.LostRead()
	if lost == nil || lost.Read.Seq != was.Seq {
		t.Fatalf("the node asks about %+v, want record %d of the log that is gone", lost, was.Seq)
	}
	refusesTheTracker(t, e)
	view, err := e.ReanchorStatus(t.Context(), tracker.Stream().Name)
	if err != nil {
		t.Fatal(err)
	}
	ask := ReanchorRequest{Stream: tracker.Stream().Name, By: reanchorOperator, Discard: true,
		Confirm: statelog.ConfirmationOf(view.CreatedAt)}
	if _, err := e.Reanchor(t.Context(), ask); err == nil || !strings.Contains(err.Error(), "\"node-a\" isn't running") {
		t.Fatalf("with the discard flag it says %v, want the first node of all started, which read nothing by its row", err)
	}
	ask.Force = true // that one never comes back
	plan, err := e.Reanchor(t.Context(), ask)
	if err != nil || plan.ReadBefore == nil || plan.ReadBefore.Seq != was.Seq {
		t.Fatalf("it goes on as %+v (%v), want what it had read named as given up", plan, err)
	}
	if lost := e.core.Load().log.Domain(tracker.Name()).runner.LostRead(); lost != nil {
		t.Fatalf("decided, the question still stands: %+v", lost)
	}
}

// NOTHING IS ASKED where the log or the rows still hold what was read, nor where a manifest can't be read while
// either database says that the node read any log, the ones that nobody ever wrote to included: a question with nothing behind it stops the company.
func TestANodeAsksNothingWhereNothingIsLost(t *testing.T) {
	t.Parallel()
	for name, lose := range map[string]func(*testing.T, *lostRead){
		"its replicated database is gone and the log is whole": func(t *testing.T, n *lostRead) { n.drops(t, false) },
		"both its databases are gone and the log is whole":     func(t *testing.T, n *lostRead) { n.drops(t, true) },
		"a manifest that can't be read, over whole rows":       func(t *testing.T, n *lostRead) { n.spoils(t) },
		"a manifest that can't be read, over whole rows and an empty database of its own": func(t *testing.T, n *lostRead) {
			n.removes(t, n.node.Store.Path)
			n.spoils(t)
		},
		"a manifest that can't be read, beside its own word": func(t *testing.T, n *lostRead) {
			n.drops(t, false)
			n.spoils(t)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := readsPastACopy(t)
			lose(t, n)
			if _, err := os.Stat(n.node.Store.Path); errors.Is(err, os.ErrNotExist) {
				SeedStore(t, &n.node)
			}
			e, _ := bootNode(t, &n.node, n.cfg)
			asksNothing(t, e)
			waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
			if got := taskState(t, e, "t-1").title; got != n.last {
				t.Fatalf("the task reads %q, want %q", got, n.last)
			}
		})
	}
}

// NOR WHERE ITS LOG ENDS IN READS' BARRIERS, which move its checkpoint past the newest record its rows hold: over the
// whole log, once a trim took everything up to that checkpoint, and where a restore took the barriers alone. A restore
// that took a record behind such barriers is still asked about.
//
// Mutation: name the checkpoint as what was read, and the barriers alone are asked about.
func TestBarriersAtTheEndOfALogAreNothingLost(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ trims, restores, drops, writes bool }{
		"whole":                                   {},
		"whole, and its rows are gone":            {drops: true},
		"trimmed up to its checkpoint":            {trims: true},
		"trimmed, and its rows are gone":          {trims: true, drops: true},
		"the barriers alone are lost":             {restores: true, drops: true},
		"a record behind the barriers is as well": {restores: true, drops: true, writes: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := readsPastACopy(t)
			n.copied = filepath.Join(brokertest.TempDir(t), "before the barriers")
			copyStoppedBroker(t, n.copied, n.node.Stream.StoreDir)
			e, back := bootNode(t, &n.node, n.cfg)
			waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
			ctx, s := t.Context(), e.core.Load().log
			running := s.Domain(worklet.Domain{}.Name())
			stands := func() uint64 {
				t.Helper()
				at, err := statelog.StoodIn(ctx, s.estate().Reader(), running.domain)
				if err != nil {
					t.Fatal(err)
				}
				return at.Seq
			}
			before := stands()
			endsInABarrier(t, running)
			if c.writes {
				retitle(t, e, "op-behind", "t-1", "behind the barriers")
			}
			endsInABarrier(t, running)
			at := running.runner.Committed()
			if now := stands(); now >= at.Seq || now > before != c.writes {
				t.Fatalf("the rows hold %d, after %d, with the checkpoint at %d, which isn't this case", now, before, at.Seq)
			}
			s.publishPositions(ctx)
			if c.trims {
				if err := running.log.Purge(ctx, at.Seq+1); err != nil {
					t.Fatal(err)
				}
			}
			stopNode(e, back)
			if c.restores {
				n.brokerBack(t)
			}
			if c.drops {
				n.drops(t, false)
			}
			e, _ = bootNode(t, &n.node, n.cfg)
			lost := e.core.Load().log.Domain(worklet.Domain{}.Name()).runner.LostRead()
			if (lost != nil) != c.writes {
				t.Errorf("it asks about %+v, want a question: %v", lost, c.writes)
			}
		})
	}
}

// OF TWO NODES THAT LOST THEIR DATABASES, each asks about the one log that lost records with them: neither about one
// whose records the copy holds, nor about those that nobody wrote to, where the restore took reads' barriers alone.
// Its snapshot can be gone back to, though these logs don't hold the barrier that it ends at, and then each is read on
// from the last record it holds: the tracker's alone waits for a reanchor. A record that another node wrote since, right
// where such a barrier was, is applied like those after it.
//
// Mutations: name a snapshot's checkpoint as what its rows had read; hold a log to the barrier that a snapshot ends at.
func TestOnlyTheLogThatLostRecordsIsAskedAbout(t *testing.T) {
	t.Parallel()
	n := beforeACopy(t)
	e, back := n.bootsApart(t)
	writesIdentity(t, e, "in-the-copy")
	stopNode(e, back)
	n.copied = filepath.Join(brokertest.TempDir(t), "with an identity")
	copyStoppedBroker(t, n.copied, n.node.Stream.StoreDir)
	n.readsOn(t)
	n.aged.Stream = n.node.Stream
	p, back := bootNode(t, &n.aged, n.cfg)
	waitUntil(t, 20*time.Second, "the other node to admit seats", hydrated(t, p))
	for _, running := range p.core.Load().log.running() {
		endsInABarrier(t, running)
	}
	p.core.Load().log.publishPositions(t.Context())
	stopNode(p, back)

	// THE STAGING: the snapshot has records of two logs, and barriers alone of others.
	taken, _ := newestSnapshot(n.node.Store.SnapshotDirFor())
	tracker, identity, quiet := worklet.Domain{}.Name(), iamdomain.Domain{}.Name(), 0
	for name, at := range taken.Domains {
		if at.Seq > 0 && at.Holds.Seq == 0 {
			quiet++
		} else if (name == tracker || name == identity) && at.Holds.Seq == 0 {
			t.Fatalf("the snapshot has no record of %s", name)
		}
	}
	if quiet < 2 {
		t.Fatalf("the snapshot has %d logs that end in barriers alone, want several", quiet)
	}

	const since = 3
	n.brokerBack(t)
	n.aged.Stream = n.node.Stream
	n.drops(t, false)
	n.removes(t, store.ReplicatedPath(n.aged.Store.Path, n.aged.Store.ReplicatedPath))
	for _, node := range []*config.Bootstrap{&n.aged, &n.node} {
		e, back := bootNode(t, node, n.cfg)
		s := e.core.Load().log
		for _, running := range s.running() {
			waitUntil(t, 20*time.Second, "the loop to read "+running.spec.Name+" to its end", running.runner.Drained)
			if lost := running.runner.LostRead(); (lost != nil) != (running.domain.Name() == tracker) {
				t.Errorf("%s asks about %+v on %s, want a question on the tracker's log alone", node.Node.ID, lost, running.spec.Name)
			}
		}
		if node == &n.aged {
			// WRITTEN SINCE, the first where the snapshot's barrier was.
			for i := range since {
				writesIdentity(t, e, fmt.Sprintf("since-%d", i))
			}
			log, at := s.Domain(identity), taken.Domains[identity]
			if _, payload, stored, held, err := (statelog.VerifiedLog{Log: log.log, Verifier: log.verifier}).At(t.Context(), at.Seq); err != nil || !held {
				t.Fatalf("the identity log holds nothing at %d (%v)", at.Seq, err)
			} else if env, err := log.domain.Envelope(payload); err != nil || env.Kind == statelog.BarrierKind ||
				at.Holds.Seq >= at.Seq || statelog.SameRecord(stored, at.CheckpointStoredAt) {
				t.Fatalf("the snapshot ends at %d and holds %d, and the log has a %s there (%v), want a record written since",
					at.Seq, at.Holds.Seq, env.Kind, err)
			}
		}
		if node == &n.node {
			stream := worklet.Domain{}.Stream().Name
			_, created, err := e.OwnSnapshotStatus(t.Context(), stream)
			if err != nil {
				t.Fatalf("it can't go back to its snapshot, which costs no log anything: %v", err)
			}
			got, err := e.AdoptOwnSnapshot(t.Context(), OwnSnapshotRequest{Stream: stream, By: reanchorOperator,
				Confirm: statelog.ConfirmationOf(created)})
			if err != nil || !slices.Equal(got.Decide, []string{stream}) {
				t.Fatalf("it goes back to %+v (%v), want the tracker's log alone to wait", got, err)
			}
			var opened int
			if err := e.backends.Store.Replicated().Read(t.Context(), func(tx *sql.Tx) error {
				return tx.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM statelog_reanchored`).Scan(&opened)
			}); err != nil || opened != 0 {
				t.Errorf("its rows say that they stand after %d reanchors (%v), and nobody ran one", opened, err)
			}
			writesIdentity(t, e, "after-the-snapshot")
			wrote := map[string]int{"in-the-copy": 1, "after-the-snapshot": 1}
			for i := range since {
				wrote[fmt.Sprintf("since-%d", i)] = 1
			}
			if applied := identityWrites(t, e); !maps.Equal(applied, wrote) {
				t.Errorf("its rows say that these were applied: %v, want each once: %v", applied, wrote)
			}
			stopNode(e, back)
			e, back = bootNode(t, node, n.cfg)
			if again := reanchorWhatItIsAheadOn(t, e); !slices.Equal(again, []string{tracker}) {
				t.Errorf("started again, it is refused %v, want the tracker alone", again)
			}
			waitUntil(t, 20*time.Second, "the node to admit seats again", hydrated(t, e))
		}
		stopNode(e, back)
	}
}

// NOR OF A NODE THAT HAS READ NOTHING YET: a lone node's first start, and one that joins a company with no rows.
func TestANodeWithNothingReadIsAskedNothing(t *testing.T) {
	t.Parallel()
	first := testBootstrap(t)
	first.Node.ID = "node-first"
	first.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
	brokertest.StoreIn(&first.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
	SeedStore(t, &first)
	n := readsPastACopy(t)
	e, back := bootNode(t, &first, n.cfg)
	asksNothing(t, e)
	waitUntil(t, 20*time.Second, "the first node to admit seats", hydrated(t, e))
	asksNothing(t, e)
	stopNode(e, back)

	joins := n.node
	joins.Node.ID, joins.Store.Path = "node-joins", filepath.Join(t.TempDir(), "crewlet.db")
	SeedStore(t, &joins)
	e, _ = bootNode(t, &joins, n.cfg)
	asksNothing(t, e)
	waitUntil(t, 20*time.Second, "the node that joins to read the log to its end",
		e.core.Load().log.Domain(worklet.Domain{}.Name()).runner.Drained)
	asksNothing(t, e)
	if got := taskState(t, e, "t-1").title; got != n.last {
		t.Fatalf("the task reads %q, want %q", got, n.last)
	}
}

// A LONE NODE WITH A BACKUP GOES ON FROM THAT ONE'S COPY OF THE DATABASE, put in the lost one's place: the rows hold what
// the log lost up to the backup, and the reanchor asks about what came after it alone.
func TestABackupsDatabasePutBackKeepsWhatItHeld(t *testing.T) {
	t.Parallel()
	n := readsPastACopy(t)
	e, back := bootNode(t, &n.node, n.cfg)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	dir := filepath.Join(t.TempDir(), "backup")
	if _, err := e.Backups().Take(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	retitle(t, e, "op-after-backup", "t-1", "after the backup")
	e.core.Load().log.publishPositions(t.Context())
	last := trackerStands(e)
	stopNode(e, back)
	n.brokerBack(t)
	n.drops(t, false)
	n.forgetsSnapshots(t)
	stream := worklet.Domain{}.Stream().Name

	e, back = bootNode(t, &n.node, n.cfg)
	refusesTheTracker(t, e)
	stopNode(e, back)
	n.drops(t, false)
	if err := copyFile(store.ReplicatedPath(n.node.Store.Path, n.node.Store.ReplicatedPath),
		filepath.Join(dir, "store-replicated.db")); err != nil {
		t.Fatal(err)
	}
	e, _ = bootNode(t, &n.node, n.cfg)
	refusesTheTracker(t, e)
	view, err := e.ReanchorStatus(t.Context(), stream)
	if err != nil || view.Case != statelog.ReanchorRestored {
		t.Fatalf("the status says case %q (%v), want %s", view.Case, err, statelog.ReanchorRestored)
	}
	plan, err := e.Reanchor(t.Context(), ReanchorRequest{Stream: stream, By: reanchorOperator, Discard: true,
		Confirm: statelog.ConfirmationOf(view.CreatedAt)})
	if err != nil || plan.ReadBefore == nil || plan.ReadBefore.Seq != last.Seq {
		t.Fatalf("it goes on as %+v (%v), want record %d named as given up", plan, err, last.Seq)
	}
	if title := taskState(t, e, "t-1").title; title != n.last {
		t.Fatalf("the task reads %q, want %q, which the backup held", title, n.last)
	}
}
