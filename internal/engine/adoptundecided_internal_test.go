package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/advisor/duty"
	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/usage"
	"github.com/crewlet/crewlet/internal/worklet"
)

// saidWithin is how long a case waits for a node to say what keeps it from adopting. The
// node asks every log first and may take [statelog.WeighBudget] over that; the rest is for
// the pass that asks, on a loaded machine.
const saidWithin = statelog.WeighBudget + 20*time.Second

// saysItIsKeptOut waits until s says of the tracker's log, stopped by cause, that records keep
// this node from a peer's snapshot, named as named has them. What it said last instead is told
// where the wait runs out.
func saysItIsKeptOut(t *testing.T, s *stateLog, cause statelog.StopCause, what string, named func(kept string) bool) {
	t.Helper()
	var halt statelog.Halt
	var stands bool
	defer func() {
		if t.Failed() {
			t.Logf("%s last said %+v (%v) of why it adopts nothing", s.nodeID, halt, stands)
		}
	}()
	on := s.Domain(worklet.Domain{}.Name()).runner
	waitUntil(t, saidWithin, what, func() bool {
		s.publishPositions(t.Context())
		halt, stands = on.Halted(time.Now())
		return stands && halt.Cause == cause && named(halt.Kept)
	})
}

// A NODE WHOSE ROWS HOLD WHAT ONE LOG LOST KEEPS THEM WHEN A PEER RE-ANCHORS
// ANOTHER LOG.
//
// A restored broker rewinds every log, and here A is ahead on the tracker's and
// B on the knowledge base's. A re-anchors the tracker, so B's tracker rows are
// passed and it needs a snapshot; but a snapshot is adopted whole, and nobody has
// decided yet about the pages only B holds.
//
// NOR ABOUT THE ALARMS IT KEPT: a node writes each one it raises to the advisor's log
// by itself, so B is ahead there as well. Every log that keeps B out is named. A may be
// ahead there too and re-anchor it, or have lost nothing and leave B's alarm kept: both
// are staged, neither left to timing.
func TestAPeersReanchorOfOneLogKeepsWhatOnlyThisNodeHoldsOfAnother(t *testing.T) {
	t.Parallel()
	for name, alarmKept := range map[string]bool{"the peer decided about the alarms": false, "the peer lost no alarm": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			keepsWhatOnlyThisNodeHolds(t, alarmKept)
		})
	}
}

// keepsWhatOnlyThisNodeHolds is the case above, with B's alarm kept as alarmKept says.
//
// WHERE IT IS, SO IS A READ'S BARRIER ALONE, on the email log: nothing on B tells one from a
// record that wrote rows. It wrote none, so no donor is asked for it once that log is decided.
//
// Mutations: ask a donor for a barrier; keep no log that B's rows name no record of.
func keepsWhatOnlyThisNodeHolds(t *testing.T, alarmKept bool) {
	t.Helper()
	d := stageRestoredBroker(t)
	pages, tracker := doclet.Domain{}.Name(), worklet.Domain{}.Name()
	pagesLog, advisorLog := doclet.Domain{}.Stream().Name, advisordomain.Domain{}.Stream().Name
	emailLog := emaildomain.Domain{}.Stream().Name
	const onlyOnB = "written before the restore, on B alone"
	held := func(e *Engine) int {
		return countRows(t, e, `SELECT COUNT(*) FROM pages_containers WHERE purpose = ?`, onlyOnB)
	}

	// THE ADVISOR'S LOG: A raises more alarms on the broker it left than B will, which the
	// copy lacks, or the restored broker has that log as A left it, and the email log too, on
	// which this company has nothing but barriers.
	if alarmKept {
		for _, stream := range []string{advisorLog, emailLog} {
			restored := streamDir(t, d.a.Stream.StoreDir, stream)
			if err := os.RemoveAll(restored); err != nil {
				t.Fatalf("remove the restored %s: %v", stream, err)
			}
			copyStoppedBroker(t, restored, streamDir(t, d.left().Stream.StoreDir, stream))
		}
	} else {
		loseAlarmsOfA(t, d)
	}

	// B'S TAIL of the knowledge base, on a broker of its own that starts from the
	// same copy: against the restored log it is what a tail the copy missed is.
	alone := d.b
	restoreBroker(t, d.a.Stream.StoreDir, &alone)
	eb, backB := bootNode(t, &alone, d.cfg)
	waitUntil(t, 20*time.Second, "node B to admit seats", hydrated(t, eb))
	const written = 5
	for i := range written {
		if _, _, err := eb.native.Load().pages.EnsureContainer(t.Context(), testActivation,
			fmt.Sprintf("ONLY%d", i), "Only on B", onlyOnB); err != nil {
			t.Fatalf("a page write on B: %v", err)
		}
	}
	waitUntil(t, 10*time.Second, "node B to hold its pages", func() bool { return held(eb) == written })
	raiseAlarmsOn(t, eb, d.b.Node.ID, 1)
	readsEndOf(t, eb, emaildomain.Domain{}.Name())
	eb.Stop(context.Background())
	backB.Close(context.Background())

	// A RE-ANCHORS every log it is ahead on, the tracker among them, and takes the
	// snapshot its peers adopt.
	ea, backA := bootNode(t, &d.a, d.cfg)
	a := ea.core.Load().log
	alarmsAt := a.Domain(advisordomain.Domain{}.Name()).runner.Committed().Seq
	reanchored := reanchorWhatItIsAheadOn(t, ea)
	if at := a.Domain(tracker).runner.Committed(); at.Generation != 1 {
		t.Fatalf("A re-anchored %v and its tracker stands at %s, want generation 1", reanchored, at)
	}
	if at := a.Domain(pages).runner.Committed(); at.Generation != 0 {
		t.Fatalf("A re-anchored the knowledge base too (%s), so somebody decided about B's pages", at)
	}
	if slices.Contains(reanchored, advisordomain.Domain{}.Name()) == alarmKept {
		t.Fatalf("A re-anchored %v, want the advisor's log among them: %v", reanchored, !alarmKept)
	}
	a.publishPositions(t.Context())
	offered := snapshotOf(t, ea, d.a.Node.ID)
	ea.Stop(context.Background())
	backA.Close(context.Background())

	// B BOOTS on the restored broker with A's snapshot on offer.
	eb, back := bootNodeWith(t, &d.b, d.cfg, offered)
	b := eb.core.Load().log
	if n := held(eb); n != written {
		t.Fatalf("B holds %d of the %d pages only it held, its tracker at %s and its knowledge base at %s (A "+
			"re-anchored %v): the snapshot it adopted for the tracker replaced them, and nobody decided that",
			n, written, b.Domain(tracker).runner.Committed(), b.Domain(pages).runner.Committed(), reanchored)
	}
	if err := b.Domain(pages).runner.StreamIdentity(); !errors.Is(err, statelog.ErrAheadOfLog) &&
		!errors.Is(err, statelog.ErrLogDiverged) {
		t.Fatalf("B's knowledge base is %v, want its rows past the log or on another record: it kept nothing "+
			"that had to be decided", err)
	}
	if at := b.Domain(advisordomain.Domain{}.Name()).runner.Committed().Seq; !alarmKept && at > alarmsAt {
		t.Fatalf("B stands at %d on the advisor's log and A at %d, want A as far, so that its reanchor decides B's alarm", at, alarmsAt)
	}

	// SOMEBODY IS TOLD, on the log the peer re-anchored, and which records keep it out.
	saysItIsKeptOut(t, b, statelog.StopUndecided, fmt.Sprintf("B to adopt nothing over its rows of %s, and of %s %v, A having re-anchored %v",
		pagesLog, advisorLog, alarmKept, reanchored), func(kept string) bool {
		return strings.Contains(kept, pagesLog) && strings.Contains(kept, advisorLog) == alarmKept &&
			(!alarmKept || strings.Contains(kept, emailLog))
	})
	if n := held(eb); n != written {
		t.Fatalf("B holds %d of its %d pages once its heartbeat asked", n, written)
	}

	// A REANCHOR OF EACH SUCH LOG IS THE DECISION: one lifts that log alone, and after
	// the last nothing keeps B out.
	rows, _, err := back.Fleet.ReadablePositions(t.Context())
	if err != nil {
		t.Fatalf("read the register: %v", err)
	}
	i := slices.IndexFunc(rows, func(row coord.NodePositions) bool { return row.NodeID == d.a.Node.ID })
	if i < 0 {
		t.Fatalf("A has no row in %+v", rows)
	}
	quietHeartbeat(b)
	need, err := b.replayable(t.Context(), b.openLogs())
	names := func(stream string) func(statelog.LostRows) bool {
		return func(l statelog.LostRows) bool { return l.Stream == stream }
	}
	tail := slices.IndexFunc(need.kept, names(pagesLog))
	if err != nil || tail < 0 || need.kept[tail].From == 0 || slices.ContainsFunc(need.kept, names(advisorLog)) != alarmKept ||
		alarmKept && !slices.ContainsFunc(need.kept, names(emailLog)) {
		t.Fatalf("replayable keeps %+v, %v, want B's tail of the knowledge base, and its alarm and its barrier: %v",
			need.kept, err, alarmKept)
	}
	for len(need.kept) > 0 {
		was, stream := len(need.kept), need.kept[0].Stream
		running := b.running()[slices.IndexFunc(b.running(), func(r *runningLog) bool { return r.spec.Name == stream })]
		domain := running.domain.Name()
		var wrote bool
		if _, wrote, err = statelog.NewestConsumed(t.Context(), b.estate().Reader(), running.domain); err != nil ||
			wrote && stream == emailLog {
			t.Fatalf("B's rows name a record of %s: %v (%v), want barriers alone on the email log: the premise fails",
				stream, wrote, err)
		}
		pos := rows[i].Domains[domain]
		pos.Generation++
		rows[i].Domains[domain] = pos
		if err := back.Fleet.PutPositions(t.Context(), rows[i]); err != nil {
			t.Fatalf("publish A's row: %v", err)
		}
		if need, err = b.replayable(t.Context(), b.openLogs()); err != nil || len(need.kept) != was-1 ||
			slices.ContainsFunc(need.kept, names(stream)) || !slices.Contains(need.passed, domain) ||
			(need.want.Holding[domain].Seq != 0) != wrote {
			t.Fatalf("replayable = %+v, %v once A re-anchored %s too, want that log no longer kept, and its newest "+
				"record asked for where B's rows name one: %v", need, err, stream, wrote)
		}
	}
}

