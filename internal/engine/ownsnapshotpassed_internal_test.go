package engine

import (
	"bytes"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/usage"
	"github.com/crewlet/crewlet/internal/worklet"
)

// passedWhileAlone stages a node, n.aged, that runs alone beside the row of one that stopped for good and stands in a later
// generation of the tracker's log than that log itself: "node-x" re-anchored it, the broker was restored to a copy from before
// that, n.aged took a snapshot of its own on it and wrote after to the identity log, and node-x ran there once more. early is
// n.aged's databases from ahead of that snapshot.
func passedWhileAlone(t *testing.T, after string) (n *lostRead, early string) {
	t.Helper()
	n = beforeACopy(t)
	n.node.Node.ID = "node-x"
	n.readsOn(t)
	n.brokerBack(t)
	stream := worklet.Domain{}.Stream().Name
	x, back := bootNode(t, &n.node, n.cfg)
	quietHeartbeat(x.core.Load().log)
	x.core.Load().log.publishPositions(t.Context())
	view, err := x.ReanchorStatus(t.Context(), stream)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := x.Reanchor(t.Context(), ReanchorRequest{Stream: stream, By: reanchorOperator, Discard: true, Force: true,
		Confirm: statelog.ConfirmationOf(view.CreatedAt)})
	if err != nil || plan.Generation != 1 {
		t.Fatalf("the premise: node-x re-anchors as %+v (%v), want generation 1", plan, err)
	}
	stopNode(x, back)
	n.brokerBack(t)
	n.aged.Stream, early = n.node.Stream, filepath.Join(t.TempDir(), "early")
	if err = os.CopyFS(early, os.DirFS(filepath.Dir(n.aged.Store.Path))); err != nil {
		t.Fatal(err)
	}
	n.takesItsOwn(t)
	runsWriting(t, &n.aged, n.cfg, after)
	runsWriting(t, &n.node, n.cfg)
	return n, early
}

// agedTwin is n.aged on databases and a broker of its own, copied from what n has of both.
func (n *lostRead) agedTwin(t *testing.T) *lostRead {
	t.Helper()
	out := *n
	out.aged.Store.Path = filepath.Join(t.TempDir(), "aged", filepath.Base(n.aged.Store.Path))
	if err := os.CopyFS(filepath.Dir(out.aged.Store.Path), os.DirFS(filepath.Dir(n.aged.Store.Path))); err != nil {
		t.Fatal(err)
	}
	restoreBroker(t, n.aged.Stream.StoreDir, &out.aged)
	return &out
}

// takesItsOwn is n.aged taking a snapshot of its own, each log read twice before it.
func (n *lostRead) takesItsOwn(t *testing.T) {
	t.Helper()
	first := n.aged // ITS OWN SNAPSHOT LOOP keeps to another directory, as in [lostRead.readsOn].
	first.Store.SnapshotDir = filepath.Join(t.TempDir(), "elsewhere-aged")
	e, back := bootNode(t, &first, n.cfg)
	waitUntil(t, 60*time.Second, "the node to admit seats", hydrated(t, e))
	s := e.core.Load().log
	for range 2 {
		for _, running := range s.running() {
			endsInABarrier(t, running)
		}
	}
	s.publishPositions(t.Context())
	snap := donatesTo(t, s, n.aged.Store.SnapshotDirFor())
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
	stopNode(e, back)
}

// runsWriting is node running on its broker, with the identity log written to by each of ops and then read, and stopping.
func runsWriting(t *testing.T, node *config.Bootstrap, cfg *config.Company, ops ...string) {
	t.Helper()
	quiet := *node // ITS OWN SNAPSHOT LOOP keeps to another directory, as in [lostRead.readsOn].
	quiet.Store.SnapshotDir = filepath.Join(t.TempDir(), "elsewhere-writing")
	e, back := bootNode(t, &quiet, cfg)
	quietHeartbeat(e.core.Load().log)
	for _, op := range ops {
		writesIdentity(t, e, op)
	}
	if len(ops) > 0 {
		endsInABarrier(t, e.core.Load().log.Domain(iamdomain.Domain{}.Name()))
	}
	e.core.Load().log.publishPositions(t.Context())
	stopNode(e, back)
}

