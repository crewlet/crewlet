package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/usage"
	"github.com/crewlet/crewlet/internal/worklet"
)

// divergedBroker is a broker restored from a copy older than node A's rows and
// then written past them by node B, whose own rows were the copy's age — the
// one restore a checkpoint past the log's end cannot show, because the log no
// longer ends below A's checkpoint by the time A looks.
type divergedBroker struct {
	// a and b are the two nodes' bootstraps: one broker directory, a store
	// each.
	a, b config.Bootstrap
	cfg  *config.Company

	// before is A's task as its rows held it before the restore, and
	// checkpoint A's tracker checkpoint then.
	before     taskFields
	checkpoint cursorRow

	// end is where the log ends once B has written past A's checkpoint, and
	// written how many records B appended after the restore.
	end     uint64
	written int
}

// stageDivergedBroker stages it on one embedded broker, one node at a time:
// the restore ([stageRestoredBroker]), and then B booting on it and writing
// until the log ends past A's checkpoint.
func stageDivergedBroker(t *testing.T) divergedBroker {
	t.Helper()
	d := stageRestoredBroker(t)
	d.writePast(t)
	return d
}

// stageRestoredBroker stages the restore alone: A writes a project, a task and
// an edit, the broker's store is copied — and so is A's, which becomes B — A
// writes the tail the copy never has, and the broker is restored from the
// copy. Nothing has written the restored log yet, so A's checkpoint is past
// its end.
func stageRestoredBroker(t *testing.T) divergedBroker {
	t.Helper()
	base := brokertest.TempDir(t)
	d := divergedBroker{a: testBootstrap(t)}
	d.a.Node.ID = "node-a"
	d.a.Store.Path = filepath.Join(base, "a", "crewlet.db")
	brokertest.StoreIn(&d.a.Stream, filepath.Join(base, "stream"))
	SeedStore(t, &d.a)
	cfg, err := config.ParseCompany([]byte(nativeCleanupCompany))
	if err != nil {
		t.Fatalf("parse the company: %v", err)
	}
	d.cfg = cfg
	copyDir := filepath.Join(base, "copy")

	// A, FIRST BOOT: what the copy will hold.
	e, back := bootNode(t, &d.a, cfg)
	waitUntil(t, 20*time.Second, "node A to admit seats", hydrated(t, e))
	at := time.Now().UTC()
	mustApply(t, e, "the project", func() (worklet.WriteResult, error) {
		return e.native.Load().writer.WriteDocument(t.Context(), "op-project",
			worklet.ProjectSubject("ENG"), "", worklet.Project{
				V: worklet.DocumentVersion, Key: "ENG", Name: "Engineering",
				CreatedAt: at, UpdatedAt: at,
			}, worklet.ChangeProjectCreated, nil)
	})
	mustApply(t, e, "the task", func() (worklet.WriteResult, error) {
		return e.native.Load().writer.CreateTask(t.Context(), "op-create", worklet.Task{
			V: worklet.DocumentVersion, ID: "t-1", Project: "ENG", Type: "task",
			Title: "copied", Status: worklet.StatusTodo,
			StatusGroup: worklet.GroupNotStarted, Priority: worklet.PriorityNormal,
			CreatedAt: at, UpdatedAt: at,
		}, nil)
	})
	mustApply(t, e, "the first edit", func() (worklet.WriteResult, error) {
		title := "in the copy"
		return e.native.Load().writer.UpdateTask(t.Context(), "op-edit-1", "t-1", "ENG",
			worklet.NoIfMatch, worklet.TaskPatch{Title: &title}, worklet.ChangeFields, nil)
	})
	keepsItsAlarms(t, e)
	e.Stop(context.Background())
	back.Close(context.Background())

	// THE COPY, and B: A's own store at the same moment.
	copyStoppedBroker(t, copyDir, d.a.Stream.StoreDir)
	d.b = d.a
	d.b.Node.ID = "node-b"
	d.b.Store.Path = filepath.Join(base, "b", "crewlet.db")
	if err := os.CopyFS(filepath.Dir(d.b.Store.Path), os.DirFS(filepath.Dir(d.a.Store.Path))); err != nil {
		t.Fatalf("copy node A's store as node B's: %v", err)
	}

	// A, SECOND BOOT: the tail the copy never has — several records, so the
	// log's end stays below A's checkpoint across a record or two the
	// restored log is written with.
	e2, back2 := bootNode(t, &d.a, cfg)
	waitUntil(t, 20*time.Second, "node A to admit seats again", hydrated(t, e2))
	for i := range 3 {
		mustApply(t, e2, "an edit after the copy", func() (worklet.WriteResult, error) {
			title, done := fmt.Sprintf("after the copy %d", i), worklet.StatusDone
			return e2.native.Load().writer.UpdateTask(t.Context(), fmt.Sprintf("op-edit-2-%d", i),
				"t-1", "ENG", worklet.NoIfMatch,
				worklet.TaskPatch{Title: &title, Status: &done}, worklet.ChangeStatus, nil)
		})
	}
	d.before = taskState(t, e2, "t-1")
	e2.Stop(context.Background())
	// ONCE IT HAS STOPPED: until then the checkpoint moves on over records that
	// no test writes, such as a barrier of the object collector's.
	d.checkpoint = readCursorRow(t, e2, worklet.Domain{}.Name())
	back2.Close(context.Background())

	// THE RESTORE.
	restoreBroker(t, copyDir, &d.a, &d.b)
	return d
}