// left is node A on the broker it wrote to before the restore.
func (d divergedBroker) left() config.Bootstrap {
	left := d.a
	left.Stream.StoreDir = filepath.Join(filepath.Dir(filepath.Dir(d.a.Store.Path)), "stream")
	return left
}

// loseAlarmsOfA has A write alarms on the broker it left, so that it lost more of the
// advisor's log than a node that raises one or two by itself, and a read's barrier on the
// log of each domain in read.
func loseAlarmsOfA(t *testing.T, d divergedBroker, read ...string) {
	t.Helper()
	left := d.left()
	e, back := bootNode(t, &left, d.cfg)
	raiseAlarmsOn(t, e, d.a.Node.ID, 8)
	for _, domain := range read {
		readsEndOf(t, e, domain)
	}
	e.Stop(context.Background())
	back.Close(context.Background())
}

// readUnasked is each domain whose log's end a node reads with nobody asking, as the object
// store's collector does. A case in which B has to adopt has A lose a barrier on each, since
// one that B alone lost keeps it out, whenever B's collector ran. The tracker isn't among
// them: every case has A lose edits of it.
func readUnasked() []string {
	domains := maps.Clone(pinnedDomains())
	delete(domains, worklet.Domain{}.Name())
	return slices.Sorted(maps.Keys(domains))
}

// readsEndOf leaves a read's barrier on e's log of domain, as a node that reads its end
// does, and waits until the node's rows are as far.
func readsEndOf(t *testing.T, e *Engine, domain string) {
	t.Helper()
	running := e.core.Load().log.Domain(domain)
	seq := barrierOn(t, running)
	waitUntil(t, 10*time.Second, running.spec.Name+"'s barrier to be consumed", func() bool {
		return running.runner.Committed().Seq >= seq
	})
}

// raiseAlarmsOn has e write n alarms of node's to the advisor's log.
func raiseAlarmsOn(t *testing.T, e *Engine, node string, n int) {
	t.Helper()
	alarms, ok := e.AdvisorWrites()
	if !ok {
		t.Fatalf("%s reaches no advisor log", node)
	}
	advisor := e.core.Load().log.Domain(advisordomain.Domain{}.Name())
	for i := range n {
		name := fmt.Sprintf("raised-on-%s-alone-%d", node, i)
		res, err := alarms.RaiseAlarm(t.Context(), advisordomain.Call{By: duty.Engine, OpID: statelog.NewOpID(time.Now(), name)},
			advisordomain.AlarmRaise{Node: node, Kind: string(statelog.KindPoolStarved), Instance: name,
				RaisedAt: time.Now().UTC()})
		requireApplied(t, advisor, "an alarm of "+node, res, err)
	}
}

// streamDir is where the stopped broker whose store is under root keeps stream.
func streamDir(t *testing.T, root, stream string) string {
	t.Helper()
	var found []string
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.IsDir() && entry.Name() == stream {
			found = append(found, path)
		}
		return err
	}); err != nil || len(found) != 1 {
		t.Fatalf("%s is kept at %v under %s (%v), want one directory", stream, found, root, err)
	}
	return found[0]
}