// hasRowsOf puts the replicated database of that copy back in the place of n.aged's own, as a person does from a backup.
func (n *lostRead) hasRowsOf(t *testing.T, copied string) {
	t.Helper()
	rows := store.ReplicatedPath(n.aged.Store.Path, n.aged.Store.ReplicatedPath)
	n.removes(t, rows)
	kept, err := filepath.Glob(filepath.Join(copied, filepath.Base(rows)) + "*")
	if err != nil || len(kept) == 0 {
		t.Fatalf("the copy holds no rows: %v (%v)", kept, err)
	}
	for _, file := range kept {
		if err = copyFile(filepath.Join(filepath.Dir(rows), filepath.Base(file)), file); err != nil {
			t.Fatal(err)
		}
	}
}

// cutsTo trims domain's log to what begins at seq.
func cutsTo(t *testing.T, b *Backends, domain statelog.Domain, seq uint64) {
	t.Helper()
	stream, err := jetStreamOn(t, b).Stream(t.Context(), domain.Stream().Name)
	if err == nil {
		err = stream.Purge(t.Context(), natsjs.WithPurgeSequence(seq))
	}
	if err != nil {
		t.Fatal(err)
	}
}

// losesTheRecordAt takes the record at seq out of domain's log, with every other one of its subject.
func losesTheRecordAt(t *testing.T, b *Backends, domain statelog.Domain, seq uint64) {
	t.Helper()
	stream, err := jetStreamOn(t, b).Stream(t.Context(), domain.Stream().Name)
	if err != nil {
		t.Fatal(err)
	}
	lost, err := stream.GetMsg(t.Context(), seq)
	if err == nil {
		err = stream.Purge(t.Context(), natsjs.WithPurgeSubject(lost.Subject))
	}
	if err != nil {
		t.Fatal(err)
	}
}

// asksOnBeats is e's heartbeat running until it asked for a snapshot asks more times, each beat free to whatever pause the last
// ask left, and each ask's end.
func asksOnBeats(t *testing.T, e *Engine, logs *stopLineBuffer, asks int) {
	t.Helper()
	if err := e.runsAlone(t.Context(), e.id); err != nil {
		t.Fatalf("the premise: the node runs alone: %v", err)
	}
	s := e.core.Load().log
	ended := func() bool {
		s.rejoinMu.Lock()
		defer s.rejoinMu.Unlock()
		return !s.rejoining
	}
	want := len(saidOf(t, logs, "statelog_rejoin_started")) + asks
	waitUntil(t, 100*time.Second, "the node to ask for a snapshot again and again", func() bool {
		s.rejoinMu.Lock()
		s.rejoinAfter = time.Time{}
		s.rejoinMu.Unlock()
		s.publishPositions(t.Context())
		waitUntil(t, 60*time.Second, "a join under way to end", ended)
		return len(saidOf(t, logs, "statelog_rejoin_started")) >= want
	})
}

// saidOf is each line of logs that says msg.
func saidOf(t *testing.T, logs *stopLineBuffer, msg string) (out []map[string]any) {
	t.Helper()
	for _, line := range logs.records(t) {
		if line["msg"] == msg {
			out = append(out, line)
		}
	}
	return out
}

// staysFor fails the case unless the last line on why its own snapshot stays names each of parts.
func staysFor(t *testing.T, logs *stopLineBuffer, parts ...string) {
	t.Helper()
	kept := saidOf(t, logs, "statelog_own_snapshot_not_put_back")
	if len(kept) == 0 {
		t.Error("nothing says why its own snapshot stays")
		return
	}
	why, _ := kept[len(kept)-1]["reason"].(string)
	for _, part := range parts {
		if !strings.Contains(why, part) {
			t.Errorf("it says %q, want %q named", why, part)
		}
	}
}