// keepsItsAlarms waits until e's own file holds every alarm that e raised, which it does once
// somebody was told of it. A copy of a node stopped before that raises it again as it starts,
// and has a record of its own on the advisor's log that no case staged.
func keepsItsAlarms(t *testing.T, e *Engine) {
	t.Helper()
	alarms := e.retention.Load().alarms
	waitUntil(t, 20*time.Second, "the node to keep the alarms it raised", func() bool {
		if _, evaluated := alarms.Standing(); !evaluated {
			return false
		}
		up, kept := 0, 0
		for _, a := range alarms.Latest() {
			logs := 0
			for _, d := range a.Domains {
				logs += len(d.Domains)
			}
			up += max(1, len(a.Entries), logs)
		}
		if err := e.backends.Store.Read(t.Context(), func(tx *sql.Tx) error {
			return tx.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM alarm_standing WHERE cleared IS NULL`).Scan(&kept)
		}); err != nil {
			t.Fatalf("read the alarms the node keeps: %v", err)
		}
		return kept >= up
	})
}

// copyStoppedBroker copies the store directory of an embedded broker whose
// server has just stopped IN THIS PROCESS, leaving out every *.tmp.
//
// A stopped server can still be writing: nats-server's consumer-state flusher
// writes o.dat.tmp and renames it over o.dat outside the store's lock, and
// Stop waits for it at most 100 ms (filestore.go, consumerFileStore's
// writeStateLocked, waitOnFlusher), so a flush can outlive WaitForShutdown and
// os.CopyFS finds a listed o.dat.tmp renamed away. A temporary is never state
// (the rename publishes the write), and o.dat is copied whole from before or
// after the flush. An operator's copy never meets this: an exited process ends
// its flusher.
func copyStoppedBroker(t *testing.T, dst, src string) {
	t.Helper()
	err := filepath.WalkDir(src, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		switch {
		case entry.IsDir():
			return os.MkdirAll(target, 0o755)
		case strings.HasSuffix(entry.Name(), ".tmp"):
			return nil
		case !entry.Type().IsRegular():
			return fmt.Errorf("%s is not a regular file", path)
		}
		return copyFile(target, path)
	})
	if err != nil {
		t.Fatalf("copy the broker's store: %v", err)
	}
}

// copyFile copies one file to a path that must not exist yet.
func copyFile(dst, src string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// restoreBroker brings an embedded broker's store back from a copy into a
// directory of its own, and points the nodes' bootstraps at it.
//
// A fresh directory, not the original: a server stopped in this process may
// still be finishing a flush there ([copyStoppedBroker]), which could land in
// a store restored in place or fail its removal.
func restoreBroker(t *testing.T, from string, nodes ...*config.Bootstrap) {
	t.Helper()
	dir := filepath.Join(brokertest.TempDir(t), "restored")
	if err := os.CopyFS(dir, os.DirFS(from)); err != nil {
		t.Fatalf("restore the broker's store from the copy: %v", err)
	}
	for _, b := range nodes {
		b.Stream.StoreDir = dir
	}
}

// writePast boots B on the restored broker — its rows are the copy's age, so
// nothing it can see is wrong — writes the log past A's checkpoint, and
// PUBLISHES where that left it, as B's heartbeat would before it stopped: a
// fleet whose copy-age node never said how far it got hides every rule a peer's
// position feeds.
func (d *divergedBroker) writePast(t *testing.T) {
	t.Helper()
	eb, backB := bootNode(t, &d.b, d.cfg)
	waitUntil(t, 20*time.Second, "node B to admit seats", hydrated(t, eb))
	running := eb.core.Load().log.Domain(worklet.Domain{}.Name())
	for {
		stats, err := running.log.Stats(t.Context())
		if err != nil {
			t.Fatalf("read the restored log: %v", err)
		}
		if stats.LastSeq > d.checkpoint.at.Seq {
			d.end = stats.LastSeq
			break
		}
		d.written++
		mustApply(t, eb, "B's write after the restore", func() (worklet.WriteResult, error) {
			title := fmt.Sprintf("written after the restore %d", d.written)
			return eb.native.Load().writer.UpdateTask(t.Context(),
				fmt.Sprintf("op-b-%d", d.written), "t-1", "ENG", worklet.NoIfMatch,
				worklet.TaskPatch{Title: &title}, worklet.ChangeFields, nil)
		})
	}
	waitUntil(t, 10*time.Second, "node B to apply its own writes", func() bool {
		return running.runner.Committed().Seq >= d.end
	})
	eb.core.Load().log.publishPositions(t.Context())
	rows, _, err := eb.backends.Fleet.ReadablePositions(t.Context())
	if err != nil {
		t.Fatalf("read the register: %v", err)
	}
	for _, row := range rows {
		if row.NodeID != d.b.Node.ID {
			continue
		}
		if pos := row.Domains[worklet.Domain{}.Name()]; pos.Seq < d.end || pos.CheckpointStoredAt.IsZero() {
			t.Fatalf("node B published %+v, want its position at the log's end %d "+
				"naming the record it stands on", pos, d.end)
		}
	}
	eb.Stop(context.Background())
	backB.Close(context.Background())
}

// A NODE WHOSE RESTORED LOG WAS WRITTEN PAST ITS ROWS BEFORE IT BOOTED REFUSES
// THE DOMAIN AND APPLIES NOTHING PAST ITS CHECKPOINT.
//
// Its checkpoint is not past the log's end (the other node wrote past it), so
// a past-the-end check never fires, and resuming would land B's edits on rows
// holding A's tail, a mix no node can reconcile. The boot verifies the record
// at the checkpoint, finds B's there, and the node refuses reads and writes,
// applies nothing, donates nothing, tells the fleet and names the restored
// case.
func TestANodeWhoseRestoredLogWasWrittenPastItRefusesAndAppliesNothing(t *testing.T) {
	t.Parallel()
	d := stageDivergedBroker(t)

	e, _ := bootNode(t, &d.a, d.cfg)
	running := e.core.Load().log.Domain(worklet.Domain{}.Name())
	if err := running.runner.StreamIdentity(); !errors.Is(err, statelog.ErrLogDiverged) {
		t.Fatalf("at boot the tracker's identity is %v, want the divergence — the "+
			"log's record at the checkpoint is B's", err)
	}
	waitUntil(t, 10*time.Second, "the tracker's applier to stop on the divergence", func() bool {
		return errors.Is(running.runner.Stopped(), statelog.ErrLogDiverged)
	})
	if got := running.runner.Committed(); got != d.checkpoint.at {
		t.Fatalf("the tracker's checkpoint moved to %s, want it held at %s", got,
			d.checkpoint.at)
	}
	if got := taskState(t, e, "t-1"); got != d.before {
		t.Fatalf("the task is %+v and was %+v before the restore — the other "+
			"history's edits were applied on top of these rows", got, d.before)
	}

	// A WRITE REFUSES, naming the finding.
	title := "refused"
	_, err := e.native.Load().writer.UpdateTask(t.Context(), "op-refused", "t-1", "ENG",
		worklet.NoIfMatch, worklet.TaskPatch{Title: &title}, worklet.ChangeFields, nil)
	var refused *statelog.Unavailable
	if !errors.As(err, &refused) || refused.Reason != statelog.ReasonWrongStream ||
		!errors.Is(err, statelog.ErrLogDiverged) {
		t.Fatalf("a write on the diverged node returned %v, want wrong_stream over "+
			"the divergence", err)
	}

	// THE HEALTH AND THE STATUS SAY SO.
	s := e.core.Load().log
	health, err := s.health(t.Context(), running, s.readFloors(t.Context()))
	if err != nil {
		t.Fatalf("read the tracker's health: %v", err)
	}
	if !health.LogDiverged || health.Refusal(time.Now()) != statelog.RefuseWrongStream {
		t.Fatalf("the health is diverged=%v refusing %q, want the divergence "+
			"refusing wrong_stream", health.LogDiverged, health.Refusal(time.Now()))
	}
	for _, row := range e.core.Load().log.Status(t.Context()) {
		if row.Name == (worklet.Domain{}).Name() && (row.Ready ||
			!errors.Is(running.runner.StreamIdentity(), statelog.ErrLogDiverged)) {
			t.Fatalf("the replication status reads %+v for the diverged tracker", row)
		}
	}

	// THE FLEET IS TOLD, on this node's own row.
	e.core.Load().log.publishPositions(t.Context())
	rows, _, err := e.backends.Fleet.ReadablePositions(t.Context())
	if err != nil {
		t.Fatalf("read the register: %v", err)
	}
	published := false
	for _, row := range rows {
		if row.NodeID == d.a.Node.ID {
			published = row.Domains[worklet.Domain{}.Name()].LogDiverged
		}
	}
	if !published {
		t.Fatal("node A's own row does not say the log diverged from its rows")
	}

	// AND THE REANCHOR IT NEEDS IS THE RESTORED ONE, from where the log ends.
	view, err := e.ReanchorStatus(t.Context(), worklet.Domain{}.Stream().Name)
	if err != nil {
		t.Fatalf("ReanchorStatus: %v", err)
	}
	if view.Case != statelog.ReanchorRestored || view.Cursor != d.end {
		t.Fatalf("ReanchorStatus names the %q case at %d (%s), want the restored "+
			"case at the log's end, %d", view.Case, view.Cursor, view.Refusal, d.end)
	}
}

// A DIVERGED NODE KEEPS ITS VERDICT AFTER THE RECORD IT WAS FOUND BY IS GONE.
//
// The verdict compares the record the checkpoint names with the log's record
// at that sequence, which the log can lose (the trim, once the node is evicted
// and uncounted, or a hand purge). With nothing to compare, a restarted node
// would apply the other history on its rows and publish that the log no
// longer diverged, lifting every peer's truncation fence; so the verdict is
// recorded in the node estate when reached, and the restarted node still
// refuses, applies nothing and tells the fleet.
func TestADivergedNodeKeepsItsVerdictAfterTheRecordItWasFoundByIsGone(t *testing.T) {
	t.Parallel()
	d := stageDivergedBroker(t)

	// A MEETS THE DIVERGENCE AT BOOT, and records it.
	e, back := bootNode(t, &d.a, d.cfg)
	running := e.core.Load().log.Domain(worklet.Domain{}.Name())
	if err := running.runner.StreamIdentity(); !errors.Is(err, statelog.ErrLogDiverged) {
		t.Fatalf("at boot the tracker's identity is %v, want the divergence", err)
	}
	e.Stop(context.Background())
	back.Close(context.Background())

	// THE RECORD AT A'S CHECKPOINT GOES, purged through B's node on the one
	// broker both share.
	eb, backB := bootNode(t, &d.b, d.cfg)
	waitUntil(t, 20*time.Second, "node B to admit seats", hydrated(t, eb))
	logB := eb.core.Load().log.Domain(worklet.Domain{}.Name()).log
	if err := logB.Purge(t.Context(), d.checkpoint.at.Seq+1); err != nil {
		t.Fatalf("purge the log past A's checkpoint: %v", err)
	}
	stats, err := logB.Stats(t.Context())
	if err != nil || stats.FirstSeq <= d.checkpoint.at.Seq {
		t.Fatalf("the log starts at %d (%v), want past A's checkpoint %d", stats.FirstSeq,
			err, d.checkpoint.at.Seq)
	}
	eb.Stop(context.Background())
	backB.Close(context.Background())

	// A AGAIN: the log holds nothing at its checkpoint to compare, and it
	// still refuses.
	e2, _ := bootNode(t, &d.a, d.cfg)
	running2 := e2.core.Load().log.Domain(worklet.Domain{}.Name())
	if err := running2.runner.StreamIdentity(); !errors.Is(err, statelog.ErrLogDiverged) {
		t.Fatalf("after the restart the tracker's identity is %v, want the recorded "+
			"divergence — the rows are still the ones the log does not continue", err)
	}
	waitUntil(t, 10*time.Second, "the tracker's applier to stop on the divergence", func() bool {
		return errors.Is(running2.runner.Stopped(), statelog.ErrLogDiverged)
	})
	if got := taskState(t, e2, "t-1"); got != d.before {
		t.Fatalf("the task is %+v and was %+v before the restore — the restarted "+
			"node applied the other history on top of its rows", got, d.before)
	}
	title := "refused"
	_, err = e2.native.Load().writer.UpdateTask(t.Context(), "op-refused-2", "t-1", "ENG",
		worklet.NoIfMatch, worklet.TaskPatch{Title: &title}, worklet.ChangeFields, nil)
	if !errors.Is(err, statelog.ErrLogDiverged) {
		t.Fatalf("a write on the restarted node returned %v, want the divergence", err)
	}
	e2.core.Load().log.publishPositions(t.Context())
	rows, _, err := e2.backends.Fleet.ReadablePositions(t.Context())
	if err != nil {
		t.Fatalf("read the register: %v", err)
	}
	for _, row := range rows {
		if row.NodeID == d.a.Node.ID && !row.Domains[worklet.Domain{}.Name()].LogDiverged {
			t.Fatal("node A's own row no longer says the log diverged from its rows — " +
				"every peer's truncation fence lifts on it")
		}
	}
}

// unreadableAt is a log that answers where it ends, and not what stands on it.
type unreadableAt struct{ statelog.CheckpointLog }

func (unreadableAt) At(context.Context, uint64) (string, []byte, time.Time, bool, error) {
	return "", nil, time.Time{}, false, errors.New("the broker didn't answer")
}

// A WRITE AT ZERO COMPARES THE RECORD AT THE CHECKPOINT, within the call. A log restored and
// written past this node's rows ends above its checkpoint, so its ends say nothing, and until the
// next beat a write decided from rows that the log lost would land on it, where the nodes that
// don't hold those rows can't apply it. The runner here has no loop, which would find it as well.
//
// NOT PARALLEL: it swaps the process-wide logger.
//
// Mutations: leave the comparison out; leave it out where the log ends exactly at the checkpoint; clear a log that couldn't be
// compared; don't log the finding.
func TestAWriteAtZeroComparesTheRecordAtTheCheckpoint(t *testing.T) {
	logs := captureLogs(t)
	e, _ := aRunningNode(t)
	running := e.core.Load().log.Domain(worklet.Domain{}.Name())
	within := mustEvict(t, e, "the record at the checkpoint", "op-evict-x", "node-x").Position
	last := mustEvict(t, e, "one past it", "op-evict-y", "node-y").Position
	storedAt := func(at statelog.Position) time.Time {
		_, _, stored, held, err := running.log.At(t.Context(), at.Seq)
		if err != nil || !held {
			t.Fatalf("read the record at %s (held %v): %v", at, held, err)
		}
		return stored
	}
	stored := storedAt(within)
	entry, ok := registrationFor(worklet.Domain{}.Name())
	if !ok {
		t.Fatal("the register has no tracker domain")
	}
	created := running.runner.StreamCreatedAt()

	for name, c := range map[string]struct {
		at       statelog.Position
		consumed time.Time
		log      statelog.CheckpointLog
		identity error
		unread   bool
	}{
		"the record these rows applied": {at: within, consumed: stored, log: running.log},
		"another record":                {at: within, consumed: stored.Add(-time.Second), log: running.log, identity: statelog.ErrLogDiverged},
		"another one, the log's last": {at: last, consumed: storedAt(last).Add(-time.Second), log: running.log,
			identity: statelog.ErrLogDiverged},
		"a log that can't be read": {at: within, consumed: stored, log: unreadableAt{running.log}, unread: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := seamsStateLog(t)
			s.nodeID = "node-" + strings.ReplaceAll(name, " ", "-")
			deps := seamsRunnerDeps(t, s, entry)
			deps.Log, deps.Checkpoint, deps.CheckpointStoredAt = c.log, c.at, c.consumed
			deps.CheckpointKeyedTo, deps.StreamCreatedAt = created, created
			runner, err := statelog.NewRunner(deps)
			if err != nil {
				t.Fatalf("build the runner: %v", err)
			}
			ends, err := s.logEndsOf(entry.Domain.Name(), running.log, runner)(t.Context())
			if (err != nil) != c.unread {
				t.Fatalf("the log's ends = %+v, %v, want an error only where the record can't be read", ends, err)
			}
			if err == nil && ends.Last != last.Seq {
				t.Fatalf("the log ends at %d, want it at %s, where the case with the log's last record has its checkpoint", ends.Last, last)
			}
			if got := runner.StreamIdentity(); !errors.Is(got, c.identity) {
				t.Errorf("the publisher is told %v after it, want %v", got, c.identity)
			}
			found := false
			for _, line := range logs.records(t) {
				found = found || line["msg"] == "statelog_log_diverged" && line["node"] == s.nodeID
			}
			if want := c.identity != nil; found != want {
				t.Errorf("statelog_log_diverged was logged: %v, want %v", found, want)
			}
		})
	}
}

// answersAt is a log whose broker gives the next record seq, a copy of an earlier one where duplicate is set.
type answersAt struct {
	statelog.Appender
	seq       uint64
	duplicate bool
}

func (a answersAt) Append(context.Context, string, string, *uint64, []byte) (uint64, bool, error) {
	return a.seq, a.duplicate, nil
}

// WHERE THE BROKER PUTS THIS NODE'S OWN RECORD SAYS WHERE THE LOG ENDED. At or below what its rows had read, they aren't this
// log's, and the next write is refused with no heartbeat in between.
//
// NOT PARALLEL: it swaps the process-wide logger.
//
// Neither are they where it lands at or below the record of this node's own last reanchor, which its rows have still to read.
//
// Mutations: ask only for a place below the checkpoint; ask for the checkpoint alone; take a collapsed copy's place for the
// log's end.
func TestAnAppendAtOrBelowTheCheckpointStopsTheNextWrite(t *testing.T) {
	logs := captureLogs(t)
	entry, ok := registrationFor(worklet.Domain{}.Name())
	if !ok {
		t.Fatal("the register has no tracker domain")
	}
	const checkpoint, opener = 7, 9
	for name, c := range map[string]struct {
		seq       uint64
		opens     bool
		duplicate bool
		refused   bool
	}{
		"right past it":                {seq: checkpoint + 1},
		"exactly at it":                {seq: checkpoint, refused: true},
		"below it":                     {seq: checkpoint - 3, refused: true},
		"a copy of an earlier record":  {seq: checkpoint - 3, duplicate: true},
		"at its own reanchor's record": {seq: opener, opens: true, refused: true},
		"right past that one":          {seq: opener + 1, opens: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := seamsStateLog(t)
			s.nodeID = "node-" + strings.ReplaceAll(name, " ", "-")
			deps := seamsRunnerDeps(t, s, entry)
			deps.Checkpoint = statelog.Position{Stream: seamsSpec(entry).Name, Generation: 1, Seq: checkpoint}
			if c.opens {
				deps.CheckpointOpener = statelog.Opener{Generation: 1, Seq: opener, StoredAt: time.Date(2026, 1, 1, 0, 0, 1, 0, time.UTC)}
			}
			runner, err := statelog.NewRunner(deps)
			if err != nil {
				t.Fatalf("build the runner: %v", err)
			}
			watched := s.watchesEnd(answersAt{seq: c.seq, duplicate: c.duplicate}, entry.Domain.Name(), runner)
			if err := runner.StreamIdentity(); err != nil {
				t.Fatalf("before the append the runner refuses: %v", err)
			}
			if seq, duplicate, err := watched.Append(t.Context(), "subject", "op", nil, nil); seq != c.seq || duplicate != c.duplicate || err != nil {
				t.Fatalf("the append is answered %d, %v, %v, want the broker's own %d, %v", seq, duplicate, err, c.seq, c.duplicate)
			}
			if got := runner.StreamIdentity(); errors.Is(got, statelog.ErrAheadOfLog) != c.refused || (got != nil) != c.refused {
				t.Errorf("the next write is told %v, want it refused: %v", got, c.refused)
			}
			said := false
			for _, line := range logs.records(t) {
				said = said || line["msg"] == "statelog_ahead_of_log" && line["node"] == s.nodeID
			}
			if said != c.refused {
				t.Errorf("statelog_ahead_of_log was logged: %v, want %v", said, c.refused)
			}
		})
	}
}

// appliesMeanwhile is a log on which applied runs between the append and its answer.
type appliesMeanwhile struct {
	statelog.Appender
	applied func()
}

func (a appliesMeanwhile) Append(ctx context.Context, subject, msgID string, expect *uint64, body []byte) (uint64, bool, error) {
	seq, duplicate, err := a.Appender.Append(ctx, subject, msgID, expect, body)
	a.applied()
	return seq, duplicate, err
}

// THE ROWS ARE READ BEFORE THE APPEND. This node's own applier can have the new record before the broker's answer is here, and
// a healthy node would take its log for one that went back. What stood before a reanchor says nothing of the rows since.
//
// Mutation: read where the rows stand once the answer is here.
func TestAnAppendAppliedBeforeItsAnswerStopsNothing(t *testing.T) {
	t.Parallel()
	entry, ok := registrationFor(worklet.Domain{}.Name())
	if !ok {
		t.Fatal("the register has no tracker domain")
	}
	at := func(generation uint32, seq uint64) statelog.Position {
		return statelog.Position{Stream: seamsSpec(entry).Name, Generation: generation, Seq: seq}
	}
	for name, c := range map[string]struct{ before, after statelog.Position }{
		"applied meanwhile":     {before: at(1, 7), after: at(1, 8)},
		"re-anchored meanwhile": {before: at(1, 9), after: at(2, 8)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := seamsStateLog(t)
			deps := seamsRunnerDeps(t, s, entry)
			deps.Checkpoint = c.after
			runner, err := statelog.NewRunner(deps)
			if err != nil {
				t.Fatalf("build the runner: %v", err)
			}
			stands := statelog.Stance{At: c.before}
			watched := endWatcher{
				Appender: appliesMeanwhile{Appender: answersAt{seq: 8}, applied: func() { stands = runner.Stance() }},
				stands:   func() statelog.Stance { return stands },
				past:     func(_ context.Context, at statelog.Stance, last uint64) { runner.ObserveEnd(at, last) },
			}
			if _, _, err := watched.Append(t.Context(), "subject", "op", nil, nil); err != nil {
				t.Fatalf("append: %v", err)
			}
			if err := runner.StreamIdentity(); err != nil {
				t.Errorf("the next write is refused: %v", err)
			}
		})
	}
}

// A LOG THAT WAS BUILT AGAIN KEEPS ITS OWN REFUSAL. An eviction is the one write that these rows still make there, and it lands
// below them by nature: the operator goes on reading that the log was built again, the log line isn't repeated, and the
// reanchor that follows ends both findings.
//
// NOT PARALLEL: it swaps the process-wide logger.
//
// Mutations: name the log's end before its recreation; keep the end's finding over a reanchor.
func TestAnEvictionOnALogBuiltAgainLeavesItsRefusal(t *testing.T) {
	logs := captureLogs(t)
	entry, ok := registrationFor(worklet.Domain{}.Name())
	if !ok {
		t.Fatal("the register has no tracker domain")
	}
	s := seamsStateLog(t)
	s.nodeID = "node-on-a-rebuilt-log"
	first := time.Date(2026, 1, 1, 0, 0, 1, 0, time.UTC)
	again := first.Add(time.Hour)
	at := statelog.Position{Stream: seamsSpec(entry).Name, Generation: 1, Seq: 7}
	runner := runnerAt(t, s, entry, at, first)
	s.observeStream(t.Context(), entry.Domain.Name(), runner, runner.Stance(), jetstream.LogStats{CreatedAt: again, LastSeq: 1})
	if err := runner.StreamIdentity(); !errors.Is(err, statelog.ErrStreamRecreated) {
		t.Fatalf("before the eviction the runner says %v, want a log built again", err)
	}

	watched := s.watchesEnd(answersAt{seq: 2}, entry.Domain.Name(), runner)
	if _, _, err := watched.Append(t.Context(), "subject", "op", nil, nil); err != nil {
		t.Fatalf("append: %v", err)
	}
	if err := runner.StreamIdentity(); !errors.Is(err, statelog.ErrStreamRecreated) || errors.Is(err, statelog.ErrAheadOfLog) {
		t.Errorf("after the eviction the runner says %v, want a log built again and nothing else", err)
	}
	said := 0
	for _, line := range logs.records(t) {
		if line["msg"] == "statelog_ahead_of_log" && line["node"] == s.nodeID {
			said++
		}
	}
	if said != 1 {
		t.Errorf("statelog_ahead_of_log was logged %d times, want the heartbeat's alone", said)
	}

	at.Generation, at.Seq = 2, 2
	if err := runner.Reanchored(statelog.Checkpoint{At: at, KeyedTo: again}); err != nil {
		t.Fatalf("re-anchor: %v", err)
	}
	if err := runner.StreamIdentity(); err != nil {
		t.Errorf("after the reanchor the runner still refuses: %v", err)
	}
}

// EVERY WRITE OF THE ENGINE'S PUBLISHER IS WATCHED THAT WAY: an eviction that the broker puts at the first place of a log these
// rows have read past is logged as the log's end going back. By the line, since the next heartbeat reads the real end again.
//
// NOT PARALLEL: it swaps the process-wide logger.
//
// Mutation: hand the publisher the log itself.
func TestTheEnginesPublisherWatchesWhereItsRecordsLand(t *testing.T) {
	logs := captureLogs(t)
	e, _ := aRunningNode(t)
	s := e.core.Load().log
	running := s.Domain(worklet.Domain{}.Name())
	mustEvict(t, e, "one that these rows have read", "op-evict-x", "node-x")
	mustEvict(t, e, "and one after it", "op-evict-z", "node-z")
	if at := running.runner.Committed(); at.Seq < 2 {
		t.Fatalf("the rows stand at %s, want them past the first record", at)
	}
	pub, _, err := s.publisherOver(running.domain, running.spec, answersAt{Appender: running.log, seq: 1}, running.log,
		running.runner, running.reserve, nil)
	if err != nil {
		t.Fatalf("a publisher over a log that went back: %v", err)
	}
	gate, err := gateLogFor(s, running, pub)
	if err != nil {
		t.Fatalf("the gate's writer: %v", err)
	}
	res, err := gate.write(t.Context(), gateOperator, statelog.NewOpID(time.Now(), "evict-y"), "node-y", false, nil)
	for _, line := range logs.records(t) {
		if line["msg"] == "statelog_ahead_of_log" && line["domain"] == running.domain.Name() && line["last_seq"] == float64(0) {
			return
		}
	}
	t.Errorf("a record put at 1 below rows past it was answered %+v, %v, and nothing says that the log went back", res, err)
}

// NOR DO THE TWO RECORDS THAT NO PUBLISHER WRITES GO UNWATCHED: a linearizable read's barrier and the trim's record land on a
// log that went back as a write does, and the next write is refused by either's answer.
//
// NOT PARALLEL: it swaps the process-wide logger.
//
// Mutation: hand the read index, or the trim's sweep, the log itself.
func TestABarrierAndTheTrimsRecordAreWatchedToo(t *testing.T) {
	logs := captureLogs(t)
	e, back, running := trimmedTracker(t)
	s := e.core.Load().log
	entry, ok := registrationFor(running.domain.Name())
	if !ok {
		t.Fatal("the register has no tracker domain")
	}
	// A record that every applier takes, for the trim to append once more.
	subject, payload, _, held, err := running.log.At(t.Context(), barrierOn(t, running))
	if err != nil || !held {
		t.Fatalf("read a record of the log (held %v): %v", held, err)
	}
	for name, appends := range map[string]func(*runningLog) error{
		"a linearizable read's barrier": func(ahead *runningLog) error {
			index, err := s.indexFor(ahead.domain, ahead.spec, ahead.log, ahead.runner, ahead.signer, ahead.reserve)
			if err != nil {
				return err
			}
			reader, err := s.readerFor(ahead.domain, ahead.spec, index, ahead.runner, running)
			if err != nil {
				return err
			}
			// Whether the read itself is answered isn't asked here.
			_, err = reader.Read(t.Context(), statelog.Query{Level: statelog.ReadLinearizable,
				Scope: statelog.ScopeSet{Paths: []string{statelog.FrameworkScope}}}, func(*sql.Tx) error { return nil })
			t.Logf("the read is answered with %v", err)
			return nil
		},
		"the trim's record": func(ahead *runningLog) error {
			deps, sweeps := sweepingRetention(e, back.Fleet).sweepDeps(ahead)
			if !sweeps {
				return errors.New("the trim hands the tracker's log no anchor sweep")
			}
			_, _, err := deps.Log.Append(t.Context(), subject, "", nil, payload)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			// ROWS THAT HAD READ FURTHER than the log goes now, on the log as it is.
			at := running.runner.Committed()
			at.Seq += 1000
			ahead := &runningLog{domain: running.domain, spec: running.spec, log: running.log, signer: running.signer,
				reserve: running.reserve, evicted: running.evicted,
				runner: runnerAt(t, s, entry, at, running.runner.StreamCreatedAt())}
			if err := ahead.runner.StreamIdentity(); err != nil {
				t.Fatalf("before the append the runner refuses: %v", err)
			}
			seen := len(logs.records(t))
			if err := appends(ahead); err != nil {
				t.Fatalf("append: %v", err)
			}
			if err := ahead.runner.StreamIdentity(); !errors.Is(err, statelog.ErrAheadOfLog) {
				t.Errorf("the next write is told %v, want it refused", err)
			}
			said := false
			for _, line := range logs.records(t)[seen:] {
				said = said || line["msg"] == "statelog_ahead_of_log" && line["checkpoint"] == float64(at.Seq)
			}
			if !said {
				t.Error("statelog_ahead_of_log wasn't logged")
			}
		})
	}
}

// EVERY LOG'S FENCE COMPARES THE RECORD AT THE CHECKPOINT, each through its own wiring, but the usage log's: there a node derives
// only its own days, and joins another's with the log's last record of it before it puts that back. While it is behind, a newer
// record can have replaced its checkpoint's, and a healthy node would be refused wherever the trim's row can't be read.
//
// Mutations: give one domain's fence the bare ends; compare on the usage log too.
func TestEveryFenceButTheUsageLogsComparesTheRecordAtTheCheckpoint(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	s := e.core.Load().log
	var without []string
	for _, entry := range register() {
		name := entry.Domain.Name()
		running := s.Domain(name)
		if running == nil {
			t.Fatalf("the node doesn't run %s's log", name)
		}
		var at uint64
		if entry.Barrier != nil {
			at = barrierOn(t, running)
		} else {
			// Every applier passes a record that isn't a frame, which is all that the log needs here.
			var err error
			if at, _, err = running.log.Append(t.Context(), running.spec.SubjectPrefix+".a.record", "", nil, []byte("no frame")); err != nil {
				t.Fatalf("%s: append: %v", name, err)
			}
		}
		_, _, stored, held, err := running.log.At(t.Context(), at)
		if err != nil || !held {
			t.Fatalf("%s: read the record at %d (held %v): %v", name, at, held, err)
		}
		created := running.runner.StreamCreatedAt()
		deps := seamsRunnerDeps(t, s, entry)
		deps.Log, deps.CheckpointStoredAt = running.log, stored.Add(-time.Second)
		deps.Checkpoint = statelog.Position{Stream: running.spec.Name, Generation: running.runner.Committed().Generation, Seq: at}
		deps.CheckpointKeyedTo, deps.StreamCreatedAt = created, created
		runner, err := statelog.NewRunner(deps)
		if err != nil {
			t.Fatalf("%s: build the runner: %v", name, err)
		}
		seams, err := entry.NewSeams(s, running.spec, running.log, runner)
		if err != nil {
			t.Fatalf("%s: build its write authority: %v", name, err)
		}
		cleared := seams.Fence.ClearForZero(t.Context(), deps.Checkpoint)
		switch got := runner.StreamIdentity(); {
		case errors.Is(got, statelog.ErrLogDiverged):
		case got == nil:
			without = append(without, name)
		default:
			t.Errorf("%s: the next write is told %v (its fence: %v), want the log diverged or nothing", name, got, cleared)
		}
	}
	if len(without) != 1 || without[0] != (usage.Domain{}).Name() {
		t.Errorf("the fences of %v don't compare the record at the checkpoint, want the usage log's alone", without)
	}
}