// A NODE THAT WAS DOWN KEEPS WHAT NOBODY ELSE HOLDS. B wrote further along the
// tracker's log than A before the restore, and the register came back as old as the log,
// so A re-anchors as the furthest there is. B's rows past A's are in no other database
// then, and only somebody who knows of them can give them up: by evicting B, for as long
// as it stays evicted. Even so they stand until a snapshot is there to replace them.
//
// B TOOK A SNAPSHOT OF ITS OWN before the restore, as any node does in time, and its donor
// answers B's own ask that a log left it. That hides nothing of what A's answer says.
//
// Mutations: adopt wherever a peer re-anchored; leave B's standing on the log out; let a
// readmission give rows up; answer for every copy of the usage days; evict B on one log;
// take the snapshot that a log left for one that B couldn't install.
func TestANodeThatWasDownKeepsWhatTheReanchorDidNotKnowOf(t *testing.T) {
	t.Parallel()
	d := stageRestoredBroker(t)
	tracker, trackerLog := worklet.Domain{}.Name(), worklet.Domain{}.Stream().Name
	loseAlarmsOfA(t, d, readUnasked()...)

	// B'S TAIL, on a broker of its own that starts from the same copy. Its own snapshot loop
	// keeps to another directory ([donatesTo]).
	alone := d.b
	alone.Store.SnapshotDir = filepath.Join(t.TempDir(), "elsewhere")
	restoreBroker(t, d.a.Stream.StoreDir, &alone)
	eb, backB := bootNode(t, &alone, d.cfg)
	waitUntil(t, 20*time.Second, "node B to admit seats", hydrated(t, eb))
	last := ""
	for i := 0; eb.core.Load().log.Domain(tracker).runner.Committed().Seq < d.checkpoint.at.Seq+4; i++ {
		last = fmt.Sprintf("on B alone %d", i)
		mustApply(t, eb, "an edit on B", func() (worklet.WriteResult, error) {
			return eb.native.Load().writer.UpdateTask(t.Context(), fmt.Sprintf("op-b-%d", i), "t-1", "ENG",
				worklet.NoIfMatch, worklet.TaskPatch{Title: &last}, worklet.ChangeFields, nil)
		})
	}
	// And an alarm, as a node alone for long enough raises by itself, and a read's barrier.
	raiseAlarmsOn(t, eb, d.b.Node.ID, 1)
	readsEndOf(t, eb, emaildomain.Domain{}.Name())
	wrote := eb.core.Load().log.Domain(tracker).runner.Committed().Seq
	ownSnapshot := donatesTo(t, eb.core.Load().log, d.b.Store.SnapshotDirFor())
	waitUntil(t, 30*time.Second, "B to have a snapshot of its own that holds its last edit", func() bool {
		eb.core.Load().log.publishPositions(t.Context())
		taken, err := ownSnapshot.Take(t.Context())
		return err == nil && taken.Domains[tracker].Seq >= wrote
	})
	eb.Stop(context.Background())
	backB.Close(context.Background())

	// A RE-ANCHORS every log it is ahead on.
	ea, backA := bootNode(t, &d.a, d.cfg)
	a := ea.core.Load().log
	if did := reanchorWhatItIsAheadOn(t, ea); !slices.Contains(did, tracker) {
		t.Fatalf("A re-anchored %v, want the tracker among them", did)
	}
	a.publishPositions(t.Context())
	offered := snapshotOf(t, ea, d.a.Node.ID)
	ea.Stop(context.Background())
	backA.Close(context.Background())

	// B COMES BACK with A's snapshot on offer.
	eb, backB = bootNodeWith(t, &d.b, d.cfg, offered)
	b := eb.core.Load().log
	if got := taskState(t, eb, "t-1").title; got != last {
		t.Fatalf("B's task reads %q, want %q: A's snapshot replaced what only B held, and nobody decided that", got, last)
	}
	saysItIsKeptOut(t, b, statelog.StopUndecided, "B to say what keeps it from adopting", func(kept string) bool {
		return strings.Contains(kept, trackerLog)
	})
	quietHeartbeat(b)
	// ASKED AGAIN, NOW THAT ITS OWN DONOR ANSWERS TOO: the first ask can come before that serves.
	waitUntil(t, 20*time.Second, "B's own donor to serve a snapshot that the tracker's log left", func() bool {
		own, have := newestSnapshot(b.snapshotDir)
		donor := b.donor.Load()
		return have && donor != nil && donor.Serving() && slices.Contains(b.leftByItsLog(t.Context(), own), tracker)
	})
	if err := eb.rejoin(t.Context(), b); !errors.Is(err, errKeptOut) {
		t.Fatalf("B's ask ends as %v, want it kept from A's snapshot by the rows that only B holds", err)
	}
	if halt, stands := b.Domain(tracker).runner.Halted(time.Now()); !stands || halt.Cause != statelog.StopUndecided {
		t.Fatalf("B says %+v (%v) of why it adopts nothing, want its records named", halt, stands)
	}
	asks := func() statelog.AskedRecord {
		t.Helper()
		need, err := b.replayable(t.Context(), b.openLogs())
		if err != nil || !slices.Contains(need.passed, tracker) || len(need.kept) != 0 {
			t.Fatalf("replayable = %+v, %v, want the tracker re-anchored past B and every log decided", need, err)
		}
		return need.want.Holding[tracker]
	}
	newest := b.Domain(tracker).runner.Committed().Seq
	if got := asks(); got.Seq == 0 || got.Seq > newest || got.StoredAt.IsZero() {
		t.Fatalf("B asks for %+v, want its newest record of the tracker, up to %d", got, newest)
	}

	// EVICTING B GIVES ITS ROWS UP, and readmitting it before it adopted takes that back.
	appendEviction(t, b.Domain(tracker), "op-evict-b", d.b.Node.ID)
	if got := asks(); got != (statelog.AskedRecord{}) {
		t.Errorf("evicted, B still asks for %+v", got)
	}
	appendReadmission(t, b.Domain(tracker), "op-readmit-b", d.b.Node.ID)
	if got := asks(); got.Seq == 0 {
		t.Error("readmitted before it adopted, B gives its rows up")
	}
	appendEviction(t, b.Domain(tracker), "op-evict-b-again", d.b.Node.ID)
	if got := asks(); got != (statelog.AskedRecord{}) {
		t.Errorf("evicted again, B still asks for %+v", got)
	}
	// On every other log too, as the verb evicts: B's alarm is in no other database either.
	for _, running := range b.running() {
		if name := running.domain.Name(); name != tracker && running.domain.ClaimsIdentity() {
			w := evictedWriters[name]
			appendRecord(t, running, w.evictionSubject(d.b.Node.ID), w.eviction(t, d.b.Node.ID))
		}
	}
	eb.Stop(context.Background())
	backB.Close(context.Background())

	// WITH NO SNAPSHOT ON OFFER B empties nothing. Its event log holds a day that no
	// other node has.
	eb, backB = bootNode(t, &d.b, d.cfg)
	if got := taskState(t, eb, "t-1").title; got != last {
		t.Errorf("with nobody to adopt from, B's task reads %q, want its own %q", got, last)
	}
	day := spendFiveDaysBack(t, eb)
	eb.Stop(context.Background())
	backB.Close(context.Background())

	// WITH A'S IT TAKES A'S ROWS, and what only B can still say comes back.
	eb, _ = adoptsAtBoot(t, &d.b, d.cfg, offered)
	if got := taskState(t, eb, "t-1"); got != d.before {
		t.Errorf("evicted, B holds the task as %+v, want A's %+v", got, d.before)
	}
	waitForSpendOf(t, eb, day)
}

// AN EVICTION GIVES UP WHAT THE NODE HELD BY THEN, and nothing that it read afterwards. B is evicted and reads on, as an evicted node
// does, what node C writes. A restore takes that off the log, and A re-anchors without having heard of it. B's rows are then the
// only ones that hold it, and nobody decided that it goes: B keeps it and says what ends that, a second eviction, which does. NOR DOES
// ONE THAT A BROUGHT ALONG to a log it built again, which was made later and says nothing of where B stood.
//
// Mutations: take an eviction for a word on all that the node holds; say nothing of the second one; go by the instant of one brought
// along.
func TestAnEvictedNodeKeepsWhatItReadSince(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ rebuilt, carried bool }{
		"the log restored":                               {},
		"and built again since":                          {rebuilt: true},
		"and built again since, by A, who had evicted B": {carried: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			anEvictedNodeKeepsWhatItReadSince(t, tc.rebuilt, tc.carried)
		})
	}
}