// refusalOf is why this node refuses to read domain's log, as `crewlet retention status` says it.
func refusalOf(t *testing.T, e *Engine, domain statelog.Domain) string {
	t.Helper()
	report, armed := e.RetentionReport(t.Context())
	i := slices.IndexFunc(report.Domains, func(d statelog.DomainReport) bool { return d.Domain == domain.Name() })
	if !armed || i < 0 || report.Domains[i].NotReady == nil {
		t.Fatalf("the status says nothing of a refusal of %s (armed %v)", domain.Name(), armed)
	}
	return report.Domains[i].NotReady.Detail
}

// A LONE NODE PUTS ITS OWN SNAPSHOT BACK ONLY WHERE THAT HELPS A LOG THAT ASKS, AND EACH ONE ONCE. The cases share one past:
// another node's row says that the tracker's log was re-anchored past this node, and its own snapshot is of the generation
// before too. Put back for that log, it would leave the node asking as it did, at every beat, with every other log stopped
// meanwhile.
//
// Mutations: put it back whatever asks; stay where any log isn't helped; look at the generation alone.
func TestALoneNodeGoesBackOnlyWhereThatHelps(t *testing.T) {
	const after = "after-its-snapshot"
	staged, early := passedWhileAlone(t, after)
	taken, have := newestSnapshot(staged.aged.Store.SnapshotDirFor())
	if !have {
		t.Fatal("the premise: the node has a snapshot of its own")
	}
	tracker, identity, docs := worklet.Domain{}, iamdomain.Domain{}, doclet.Domain{}
	reads := func(d statelog.Domain) uint64 { return taken.Domains[d.Name()].Seq }

	// NOTHING IS HELPED: it stays, asks less and less often, and its other logs go on. What the status names ends it.
	t.Run("re-anchored past it", func(t *testing.T) {
		n := staged.agedTwin(t)
		logs := captureLogs(t)
		e, back := bootNode(t, &n.aged, n.cfg)
		quietRetention(t, e)
		s := e.core.Load().log
		asksOnBeats(t, e, logs, 3)
		if got := adoptions(t, back); got != 0 {
			t.Fatalf("it put its own snapshot back %d time(s), want none", got)
		}
		staysFor(t, logs, "For "+tracker.Stream().Name+", `crewlet retention status`", "generation 1")
		s.rejoinMu.Lock()
		pause := s.rejoinPause
		s.rejoinMu.Unlock()
		if pause < 4*statelog.PositionHeartbeat {
			t.Errorf("after three asks for nothing it waits %s, want it to wait longer each time", pause)
		}
		// ONE TAKEN SINCE THAT REANCHOR HELPS, as where an older database was put back after it.
		passed := joinNeed{passed: []string{tracker.Name()}, want: statelog.OfferRequest{Generations: map[string]uint32{tracker.Name(): 1}}}
		since, at := taken, taken.Domains[tracker.Name()]
		at.Generation = 1
		since.Domains = maps.Clone(taken.Domains)
		since.Domains[tracker.Name()] = at
		if before, after := s.helps(t.Context(), taken, nil, passed), s.helps(t.Context(), since, nil, passed); before == nil || after != nil {
			t.Errorf("a snapshot from before the reanchor: %v, and one from after it: %v; want only the second to help", before, after)
		}
		for _, running := range s.running() {
			if running.domain.Name() != tracker.Name() {
				endsInABarrier(t, running)
			}
		}
		if said := refusalOf(t, e, tracker); !strings.Contains(said, "crewlet retention reanchor -stream "+tracker.Stream().Name) {
			t.Errorf("the status says %s, want it to send to the reanchor", said)
		}
		asked, err := e.ReanchorStatus(t.Context(), tracker.Stream().Name)
		if says := asked.Barred + asked.Refusal; err != nil || !strings.Contains(says, "crewlet retention evict node-x") {
			t.Errorf("the reanchor says %q (%v), want who has to go first", says, err)
		}
		for _, gone := range []string{"node-x", "node-a"} {
			res, err := e.NodeGate().Evict(t.Context(), GateRequest{Node: gone, OpID: statelog.NewOpID(time.Now(), "gone-"+gone),
				By: gateOperator, Force: true})
			if err != nil || !res.Complete() {
				t.Fatalf("the eviction of %s = %+v (%v), want every log to hold it", gone, res, err)
			}
		}
		s.publishPositions(t.Context())
		view, err := e.ReanchorStatus(t.Context(), tracker.Stream().Name)
		if err != nil {
			t.Fatal(err)
		}
		plan, err := e.Reanchor(t.Context(), ReanchorRequest{Stream: tracker.Stream().Name, By: reanchorOperator, Discard: true,
			Force: true, Confirm: statelog.ConfirmationOf(view.CreatedAt)})
		if err != nil || plan.Generation < 2 {
			t.Fatalf("the reanchor here = %+v (%v), want a generation past node-x's", plan, err)
		}
		retitle(t, e, "op-again", "t-1", "written again")
	})

	// ONE LOG IS HELPED: its rows are from before what the identity log still holds, which its own snapshot reaches.
	t.Run("and one log is helped", func(t *testing.T) {
		n := staged.agedTwin(t)
		n.hasRowsOf(t, early)
		logs := captureLogs(t)
		e, back := bootNodeWith(t, &n.aged, n.cfg, func(b *Backends) { cutsTo(t, b, identity, reads(identity)) })
		quietRetention(t, e)
		asksOnBeats(t, e, logs, 3)
		if got := adoptions(t, back); got != 1 {
			t.Fatalf("it put its own snapshot back %d time(s), want once", got)
		}
		staysFor(t, logs, tracker.Stream().Name)
	})

	// ONE LOG IS HELPED, AND ANOTHER WOULD LOSE BY IT: its rows hold a record that the identity log lost since, and the
	// snapshot ends before that one. Nobody could bring it back.
	t.Run("and its rows hold the last copy", func(t *testing.T) {
		n := staged.agedTwin(t)
		n.hasRowsOf(t, early)
		logs := captureLogs(t)
		beside := &besideNodes{}
		e, back := bootNodeWith(t, &n.aged, n.cfg, func(b *Backends) {
			beside.Backend = b.Coord
			b.Coord = beside
			beside.starts(t)
			cutsTo(t, b, docs, reads(docs))
		})
		quietRetention(t, e)
		losesWhatItRead(t, e, back, reads(identity)+1, after)
		beside.stops(t)
		asksOnBeats(t, e, logs, 2)
		if got, held := adoptions(t, back), identityWrites(t, e)[after]; got != 0 || held != 1 {
			t.Fatalf("it put its own snapshot back %d time(s), and its rows hold the lost record %d time(s), want none and once", got, held)
		}
		staysFor(t, logs, identity.Stream().Name, "last copy", "stays where it is")
		// THE LOG THAT WAITS HAS ANOTHER WAY ON, and the line leads to it.
		staysFor(t, logs, docs.Stream().Name, "`crewlet retention status`")
		if said, way := refusalOf(t, e, docs), "crewlet retention reanchor -stream "+docs.Stream().Name; !strings.Contains(said, way) {
			t.Errorf("the status says %s, want %q in it", said, way)
		}
		// NODE-X RE-ANCHORED THE TRACKER'S PAST THIS NODE, so it goes first, and no flag helps until then. Then it's asked what goes.
		asks := func() ReanchorView {
			t.Helper()
			view, err := e.ReanchorStatus(t.Context(), docs.Stream().Name)
			if err != nil || view.Case == "" {
				t.Fatalf("the status of a reanchor of %s = %+v (%v), want its case", docs.Stream().Name, view, err)
			}
			return view
		}
		if view := asks(); !strings.Contains(view.Barred, "crewlet retention evict node-x") || view.Forcing != "" {
			t.Errorf("beside node-x's row a reanchor of %s is offered as %+v, want it evicted first", docs.Stream().Name, view)
		}
		if res, err := e.NodeGate().Evict(t.Context(), GateRequest{Node: "node-x", OpID: statelog.NewOpID(time.Now(), "gone-node-x"),
			By: gateOperator, Force: true}); err != nil {
			t.Fatalf("the eviction of node-x = %+v (%v)", res, err)
		}
		s := e.core.Load().log
		s.publishPositions(t.Context())
		if view := asks(); view.Barred != "" || !strings.Contains(view.Forcing, "lost its first records") || view.LeavesOut == "" {
			t.Errorf("with node-x evicted a reanchor of %s is offered as %+v, want it to say what is given up", docs.Stream().Name, view)
		}
	})
}