func anEvictedNodeKeepsWhatItReadSince(t *testing.T, rebuilt, carried bool) {
	t.Helper()
	d := stageRestoredBroker(t)
	tracker := worklet.Domain{}.Name()
	loseAlarmsOfA(t, d, readUnasked()...)
	c := d.b
	c.Node.ID = "node-c"
	c.Store.Path = filepath.Join(filepath.Dir(filepath.Dir(d.b.Store.Path)), "c", "crewlet.db")
	if err := os.CopyFS(filepath.Dir(c.Store.Path), os.DirFS(filepath.Dir(d.b.Store.Path))); err != nil {
		t.Fatalf("copy node B's store as node C's: %v", err)
	}

	// B IS EVICTED on every log, as the verb evicts.
	eb, backB := bootNode(t, &d.b, d.cfg)
	waitUntil(t, 20*time.Second, "node B to admit seats", hydrated(t, eb))
	for _, running := range eb.core.Load().log.running() {
		if name := running.domain.Name(); running.domain.ClaimsIdentity() {
			w := evictedWriters[name]
			appendRecord(t, running, w.evictionSubject(d.b.Node.ID), w.eviction(t, d.b.Node.ID))
			waitApplied(t, running)
		}
	}
	eb.Stop(context.Background())
	backB.Close(context.Background())

	// WHAT B READS ON, off a broker that goes on from there and is lost.
	aloneB, aloneC := d.b, c
	copied := filepath.Join(t.TempDir(), "evicted")
	copyStoppedBroker(t, copied, d.b.Stream.StoreDir)
	restoreBroker(t, copied, &aloneB, &aloneC)
	ec, backC := bootNode(t, &aloneC, d.cfg)
	waitUntil(t, 20*time.Second, "node C to admit seats", hydrated(t, ec))
	last := ""
	for i := 0; ec.core.Load().log.Domain(tracker).runner.Committed().Seq < d.checkpoint.at.Seq+4; i++ {
		last = fmt.Sprintf("read by B alone %d", i)
		mustApply(t, ec, "an edit on C", func() (worklet.WriteResult, error) {
			return ec.native.Load().writer.UpdateTask(t.Context(), fmt.Sprintf("op-c-%d", i), "t-1", "ENG",
				worklet.NoIfMatch, worklet.TaskPatch{Title: &last}, worklet.ChangeFields, nil)
		})
	}
	ec.Stop(context.Background())
	backC.Close(context.Background())
	eb, backB = bootNode(t, &aloneB, d.cfg)
	waitApplied(t, eb.core.Load().log.Domain(tracker))
	if got := taskState(t, eb, "t-1").title; got != last {
		t.Fatalf("the premise: B, evicted, reads the task as %q, want C's %q", got, last)
	}
	eb.Stop(context.Background())
	backB.Close(context.Background())

	// A RE-ANCHORS, and offers its rows.
	ea, backA := bootNode(t, &d.a, d.cfg)
	if carried { // A evicts B as well, going by a row from before what B read alone, and brings that along to the log it builds
		reanchorWhatItIsAheadOn(t, ea)
		if res, err := ea.core.Load().gate.Evict(t.Context(), GateRequest{Node: d.b.Node.ID, Force: true,
			OpID: statelog.NewOpID(time.Now(), "by-a"), By: gateOperator}); err != nil || !res.Complete() {
			t.Fatalf("A's eviction of B = %+v, %v, want every log to hold it", res, err)
		}
		if at := lastEvictionOf(t, ea.core.Load().log.Domain(tracker), d.b.Node.ID).Stands; at == nil || at.Seq > d.checkpoint.at.Seq+3 {
			t.Fatalf("the premise: A's eviction says that B stood at %+v, want a place from before what B read alone", at)
		}
	}
	if rebuilt || carried {
		js := jetStreamOn(t, backA)
		ea.StopInstead()
		ea.Stop(context.Background())
		if err := js.DeleteStream(t.Context(), worklet.Domain{}.Stream().Name); err != nil { // the next start builds it anew
			t.Fatalf("delete the tracker's log: %v", err)
		}
		backA.Close(context.Background())
		ea, backA = bootNode(t, &d.a, d.cfg)
	}
	if did := reanchorWhatItIsAheadOn(t, ea); !slices.Contains(did, tracker) {
		t.Fatalf("A re-anchored %v, want the tracker among them", did)
	}
	ea.core.Load().log.publishPositions(t.Context())
	offered := snapshotOf(t, ea, d.a.Node.ID)
	ea.Stop(context.Background())
	backA.Close(context.Background())

	eb, backB = bootNodeWith(t, &d.b, d.cfg, offered)
	if got := taskState(t, eb, "t-1").title; got != last {
		t.Fatalf("B's task reads %q, want %q: A's snapshot replaced what B read after its eviction, and nobody decided that", got, last)
	}
	b := eb.core.Load().log
	cause, already := statelog.StopUndecided, true
	if rebuilt || carried {
		cause, already = statelog.StopUndecidedRebuilt, carried // that log alone says who is evicted, and A never heard of B's
	}
	waitUntil(t, saidWithin, "B to say what keeps it from adopting, and that it takes another eviction", func() bool {
		b.publishPositions(t.Context())
		halt, stands := b.Domain(tracker).runner.Halted(time.Now())
		return stands && halt.Cause == cause && strings.Contains(halt.Kept, worklet.Domain{}.Stream().Name) &&
			strings.Contains(halt.Besides, "evicted already") == already
	})
	held, found, err := statelog.NewestConsumed(t.Context(), b.estate().Reader(), worklet.Domain{})
	if err != nil || !found {
		t.Fatalf("read B's newest record: %v, %v", found, err)
	}
	keyed := b.Domain(tracker).runner.KeyedTo()
	view, err := eb.ReanchorStatus(t.Context(), worklet.Domain{}.Stream().Name)
	if err != nil {
		t.Fatalf("read how B's log stands: %v", err)
	}
	_, err = eb.Reanchor(t.Context(), ReanchorRequest{Stream: worklet.Domain{}.Stream().Name, Confirm: statelog.ConfirmationOf(view.CreatedAt),
		By: reanchorOperator})
	if err == nil || strings.Contains(err.Error(), "evict it once more") != already || !strings.Contains(err.Error(), "snapshot by itself") {
		t.Errorf("B's reanchor without a flag = %v, want it to say that B takes no snapshot by itself, and that it takes another eviction: %v", err, already)
	}
	stopNode(eb, backB)

	// EVICTED ONCE MORE, by an operator who knows by now what that gives up. The record says where B stands in its own log, which is
	// what B goes by.
	ea, backA = bootNode(t, &d.a, d.cfg)
	if res, err := ea.core.Load().gate.Evict(t.Context(), GateRequest{Node: d.b.Node.ID, Force: true,
		OpID: statelog.NewOpID(time.Now(), "once-more"), By: gateOperator}); err != nil || !res.Complete() {
		t.Fatalf("A's second eviction of B = %+v, %v, want every log to hold it", res, err)
	}
	if at := lastEvictionOf(t, ea.core.Load().log.Domain(tracker), d.b.Node.ID).Stands; at == nil || at.Generation != held.Generation ||
		at.Seq < held.Seq || !statelog.SameRecord(at.StreamCreatedAt, keyed) {
		t.Fatalf("the second eviction says that B stood at %+v, want its place, at or past %+v of the log created at %s", at, held, keyed)
	}
	stopNode(ea, backA)
	eb, _ = adoptsAtBoot(t, &d.b, d.cfg, offered)
	if got := taskState(t, eb, "t-1").title; got != d.before.title {
		t.Errorf("evicted once more, B reads the task as %q, want A's %q", got, d.before.title)
	}
}

// lastEvictionOf is the newest record on node's standing that running's log holds.
func lastEvictionOf(t *testing.T, running *runningLog, node string) statelog.NodeGate {
	t.Helper()
	seq, found, err := running.log.LastSeq(t.Context(), worklet.EvictionSubject(node).Wire())
	if err != nil || !found {
		t.Fatalf("find the last word on %s: %v, %v", node, found, err)
	}
	_, payload, _, held, err := running.standing().At(t.Context(), seq)
	if err != nil || !held {
		t.Fatalf("read the record at %d: %v, %v", seq, held, err)
	}
	gate, err := worklet.Domain{}.Evicts(payload)
	if err != nil {
		t.Fatalf("decode the record at %d: %v", seq, err)
	}
	return gate
}

// WHO GAVE A NODE'S ROWS UP: an eviction in force, and a reanchor that names them. A
// readmission takes an eviction back, before the reanchor or after. One these rows hold the
// readmission of counts no more, though a restored log lost that record. A reanchor names
// rows as far as its operator knew them, and one of a node since evicted decides nothing.
//
// Mutations: never read the evictions; take any standing for an eviction; read the log's
// alone; believe a record of an evicted writer; skip the generation records.
func TestWhoGivesANodesRowsUp(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	s := e.core.Load().log
	running := s.Domain(worklet.Domain{}.Name())
	from := running.runner.Committed().Generation
	stored := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
	cp := statelog.Checkpoint{At: statelog.Position{Stream: running.spec.Name, Generation: from, Seq: 900}, StoredAt: stored}
	exec := func(query string, args ...any) {
		t.Helper()
		if err := s.estate().Tx(t.Context(), func(tx *sql.Tx) error {
			_, err := tx.ExecContext(t.Context(), query, args...)
			return err
		}); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	exec(`INSERT INTO statelog_consumed (stream, position, stored_at) VALUES (?, ?, ?)`, running.spec.Name,
		cp.At.Packed(), store.EncodeTime(stored))
	reanchor := func(gen uint32, writer string, given ...statelog.GivenUp) {
		t.Helper()
		appendGeneration(t, running, gen, []uint32{from}, writer, nil, given...)
	}
	asks := func(when string, gen uint32, want bool) {
		t.Helper()
		got, _, err := s.asksFor(t.Context(), running.domain, running.log, cp, gen)
		if err != nil || (got != nil) != want || got != nil && got.Seq != cp.At.Seq {
			t.Errorf("%s, the node asks for %+v (%v), want its newest record: %v", when, got, err, want)
		}
	}
	mine := statelog.GivenUp{Node: s.nodeID, Generation: from, Seq: 900, StoredAt: stored}

	reanchor(from+1, "node-x")
	asks("with nobody having decided", from+1, true)
	appendEviction(t, running, "op-evict", s.nodeID)
	asks("evicted", from+1, false)
	appendReadmission(t, running, "op-readmit", s.nodeID)
	asks("readmitted", from+1, true)

	known := mine
	known.Seq = 899
	other := mine
	other.Node = "node-c"
	reanchor(from+2, "node-x", known, other)
	asks("known one record less far", from+2, true)
	reanchor(from+3, "node-y", other, mine)
	asks("named as far as it is", from+3, false)
	appendEviction(t, running, "op-evict-y", "node-y")
	asks("named by a node evicted since", from+3, true)

	// THE LOG CAME BACK WITH THE EVICTION AND WITHOUT THE READMISSION these rows hold.
	at := appendEviction(t, running, "op-evict-again", s.nodeID)
	asks("evicted again", from+3, false)
	_, _, evictedAt, _, err := running.log.At(t.Context(), at)
	if err != nil {
		t.Fatalf("read the eviction: %v", err)
	}
	for _, c := range []struct {
		when  string
		rowAt time.Time
		want  bool
	}{
		{"with the readmission of that eviction in its rows", evictedAt, true},
		{"with the readmission of an earlier one", evictedAt.Add(-time.Hour), false},
	} {
		exec(`DELETE FROM tracker_evictions WHERE node_id = ?`, s.nodeID)
		exec(`INSERT INTO tracker_evictions (node_id, log_stream, from_position, at, readmitted_position, readmitted_at)
			VALUES (?, ?, 1, ?, 2, ?)`, s.nodeID, running.spec.Name, store.EncodeTime(c.rowAt), store.EncodeTime(c.rowAt))
		asks(c.when, from+3, c.want)
	}
}

// ONE MORE EVICTION ENDS THE QUESTION WHATEVER THE BROKER'S CLOCK SAYS: put back on another machine, it can stamp that one earlier than
// the gate the rows hold, and the place it names still shows that it came later. A question that only time ended would be none.
//
// Mutation: take the earlier instant for the earlier gate.
func TestOneMoreEvictionCoversTheRowsOnAClockThatIsBehind(t *testing.T) {
	t.Parallel()
	for name, back := range map[string]bool{"they read an eviction": false, "they read a readmission": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, _ := aRunningNode(t)
			s := e.core.Load().log
			running := s.Domain(worklet.Domain{}.Name())
			quietHeartbeat(s)
			stats, err := running.log.Stats(t.Context())
			if err != nil {
				t.Fatalf("read the log: %v", err)
			}
			from, gate := running.runner.Committed().Generation, time.Now().Add(time.Hour).UTC()
			newest := gate.Add(time.Minute)
			cp := statelog.Checkpoint{At: statelog.Position{Stream: running.spec.Name, Generation: from, Seq: 900}, StoredAt: newest, KeyedTo: stats.CreatedAt}
			appendGeneration(t, running, from+1, []uint32{from}, "node-x", nil)
			waitUntil(t, 20*time.Second, "the applier to stop", func() bool {
				_, stopped := running.runner.Halted(time.Now())
				return stopped
			})
			holdHeartbeat(t, s) // which would put the place of the applier over the one that the register is given here
			at := func(seq uint64) int64 {
				return statelog.Position{Stream: running.spec.Name, Generation: from, Seq: seq}.Packed()
			}
			var readmitted, readmittedAt any
			if back {
				readmitted, readmittedAt = at(850), store.EncodeTime(gate.Add(time.Second))
			}
			if err = s.estate().Tx(t.Context(), func(tx *sql.Tx) error {
				_, execErr := tx.ExecContext(t.Context(), `INSERT INTO statelog_cursor (stream, generation, seq, stream_created_at, updated_at, stored_at)
					VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT (stream) DO UPDATE SET generation = excluded.generation, seq = excluded.seq,
					stream_created_at = excluded.stream_created_at, stored_at = excluded.stored_at`, running.spec.Name, from, cp.At.Seq,
					store.EncodeTime(stats.CreatedAt), store.EncodeTime(newest), store.EncodeTime(newest))
				if execErr != nil {
					return execErr
				}
				if _, execErr = tx.ExecContext(t.Context(), `INSERT INTO statelog_consumed (stream, position, stored_at) VALUES (?, ?, ?)`,
					running.spec.Name, cp.At.Packed(), store.EncodeTime(newest)); execErr != nil {
					return execErr
				}
				_, execErr = tx.ExecContext(t.Context(), `INSERT INTO tracker_evictions (node_id, log_stream, from_position, at, readmitted_position,
					readmitted_at) VALUES (?, ?, ?, ?, ?, ?)`, s.nodeID, running.spec.Name, at(800), store.EncodeTime(gate), readmitted, readmittedAt)
				return execErr
			}); err != nil {
				t.Fatalf("stage the rows: %v", err)
			}
			if err = e.backends.Fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: s.nodeID, Domains: map[string]coord.DomainPosition{
				running.domain.Name(): {StreamCreatedAt: stats.CreatedAt, Generation: from, Seq: cp.At.Seq, CheckpointStoredAt: newest}}}); err != nil {
				t.Fatalf("publish the node's place: %v", err)
			}
			asks := func(when string, want bool) {
				t.Helper()
				got, since, asksErr := s.asksFor(t.Context(), running.domain, running.log, cp, from+1)
				if asksErr != nil || (got != nil) != want || since { // the peer that re-anchored carried no eviction on
					t.Errorf("%s, the node asks for %+v, evicted already: %v (%v), want it to ask: %v, and not to be evicted", when, got, since, asksErr, want)
				}
			}
			asks("before", true)
			appendEvictionOf(t, s, running, "op-once-more", s.nodeID)
			asks("evicted once more", false)
		})
	}
}

// WHAT THE REANCHOR SAYS THIS NODE DOES BY ITSELF IS WHAT THE JOIN DOES, over the one store and log that both read: nobody decided,
// a reanchor named its rows, whoever made that is evicted since, while it ran or for good, and the node is evicted itself.
//
// Mutations: judge the reanchor's writer by its row's eviction alone, on either side; leave this node's own eviction out on either.
func TestTheReanchorSaysWhatTheJoinWillDo(t *testing.T) {
	t.Parallel()
	const byY, evicted = "node-y", "evicted"
	for name, tc := range map[string]struct {
		named, evictsY, ran, evicted bool
		want                         string // who decided, "" for nobody
	}{
		"nobody decided":                        {},
		"a reanchor named its rows":             {named: true, want: byY},
		"and its node was evicted while it ran": {named: true, evictsY: true, ran: true, want: byY},
		"and its node is gone":                  {named: true, evictsY: true},
		"this node is evicted":                  {evicted: true, want: evicted},
		"it is evicted, and so is who named it": {named: true, evictsY: true, evicted: true, want: evicted},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, _ := aRunningNode(t)
			s := e.core.Load().log
			running := s.Domain(worklet.Domain{}.Name())
			quietHeartbeat(s)
			from := running.runner.Committed().Generation
			stored := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
			mine := statelog.GivenUp{Node: s.nodeID, Generation: from, Seq: 900, StoredAt: stored}
			var given []statelog.GivenUp
			if tc.named {
				given = append(given, mine)
			}
			// Before the rows are said to end off the log, so that the applier has stopped at it by then.
			appendGeneration(t, running, from+1, []uint32{from}, byY, nil, given...)
			waitUntil(t, 20*time.Second, "the applier to stop at the later generation", func() bool {
				_, stopped := running.runner.Halted(time.Now())
				return stopped
			})
			if tc.evictsY {
				appendEviction(t, running, "op-evict-y", byY)
			}
			stats, err := running.log.Stats(t.Context())
			if err != nil {
				t.Fatalf("read the log's end: %v", err)
			}
			if tc.ran { // its row goes on past the eviction, which names no place
				if err = e.backends.Fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: byY, Domains: map[string]coord.DomainPosition{
					running.domain.Name(): {StreamCreatedAt: stats.CreatedAt, Generation: from + 1, Seq: stats.LastSeq, CheckpointStoredAt: stored},
				}}); err != nil {
					t.Fatalf("write %s's row: %v", byY, err)
				}
			}
			if tc.evicted {
				appendEviction(t, running, "op-evict", s.nodeID)
			}
			cp := statelog.Checkpoint{At: statelog.Position{Stream: running.spec.Name, Generation: from, Seq: 900}, StoredAt: stored}
			if err := s.estate().Tx(t.Context(), func(tx *sql.Tx) error {
				if _, err := tx.ExecContext(t.Context(), `INSERT INTO statelog_cursor (stream, generation, seq, stream_created_at, updated_at, stored_at)
					VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT (stream) DO UPDATE SET generation = excluded.generation, seq = excluded.seq,
					stream_created_at = excluded.stream_created_at, stored_at = excluded.stored_at`, running.spec.Name, cp.At.Generation, cp.At.Seq,
					store.EncodeTime(stats.CreatedAt), store.EncodeTime(stored), store.EncodeTime(stored)); err != nil {
					return err
				}
				_, err := tx.ExecContext(t.Context(), `INSERT INTO statelog_consumed (stream, position, stored_at) VALUES (?, ?, ?)`,
					running.spec.Name, cp.At.Packed(), store.EncodeTime(stored))
				return err
			}); err != nil {
				t.Fatalf("have the rows end off the log: %v", err)
			}

			asked, _, err := s.asksFor(t.Context(), running.domain, running.log, cp, from+1)
			if err != nil {
				t.Fatalf("ask as the join does: %v", err)
			}
			in, err := e.reanchorInputs(t.Context(), running)
			if err != nil {
				t.Fatalf("read what a reanchor needs: %v", err)
			}
			if in.OwnTail == nil {
				t.Fatal("the premise: the reanchor sees no record of this node's own that the log lacks")
			}
			said := strings.Join(in.TailGivenUp.By, " ")
			if in.TailGivenUp.Evicted {
				said = evicted
			}
			if adopts := asked == nil; adopts != (tc.want != "") || said != tc.want {
				t.Errorf("the join adopts by itself: %v, and the reanchor says that was decided by %q, want %q", adopts, said, tc.want)
			}
		})
	}
}