// losesWhatItRead is the identity log losing the record at seq, which op wrote, once e's rows hold it and more.
func losesWhatItRead(t *testing.T, e *Engine, back *Backends, seq uint64, op string) {
	t.Helper()
	running := e.core.Load().log.Domain(iamdomain.Domain{}.Name())
	waitUntil(t, 60*time.Second, "the identity log to be read to its end", func() bool {
		return running.runner.Drained() && running.runner.Committed().Seq > seq
	})
	losesTheRecordAt(t, back, running.domain, seq)
	if held := identityWrites(t, e)[op]; held != 1 || adoptions(t, back) != 0 {
		t.Fatalf("the premise: the rows hold that record %d time(s), and it adopted %d", held, adoptions(t, back))
	}
}

// NOR DOES IT GO BACK WHERE A RECORD IS GONE FROM INSIDE A LOG THAT THE SNAPSHOT ENDS BEFORE, and that only a node that has
// stopped applied: it would read up to that place again, and ask again.
//
// Mutations: ask nothing of the gap; go by the gap as the last beat measured it; name the node by what the last beat found, or
// the first gap's node for each.
func TestALoneNodeLeavesASnapshotThatEndsBeforeAGap(t *testing.T) {
	n := beforeACopy(t)
	n.node.Node.ID = "node-x"
	n.takesItsOwn(t)
	runsWriting(t, &n.node, n.cfg, "after-its-snapshot")
	logs := captureLogs(t)
	identity := iamdomain.Domain{}
	taken, have := newestSnapshot(n.aged.Store.SnapshotDirFor())
	at := taken.Domains[identity.Name()].Seq
	if !have || at == 0 {
		t.Fatalf("the premise: a snapshot (%v) that ends at %d of the identity log", have, at)
	}
	e, back := bootNodeWith(t, &n.aged, n.cfg, func(b *Backends) { losesTheRecordAt(t, b, identity, at+1) })
	quietRetention(t, e)
	asksOnBeats(t, e, logs, 3)
	if got := adoptions(t, back); got != 0 {
		t.Fatalf("it put its own snapshot back %d time(s), want none", got)
	}
	staysFor(t, logs, "from its middle", "For "+identity.Stream().Name+", start node-x again unless it runs")
	lost := saidOf(t, logs, "statelog_records_lost")
	if len(lost) == 0 || lost[len(lost)-1]["applied_by"] != "node-x" {
		t.Fatalf("the line on the lost records says %v, want node-x named", lost)
	}

	// THE GAP AS IT IS NOW, not as the last beat measured it.
	s := e.core.Load().log
	quietHeartbeat(s)
	holdHeartbeat(t, s)
	gap := &s.Domain(identity.Name()).brought
	gap.Store(&logGap{from: 1, through: 1, peer: "node-x"})
	if err := s.helps(t.Context(), taken, nil, joinNeed{behind: []string{identity.Name()}}); err == nil {
		t.Error("a snapshot that ends before a gap which grew since the last beat is taken for a help")
	}
	// NOR IS IT ONE where a beat finds, while the join waits for offers, that nobody has the lost records any more. Here it does as
	// the join says that it asks. The line still names the node that applied them, for no command ends a gap.
	gap.Store(&logGap{from: at + 1, through: at + 1, peer: "node-x"})
	logging.Configure(slog.LevelInfo, logging.FormatJSON, writerFunc(func(line []byte) (int, error) {
		if bytes.Contains(line, []byte("statelog_below_the_floor")) {
			gap.Store(nil)
		}
		return logs.Write(line)
	}))
	before := len(saidOf(t, logs, "statelog_own_snapshot_not_put_back"))
	err := e.rejoin(t.Context(), s)
	if got := adoptions(t, back); got != 0 || gap.Load() != nil {
		t.Fatalf("its own snapshot, which ends before the gap, went back %d time(s) once the beat forgot that gap (%v)", got, err)
	}
	if said := saidOf(t, logs, "statelog_own_snapshot_not_put_back"); len(said) != before+1 || !strings.Contains(fmt.Sprint(said[before]["reason"]), "start node-x again") {
		t.Errorf("once the beat forgot the gap it says %v, want the node that applied what was lost named", said[before:])
	}
	// EACH LOG'S OWN NODE, where two nodes applied what two logs lost.
	other := doclet.Domain{}
	need := joinNeed{behind: []string{identity.Name(), other.Name()}, gaps: map[string]logGap{
		identity.Name(): {from: 1, through: 1, peer: "node-x"}, other.Name(): {from: 1, through: 1, peer: "node-z"},
	}}
	ways := s.waysOn(need)
	for log, node := range map[string]string{identity.Stream().Name: "node-x", other.Stream().Name: "node-z"} {
		if !strings.Contains(ways, "For "+log+", start "+node+" again") {
			t.Errorf("the way on is %q, want %s for %s", ways, node, log)
		}
	}
}