// THE LOG SAYS WHO DECIDED, where it still holds all the rows do. A reanchor whose rows went
// through a node's generation decided about every record below its own, so nobody has to be
// asked. It says nothing where its rows did not, though they stood at one of that number
// another opener began, or where it doesn't say. Nor where the node's rows go on past it,
// where the log lost their checkpoint's record, or where they consumed nothing of their
// generation but what its opener kept.
//
// Mutations: believe a record that went elsewhere, or says nothing; believe one below the
// checkpoint; leave the checkpoint's record, or the generation's opener, out.
func TestTheLogDecidesTheRowsItStillHolds(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	s := e.core.Load().log
	running := s.Domain(worklet.Domain{}.Name())
	from := running.runner.Committed().Generation
	on := func(gen uint32, op, node string) statelog.Checkpoint {
		t.Helper()
		seq := appendEviction(t, running, op, node)
		_, _, stored, _, err := running.log.At(t.Context(), seq)
		if err != nil {
			t.Fatalf("read the record at %d: %v", seq, err)
		}
		return statelog.Checkpoint{At: statelog.Position{Stream: running.spec.Name, Generation: gen, Seq: seq}, StoredAt: stored}
	}
	asks := func(when string, cp statelog.Checkpoint, newest statelog.Position, gen uint32, want bool) {
		t.Helper()
		if err := s.estate().Tx(t.Context(), func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(t.Context(), `DELETE FROM statelog_consumed WHERE stream = ?`, running.spec.Name); err != nil {
				return err
			}
			_, err := tx.ExecContext(t.Context(), `INSERT INTO statelog_consumed (stream, position, stored_at) VALUES (?, ?, ?)`,
				running.spec.Name, newest.Packed(), store.EncodeTime(cp.StoredAt))
			return err
		}); err != nil {
			t.Fatalf("%s: name the newest record: %v", when, err)
		}
		got, _, err := s.asksFor(t.Context(), running.domain, running.log, cp, gen)
		if err != nil || (got != nil) != want || got != nil && got.Seq != newest.Seq {
			t.Errorf("%s, the node asks for %+v (%v), want its newest record: %v", when, got, err, want)
		}
	}
	unsaid := func(payload []byte) []byte {
		said := fmt.Sprintf(`,"from":[%d]`, from)
		if !strings.Contains(string(payload), said) {
			t.Fatalf("the record says no %s: %s", said, payload)
		}
		return []byte(strings.Replace(string(payload), said, "", 1))
	}

	cp := on(from, "op-evict-z", "node-z")
	asks("with no reanchor above", cp, cp.At, from+1, true)
	appendGeneration(t, running, from+1, []uint32{from}, "node-x", unsaid)
	asks("under one that doesn't say which it went through", cp, cp.At, from+1, true)
	appendGeneration(t, running, from+2, []uint32{from + 1}, "node-x", nil)
	asks("under one that went through another generation alone", cp, cp.At, from+2, true)
	appendGeneration(t, running, from+3, []uint32{from, from + 2}, "node-y", nil)
	asks("under one that went through its own, and further", cp, cp.At, from+3, false)

	lost := cp
	lost.StoredAt = cp.StoredAt.Add(-time.Minute)
	asks("with another record where its checkpoint stands", lost, cp.At, from+3, true)

	on(from, "op-evict-y", "node-y")
	asks("under one of a node evicted since", cp, cp.At, from+3, true)
	appendGeneration(t, running, from+4, []uint32{from}, "node-x", nil)
	asks("under one more", cp, cp.At, from+4, false)
	past := on(from, "op-evict-w", "node-w")
	asks("with rows that go on past every reanchor", past, past.At, from+4, true)

	// AT A GENERATION SOMEBODY OPENED, its opener's record stands between what it kept, which
	// is on no log, and what it consumed since.
	since := on(from+4, "op-evict-v", "node-v")
	// A REANCHOR FROM ROWS THAT STOOD AT THAT NUMBER, which another opener of it began.
	appendGeneration(t, running, from+5, []uint32{from}, "node-x", nil)
	asks("under one whose own rows came through another opener of it", since, since.At, from+5, true)
	appendGeneration(t, running, from+6, []uint32{from, from + 4}, "node-x", nil)
	asks("with its newest record above its generation's own", since, since.At, from+6, false)
	kept := since.At
	kept.Seq = cp.At.Seq
	asks("with its newest record below its generation's own", since, kept, from+6, true)
	kept.Generation, kept.Seq = from, since.At.Seq
	asks("with nothing consumed since its generation's own", since, kept, from+6, true)
}

// appendGeneration appends to running's log the record that opens gen from rows that went
// through the generations given, as writer's reanchor does, changed by edit where there is one.
func appendGeneration(t *testing.T, running *runningLog, gen uint32, through []uint32, writer string, edit func([]byte) []byte,
	given ...statelog.GivenUp) {
	t.Helper()
	stats, err := running.log.Stats(t.Context())
	if err != nil {
		t.Fatalf("read %s: %v", running.spec.Name, err)
	}
	record, _, err := worklet.GenerationRecord{}.GenerationRecord(statelog.GenerationFacts{
		Generation: gen, Case: statelog.ReanchorRestored, By: "ops-1", Writer: writer, At: time.Now().UTC(), GivenUp: given,
		Inputs: statelog.ReanchorInputs{Stream: running.spec.Name, StreamCreatedAt: stats.CreatedAt,
			KeyedTo: stats.CreatedAt, Generation: slices.Max(through), Through: through},
	})
	if err != nil {
		t.Fatalf("encode generation %d's record: %v", gen, err)
	}
	if edit != nil {
		record.Payload = edit(record.Payload)
	}
	zero := uint64(0)
	if _, _, err := running.log.Append(t.Context(), running.spec.SubjectPrefix+"."+record.Subject.String(),
		record.OpID, &zero, running.signer.Seal(record.Payload)); err != nil {
		t.Fatalf("append generation %d's record: %v", gen, err)
	}
}

// reanchorWhatItIsAheadOn re-anchors on e every log that refuses its rows, giving up
// what was written on one since the restore, and answers which.
func reanchorWhatItIsAheadOn(t *testing.T, e *Engine) []string {
	t.Helper()
	return reanchorsWhatItIsAheadOn(t, e, false)
}

// reanchorsWhatItIsAheadOn is [reanchorWhatItIsAheadOn], over the force flag where forced.
func reanchorsWhatItIsAheadOn(t *testing.T, e *Engine, forced bool) []string {
	t.Helper()
	var reanchored []string
	for _, running := range e.core.Load().log.running() {
		name := running.domain.Name()
		if err := running.runner.StreamIdentity(); err == nil {
			continue
		}
		view, err := e.ReanchorStatus(t.Context(), running.spec.Name)
		if err != nil {
			t.Fatalf("ReanchorStatus of %s: %v", name, err)
		}
		plan, err := e.Reanchor(t.Context(), ReanchorRequest{
			Stream: running.spec.Name, Confirm: statelog.ConfirmationOf(view.CreatedAt), By: reanchorOperator,
			Discard: true, Force: forced,
		})
		if err != nil {
			t.Fatalf("Reanchor of %s: %v", name, err)
		}
		reanchored = append(reanchored, name)
		waitUntil(t, 10*time.Second, name+"'s applier to resume", func() bool {
			at := running.runner.Committed()
			return running.runner.StreamIdentity() == nil && at.Generation == plan.Generation && at.Seq >= plan.Cursor
		})
	}
	return reanchored
}

// snapshotOf takes a snapshot of e's rows as node, and answers what puts it on offer
// to a node that boots ([bootNodeWith]).
func snapshotOf(t *testing.T, e *Engine, node string) func(*Backends) {
	t.Helper()
	dir, s := filepath.Join(t.TempDir(), "snapshots"), e.core.Load().log
	snapper, err := statelog.NewSnapshotter(statelog.SnapshotDeps{
		Domains: slices.Collect(maps.Values(s.registered())), File: s.estate(), Dir: dir, NodeID: node, EngineVersion: "v0.0.0-test",
		Recipients: func(context.Context) (int, error) { return 1, nil }, Interval: 24 * time.Hour,
	})
	if err != nil {
		t.Fatalf("NewSnapshotter: %v", err)
	}
	// THE GATE PRODUCTION USES, which reads every log's health and published floor.
	var manifest statelog.Manifest
	defer func() {
		if t.Failed() {
			t.Logf("%s's snapshot: %v", node, err)
		}
	}()
	waitUntil(t, 20*time.Second, node+" to take a snapshot", func() bool {
		manifest, err = snapper.Take(t.Context())
		return err == nil
	})
	// ITS ROWS ANSWER FOR IT, off a copy of the artefact once the node is stopped.
	domains, file := s.registered(), filepath.Join(t.TempDir(), "rows.db")
	if err := copyFile(file, filepath.Join(dir, manifest.Artifact)); err != nil {
		t.Fatalf("copy the artefact: %v", err)
	}
	rows, err := store.OpenEstate(t.Context(), store.EstateReplicated, file, store.Options{})
	if err != nil {
		t.Fatalf("open the artefact's rows: %v", err)
	}
	t.Cleanup(func() { _ = rows.Close() })
	return func(back *Backends) {
		q := back.Queue.(*jetstream.Queue)
		claimPresences(t, back.Coord, map[string][]string{node: {"data"}})
		serveDonor(t, nil, q.Conn(), statelog.DonorDeps{
			NodeID: node,
			Dial:   func(context.Context) (*nats.Conn, error) { return q.DialOwned() },
			Newest: func() (statelog.Manifest, bool) { return manifest, true },
			Path:   func(m statelog.Manifest) string { return filepath.Join(dir, m.Artifact) },
			Holds: func(ctx context.Context, asked map[string]statelog.AskedRecord) (map[string]bool, error) {
				return statelog.HoldsConsumed(ctx, rows, domains, asked)
			},
		})
	}
}

// pastTheUsageLog puts e's usage checkpoint past the log's end, as days it published
// after the copy leave it, and waits for the node to find it so.
func pastTheUsageLog(t *testing.T, e *Engine) {
	t.Helper()
	usageCheckpoint(t, e, 1_000)
	s := e.core.Load().log
	waitUntil(t, 10*time.Second, "the node to find its usage rows past the log", func() bool {
		s.publishPositions(t.Context())
		return errors.Is(s.Domain(usage.Domain{}.Name()).runner.StreamIdentity(), statelog.ErrAheadOfLog)
	})
}

// usageCheckpoint puts e's usage checkpoint past records beyond the log's end, or,
// at 0, where a node that applied the whole log stands.
func usageCheckpoint(t *testing.T, e *Engine, past uint64) {
	t.Helper()
	s := e.core.Load().log
	running := s.Domain(usage.Domain{}.Name())
	stats, err := running.log.Stats(t.Context())
	if err != nil {
		t.Fatalf("read the usage log: %v", err)
	}
	s.haltApplier(running.domain.Name())
	if err := e.backends.Store.Replicated().Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `
			INSERT INTO statelog_cursor (stream, generation, seq, stream_created_at, updated_at, applied_fields)
			VALUES (?, 0, ?, ?, ?, '[]')
			ON CONFLICT (stream) DO UPDATE SET seq = excluded.seq`,
			running.spec.Name, int64(stats.LastSeq+past),
			store.EncodeTime(stats.CreatedAt), store.EncodeTime(time.Now().UTC()))
		return err
	}); err != nil {
		t.Fatalf("move the usage checkpoint: %v", err)
	}
	s.resumeApplier(t.Context(), running.domain.Name())
}

// trimPublishes ticks e's trim until node has published the usage floor at generation
// 1. A tick publishes nothing for two reasons, each named in the log: another node
// still holds the duty, or it declines, while a log whose evictions it counts is out
// of service, as one still reads right after its reanchor. A silent tick with neither
// is a failure.
func trimPublishes(t *testing.T, e *Engine, back *Backends, node string) {
	t.Helper()
	r := e.retention.Load()
	waitUntil(t, 20*time.Second, node+"'s trim to publish its usage floor at generation 1", func() bool {
		if mine, err := r.claim(t.Context()); err != nil || !mine {
			t.Logf("%s's trim does not hold the duty: another node does (%v)", node, err)
			return false
		}
		r.tick(t.Context())
		floor, _, err := back.Fleet.Floor(t.Context(), usage.Domain{}.Name())
		if err == nil && floor.Generation == 1 && floor.By == node {
			return true
		}
		r.declines.mu.Lock()
		declined := r.declines.out.key
		r.declines.mu.Unlock()
		if declined == "" {
			t.Fatalf("%s's trim holds the duty, declined nothing and left the usage floor at %+v (%v)",
				node, floor, err)
		}
		t.Logf("%s's trim declined over %s", node, declined)
		return false
	})
}

// A NODE ADOPTS WHICHEVER OF THE TWO RE-ANCHORED ITS USAGE DAYS.
//
// After a restore each data node re-anchors its own copy of them where its rows are
// past the log, so donor and joiner stand at two generations of one stream. Asking
// at its OWN generation, a node refused every snapshot from the other side of that
// reanchor for good, whichever side it was on. And once a trim on the newer side has
// published its floor, a node on the older one still serves, donates and trims.
func TestANodeAdoptsWhicheverOfTheTwoReanchoredItsUsageDays(t *testing.T) {
	t.Parallel()
	days, tracker := usage.Domain{}.Name(), worklet.Domain{}.Name()
	for name, donorDid := range map[string]bool{"the donor did": true, "the node itself did": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := stageRestoredBroker(t)
			if !donorDid {
				eb, backB := bootNode(t, &d.b, d.cfg)
				quietHeartbeat(eb.core.Load().log)
				pastTheUsageLog(t, eb)
				if did := reanchorWhatItIsAheadOn(t, eb); !slices.Equal(did, []string{days}) {
					t.Fatalf("B re-anchored %v, want its usage days alone", did)
				}
				trimPublishes(t, eb, backB, d.b.Node.ID)
				eb.Stop(context.Background())
				backB.Close(context.Background())
			}

			ea, backA := bootNode(t, &d.a, d.cfg)
			a := ea.core.Load().log
			quietHeartbeat(a)
			if donorDid {
				pastTheUsageLog(t, ea)
			} else {
				usageCheckpoint(t, ea, 0)
			}
			did := reanchorWhatItIsAheadOn(t, ea)
			if slices.Contains(did, days) != donorDid || !slices.Contains(did, tracker) {
				t.Fatalf("A re-anchored %v, want the tracker, and the usage days: %v", did, donorDid)
			}
			live := a.Domain(tracker).runner.StreamCreatedAt()
			created := map[string]time.Time{tracker: live, days: a.Domain(days).runner.StreamCreatedAt()}
			// A IS PAST B ON THE TRACKER, which claims identity; never by its usage days.
			for log, past := range map[string]bool{tracker: true, days: false} {
				row := coord.NodePositions{NodeID: d.b.Node.ID, Domains: map[string]coord.DomainPosition{
					log: {StreamCreatedAt: a.Domain(log).runner.KeyedTo()}}}
				if got := a.aheadOf([]coord.NodePositions{row}, d.b.Node.ID, created); got != past {
					t.Errorf("A reads as past B's rows of %s: %v, want %v", log, got, past)
				}
			}
			// WHATEVER NUMBER B HAD OF A STREAM THAT WAS DELETED, and by none past a B on
			// this one that is further. Mutations: compare the numbers alone; take a damaged row's 0 for B's.
			for on, past := range map[time.Time]bool{live.Add(-time.Hour): true, live: false} {
				row := coord.NodePositions{NodeID: d.b.Node.ID, Domains: map[string]coord.DomainPosition{
					tracker: {Generation: 9, StreamCreatedAt: on}}}
				if got := a.aheadOf([]coord.NodePositions{row}, d.b.Node.ID, created); got != past {
					t.Errorf("A reads as past B at 9 of the stream created %s: %v, want %v", on, got, past)
				}
				row.Domains[tracker] = coord.DomainPosition{Unplaced: true, Stood: coord.StoodIn{StreamCreatedAt: on, Generation: 9, Seq: 1, StoredAt: on}}
				if got := a.aheadOf([]coord.NodePositions{row}, d.b.Node.ID, created); got != past {
					t.Errorf("A reads as past B, whose database can't say where its rows are and which stood there: %v, want %v", got, past)
				}
			}
			a.publishPositions(t.Context())
			offered := snapshotOf(t, ea, d.a.Node.ID)
			// A TRIM ON EITHER SIDE keeps the floor both read, at the newer generation.
			trimPublishes(t, ea, backA, d.a.Node.ID)
			ea.Stop(context.Background())
			backA.Close(context.Background())

			eb, backB := adoptsAtBoot(t, &d.b, d.cfg, offered)
			b := eb.core.Load().log
			want := map[string]uint32{tracker: 1, days: 0}
			if donorDid {
				want[days] = 1
			}
			for log, generation := range want {
				if at := b.Domain(log).runner.Committed(); at.Generation != generation {
					t.Errorf("B's %s stands at %s, want A's generation %d (A re-anchored %v)", log, at, generation, did)
				}
			}
			if got := taskState(t, eb, "t-1"); got != d.before {
				t.Errorf("B holds the task as %+v, want A's %+v", got, d.before)
			}

			// THE ADOPTED COPY OWES EVERY DAY, and a restart leaves it that copy.
			adopted := copyAnswered(t, eb)
			if adopted == "" {
				t.Error("B's usage publisher answered for a file nothing has named, not the adopted one")
			}
			eb.Stop(context.Background())
			backB.Close(context.Background())
			eb, _ = bootNode(t, &d.b, d.cfg)
			if again := copyAnswered(t, eb); again != adopted {
				t.Errorf("a restart took B from the copy %q to %q, want the same: "+
					"every start would publish every day", adopted, again)
			}
		})
	}
}