// NOR DOES THE COMMAND PUT IT BACK OVER ROWS THAT HOLD THE LAST COPY of a record another log lost. It names that record, and
// what the other way on gives up instead, and recommends neither.
//
// Mutation: ask the command nothing of the rows.
func TestTheCommandKeepsRowsThatHoldTheLastCopy(t *testing.T) {
	const after = "after-its-snapshot"
	n := readsPastACopy(t)
	runsWriting(t, &n.node, n.cfg, after)
	n.trackerBack(t)
	n.drops(t, false)
	taken, have := newestSnapshot(n.node.Store.SnapshotDirFor())
	at := taken.Domains[iamdomain.Domain{}.Name()].Seq
	e, back := bootNode(t, &n.node, n.cfg)
	quietRetention(t, e)
	quietHeartbeat(e.core.Load().log)
	losesWhatItRead(t, e, back, at+1, after)
	stream := worklet.Domain{}.Stream().Name
	view, err := e.ReanchorStatus(t.Context(), stream)
	if err != nil || !have {
		t.Fatalf("the premise: %v, and a snapshot: %v", err, have)
	}
	_, err = e.AdoptOwnSnapshot(t.Context(), OwnSnapshotRequest{Stream: stream, By: reanchorOperator, Confirm: statelog.ConfirmationOf(view.CreatedAt)})
	if got, held := adoptions(t, back), identityWrites(t, e)[after]; got != 0 || held != 1 {
		t.Errorf("the command put it back %d time(s), and the rows hold the lost record %d time(s), want none and once", got, held)
	}
	why, told := statelog.Tell(err)
	for _, part := range []string{fmt.Sprintf("record %d of %s", at+1, iamdomain.Domain{}.Stream().Name), "last copy", "stays where it is",
		"gives up what only the snapshot holds", "crewlet retention reanchor -stream " + stream} {
		if !told || !strings.Contains(why, part) {
			t.Errorf("the command says %q (%v), want %q in it", why, err, part)
		}
	}
}

// THE USAGE LOG'S STATUS NAMES NO REANCHOR where it lost the next record: each node follows that log from its own rows, so the
// command refuses, and the node goes on by itself.
//
// Mutation: name the reanchor for every log.
func TestTheUsageLogsWaitNamesNoReanchor(t *testing.T) {
	t.Parallel()
	d := stageRestoredUsage(t, false, true, false)
	b, back := bootNode(t, &d.b, d.cfg)
	quietRetention(t, b)
	trimBelow(t, back, b.core.Load().log.Domain(usageName), d.checkpoint+2)
	stopNode(b, back)
	a, _ := bootNode(t, &d.a, d.cfg)
	quietRetention(t, a)
	quietHeartbeat(a.core.Load().log)
	domain := usage.Domain{}
	if _, err := a.Reanchor(t.Context(), ReanchorRequest{Stream: domain.Stream().Name, By: reanchorOperator}); err == nil {
		t.Fatal("the premise: a reanchor of the usage log refuses there")
	}
	if says := refusalOf(t, a, domain); strings.Contains(says, "reanchor") || !strings.Contains(says, "goes on without the missing records by itself") {
		t.Errorf("the status says %q, want that the node goes on by itself", says)
	}
}