// A NODE WHOSE REPLICATED DATABASE WAS MOVED ASIDE OWES EVERY USAGE DAY.
//
// It replays the log, and one that came back from a copy lacks the days this node
// published after the copy, which its event log still holds. The migrations name
// every file they make alike, so unless the engine names each one the new file reads
// as the old, whose days were all answered for. A restart opens a named file.
//
// Mutation: open the estate without naming it.
func TestADatabaseMovedAsideOwesEveryUsageDay(t *testing.T) {
	t.Parallel()
	b := testBootstrap(t)
	base := brokertest.TempDir(t)
	b.Store.Path = filepath.Join(base, "node", "crewlet.db")
	brokertest.StoreIn(&b.Stream, filepath.Join(base, "stream"))
	SeedStore(t, &b)
	cfg, err := config.ParseCompany([]byte(nativeCleanupCompany))
	if err != nil {
		t.Fatalf("parse the company: %v", err)
	}
	stop := func(e *Engine, back *Backends) {
		e.Stop(context.Background())
		back.Close(context.Background())
	}
	e, back := bootNode(t, &b, cfg)
	first := copyAnswered(t, e)
	stop(e, back)
	copied := filepath.Join(base, "copy")
	copyStoppedBroker(t, copied, b.Stream.StoreDir)

	// A DAY FIVE DAYS BACK that the restored log lacks.
	e, back = bootNode(t, &b, cfg)
	day := spendFiveDaysBack(t, e)
	if again := copyAnswered(t, e); again != first {
		t.Fatalf("a restart took the file from %q to %q, want its name kept: every start would publish every day",
			first, again)
	}
	stop(e, back)

	restoreBroker(t, copied, &b)
	losesItsRows(t, &b)
	e, _ = bootNode(t, &b, cfg)
	if anew := copyAnswered(t, e); anew == "" || anew == first {
		t.Errorf("the new file is named %q and the old one was %q, want a name of its own", anew, first)
	}
	waitForSpendOf(t, e, day)
}

// spendFiveDaysBack puts a turn's tokens five days back into e's own event log, on a day
// no ordinary tick of the usage publisher sends, and answers that day.
func spendFiveDaysBack(t *testing.T, e *Engine) string {
	t.Helper()
	at := time.Now().UTC().Add(-5 * 24 * time.Hour)
	day := period.At(period.Day, at, e.Zone()).Label
	payload, err := json.Marshal(map[string]any{
		"agent_id": "seat-1", "turn_id": "turn-1", "phase": "execute", "model": "m-1", "provider_key": "primary",
		"input_tokens": 321, "output_tokens": 12, "total_tokens": 333,
		"spend_days": []any{map[string]any{"day": day, "input_tokens": 321, "output_tokens": 12, "total_tokens": 333}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.backends.Store.Events().Append(t.Context(), store.EventRecord{
		ID: "phase-1", Type: "agent_phase_completed", Category: "agent", Time: at,
		Tags: map[string]string{"agent_id": "seat-1", "turn_id": "turn-1"}, Payload: payload,
	}); err != nil {
		t.Fatalf("append a phase: %v", err)
	}
	return day
}

// waitForSpendOf waits until e's rows hold what [spendFiveDaysBack] spent on day.
func waitForSpendOf(t *testing.T, e *Engine, day string) {
	t.Helper()
	waitUntil(t, 30*time.Second, "the day five days back to be published again", func() bool {
		rows, err := usage.Spend(t.Context(), e.backends.Store.Replicated(), usage.SpendQuery{From: day, To: day})
		return err == nil && len(rows) == 1 && rows[0].Input == 321
	})
}

// copyAnswered waits until e's usage publisher has published every day for the copy
// of the replicated estate e holds, and answers that copy's name.
func copyAnswered(t *testing.T, e *Engine) string {
	t.Helper()
	s, db := e.core.Load().log, e.backends.Store
	var instance string
	if err := db.Replicated().Read(t.Context(), func(tx *sql.Tx) (err error) {
		instance, err = statelog.EstateInstance(t.Context(), tx)
		return err
	}); err != nil {
		t.Fatalf("read which copy the node holds: %v", err)
	}
	waitUntil(t, 30*time.Second, "the usage publisher to answer for the node's copy", func() bool {
		s.publishPositions(t.Context())
		if p := s.usagePublisher.Load(); p != nil {
			p.Nudge()
		}
		answered, ok, err := db.UsageRepublished(t.Context())
		return err == nil && ok && answered.EstateInstance == instance
	})
	return instance
}

// ONE BUDGET HOLDS EVERY LOG'S ANSWER, for a boot waits for them all and what one log is
// asked grows with its generations. A log that answers none of it is an error, never "its
// rows lost nothing", and every such log is named.
//
// Mutations: give each question its own time; drop the budget; name the first alone.
func TestTheLogsAnswerWhatTheRowsHoldInsideOneBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		domains, began := registeredDomains(), time.Now()
		answered := make([]bool, len(domains))
		_, err := askEveryLog(t.Context(), domains, func(ctx context.Context, i int, _ statelog.Domain) (bool, error) {
			if i != 1 && i != 3 {
				answered[i] = true
				return false, nil
			}
			for range 3 {
				select {
				case <-ctx.Done():
					return false, ctx.Err()
				case <-time.After(statelog.WeighBudget - time.Second):
				}
			}
			return false, nil
		})
		if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), domains[1].Name()+": ") ||
			!strings.Contains(err.Error(), domains[3].Name()+": ") {
			t.Errorf("logs that never finished answering said %v, want both names and the deadline", err)
		}
		if took := time.Since(began); took != statelog.WeighBudget {
			t.Errorf("the logs were asked for %s, want %s for all of them", took, statelog.WeighBudget)
		}
		for i, ok := range answered {
			if !ok && i != 1 && i != 3 {
				t.Errorf("%s was not asked", domains[i].Name())
			}
		}
	})
}

// ONE LOG THAT SETTLES IT NEEDS NO OTHER. The node stays out over what that one lost, so a
// log still silent once they are called late is waited for no longer, and refuses nothing.
// Until then the others may add theirs, which the operator reads. One that gave no answer,
// cut off or failed at once, is handed back by name, for that list may lack what it lost.
//
// Mutations: wait for every log; cut the others off at once; refuse over the silent one;
// hand back the late one alone, or none.
func TestALogThatLostTheRowsEndsTheWaitForASilentOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		domains, began := registeredDomains(), time.Now()
		answered := make([]bool, len(domains))
		unanswered, err := askEveryLog(t.Context(), domains, func(ctx context.Context, i int, _ statelog.Domain) (bool, error) {
			switch i {
			case 0:
				return true, nil
			case 1:
				<-ctx.Done()
				return false, ctx.Err()
			case 2:
				select {
				case <-ctx.Done():
					return false, ctx.Err()
				case <-time.After(logLateAfter - time.Second):
				}
			case 3:
				return false, errors.New("the broker refused the read")
			}
			answered[i] = true
			return false, nil
		})
		if err != nil {
			t.Errorf("with one log's word that settles it the logs said %v, want nothing refused", err)
		}
		if got, want := namesOf(unanswered), namesOf([]statelog.Domain{domains[1], domains[3]}); !slices.Equal(got, want) {
			t.Errorf("the logs handed back as unanswered are %v, want %v", got, want)
		}
		if took := time.Since(began); took != logLateAfter {
			t.Errorf("the logs were waited for %s, want %s", took, logLateAfter)
		}
		if !answered[2] {
			t.Error("a log that answers before they are called late was cut off")
		}
	})
}
