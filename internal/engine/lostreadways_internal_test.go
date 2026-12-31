package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/worklet"
)

// AN OPEN QUESTION ENDS WITH THE RECORD OR WITH A DECISION, never with a trim: others write on past the record while the
// node is stopped, and the trim that then passes it takes the last thing that shows whether it was ever there.
func TestATrimPastTheRecordKeepsTheQuestionOpen(t *testing.T) {
	t.Parallel()
	ctx, n := t.Context(), readsPastACopy(t)
	tracker, stream := worklet.Domain{}.Name(), worklet.Domain{}.Stream().Name
	n.brokerBack(t)
	n.aged.Stream = n.node.Stream
	n.drops(t, false)
	n.forgetsSnapshots(t)
	e, back := bootNode(t, &n.node, n.cfg)
	asked := e.core.Load().log.Domain(tracker).runner.LostRead()
	if asked == nil {
		t.Fatal("the node asks nothing, so nothing was staged")
	}
	stopNode(e, back)

	other, back := bootNode(t, &n.aged, n.cfg)
	waitUntil(t, 20*time.Second, "the other node to admit seats", hydrated(t, other))
	for i := 0; trackerStands(other).Seq < asked.Read.Seq+4; i++ {
		retitle(t, other, fmt.Sprintf("op-on-%d", i), "t-1", "written on by the other node")
	}
	stopNode(other, back)

	e, back = bootNode(t, &n.node, n.cfg)
	quietRetention(t, e)
	s := e.core.Load().log
	running := s.Domain(tracker)
	waitUntil(t, 20*time.Second, "the loop to read the log to its end", running.runner.Drained)
	trimsTo(t, e.backends.Fleet, running, asked.Read.Seq+2)
	still := func(when string) {
		t.Helper()
		s.publishPositions(ctx)
		if lost := s.Domain(tracker).runner.LostRead(); lost == nil || !statelog.SameRecord(lost.Read.StoredAt, asked.Read.StoredAt) {
			t.Fatalf("%s the node asks %+v, want what it asked before: %v", when, lost, asked.Read)
		}
	}
	still("a beat after the trim")
	stopNode(e, back)
	e, back = bootNode(t, &n.node, n.cfg)
	s = e.core.Load().log
	still("started again")
	waitUntil(t, 20*time.Second, "the loop to stand at its end again", s.Domain(tracker).runner.Drained)

	view, err := e.ReanchorStatus(ctx, stream)
	if err != nil {
		t.Fatal(err)
	}
	ask := ReanchorRequest{Stream: stream, Confirm: statelog.ConfirmationOf(view.CreatedAt), By: reanchorOperator}
	if _, err = e.Reanchor(ctx, ask); err == nil || !strings.Contains(err.Error(), "start it FIRST") {
		t.Fatalf("with no flag it says %v, want the other node started first, which serves the log", err)
	}
	ask.Force = true // the other one stays stopped, so this node decides alone
	if _, err = e.Reanchor(ctx, ask); err == nil || !strings.Contains(err.Error(), asked.Read.String()) {
		t.Fatalf("with the force flag alone it says %v, want it to name %v", err, asked.Read)
	}
	ask.Discard = true
	if _, err = e.Reanchor(ctx, ask); err != nil {
		t.Fatal(err)
	}
	s.publishPositions(ctx)
	if lost := s.Domain(tracker).runner.LostRead(); lost != nil {
		t.Fatalf("decided, it asks %+v", lost)
	}
	if known, err := statelog.ReadTo(ctx, s.db); err != nil || known[stream].Asked {
		t.Fatalf("decided, its own database still says that it asks (%v)", err)
	}
	stopNode(e, back)
	e, _ = bootNode(t, &n.node, n.cfg)
	if lost := e.core.Load().log.Domain(tracker).runner.LostRead(); lost != nil {
		t.Fatalf("started again after the decision, it asks %+v", lost)
	}
}

// trimsTo trims running's log to begin at to, its floor published before, as the trim does.
func trimsTo(t *testing.T, fleet fleetRegister, running *runningLog, to uint64) {
	t.Helper()
	stats, err := running.log.Stats(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	removed, _, err := running.log.Before(t.Context(), to)
	if err != nil {
		t.Fatal(err)
	}
	left, _, err := running.log.Before(t.Context(), to+1)
	if err != nil {
		t.Fatal(err)
	}
	if err = coordtest.SetFloor(t.Context(), fleet, coord.TrimFloor{Domain: running.domain.Name(), Floor: to, Removed: to,
		Generation: running.runner.Committed().Generation, RemovedFrom: stats.CreatedAt, At: time.Now().UTC(),
		RemovedAt: removed, LeftAt: left}); err != nil {
		t.Fatal(err)
	}
	if err = running.log.Purge(t.Context(), to); err != nil {
		t.Fatal(err)
	}
}

// rowsEnd is where the stopped node's rows end on the tracker's log, and how far its own database says that it had read it.
func (n *lostRead) rowsEnd(t *testing.T) (ends, had uint64) {
	t.Helper()
	back, err := OpenBackends(t.Context(), &n.node, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer back.Close(context.Background())
	if _, err = back.Store.OpenReplicated(t.Context(), estateLogs()); err != nil {
		t.Fatal(err)
	}
	at, _, held, err := statelog.CursorFor(t.Context(), back.Store.Replicated(), worklet.Domain{}.Stream().Name)
	if err != nil || !held {
		t.Fatalf("the rows' place on the log: %v (%v)", held, err)
	}
	known, err := statelog.ReadTo(t.Context(), back.Store)
	if err != nil {
		t.Fatal(err)
	}
	return at.Seq, known[worklet.Domain{}.Stream().Name].Stood.Seq
}

// ROWS THAT END BELOW WHAT THE NODE HAD READ DON'T HOLD IT, also where they end right below the first record that a trim
// left, so that the log can't tell them from its own, and were stored later. The node asks as it starts on them, and after
// each start until somebody answers, though its beats write down where it stands.
//
// Mutation: judge the rows by when they were stored alone.
func TestRowsThatEndBelowWhatWasReadAskAfterEachStart(t *testing.T) {
	t.Parallel()
	n, tracker := readsPastACopy(t), worklet.Domain{}.Name()
	n.brokerBack(t)
	n.aged.Stream = n.node.Stream
	a, back := bootNode(t, &n.aged, n.cfg)
	waitUntil(t, 20*time.Second, "the other node to admit seats", hydrated(t, a))
	retitle(t, a, "op-since", "t-1", "written since the restore")
	waitApplied(t, a.core.Load().log.Domain(tracker))
	stopNode(a, back)

	// ITS ROWS ARE THE OTHER ONE'S, as after it took a snapshot, and its own database is as it was.
	n.drops(t, false)
	n.forgetsSnapshots(t)
	from := store.ReplicatedPath(n.aged.Store.Path, n.aged.Store.ReplicatedPath)
	found, err := filepath.Glob(from + "*")
	if err != nil || len(found) == 0 {
		t.Fatalf("no rows of the other node (%v)", err)
	}
	for _, file := range found {
		if err := copyFile(store.ReplicatedPath(n.node.Store.Path, n.node.Store.ReplicatedPath)+strings.TrimPrefix(file, from), file); err != nil {
			t.Fatal(err)
		}
	}
	// THE OTHER ONE WRITES ON, and what its rows end at here is trimmed.
	ends, had := n.rowsEnd(t)
	a, back = bootNode(t, &n.aged, n.cfg)
	s := a.core.Load().log
	waitUntil(t, 20*time.Second, "the other node to admit seats again", hydrated(t, a))
	retitle(t, a, "op-on", "t-1", "written on")
	trimsTo(t, s.fleet, s.Domain(tracker), ends+1)
	if stats, err := s.Domain(tracker).log.Stats(t.Context()); err != nil || stats.FirstSeq != ends+1 || stats.LastSeq >= had {
		t.Fatalf("the log holds %+v (%v), want it to begin at %d and end below %d", stats, err, ends+1, had)
	}
	stopNode(a, back)

	for _, when := range []string{"started on them", "started again", "started once more"} {
		e, back := bootNode(t, &n.node, n.cfg)
		running := e.core.Load().log.Domain(tracker)
		lost, at := running.runner.LostRead(), running.runner.Committed()
		if lost == nil || lost.By != statelog.WitnessNode || at.Seq == 0 || lost.Read.Seq <= at.Seq {
			t.Fatalf("%s at %d, the node asks %+v, want a record further on that its own database names", when, at.Seq, lost)
		}
		for range 2 {
			e.core.Load().log.publishPositions(t.Context())
		}
		if running.runner.LostRead() == nil {
			t.Fatalf("%s, it asks nothing after two beats, and nobody had answered", when)
		}
		stopNode(e, back)
	}
}

// A SNAPSHOT FROM BEFORE THE LAST REANCHOR IS NOT PUT BACK: a reanchor from rows that old would void all that was
// written since. The node goes on in the generation it had, and keeps what the log holds of it.
func TestASnapshotFromBeforeAReanchorIsNotPutBack(t *testing.T) {
	t.Parallel()
	ctx, n := t.Context(), readsPastACopy(t)
	stream, tracker := worklet.Domain{}.Stream().Name, worklet.Domain{}.Name()
	n.brokerBack(t)
	// ITS LATER SESSIONS SNAPSHOT ELSEWHERE, so that the one it comes back to is from before the reanchor.
	later := n.node
	later.Store.SnapshotDir = filepath.Join(t.TempDir(), "elsewhere")
	n.drops(t, false)
	e, back := bootNode(t, &later, n.cfg)
	waitUntil(t, 20*time.Second, "the loop to read the log to its end", e.core.Load().log.Domain(tracker).runner.Drained)
	goesOnWithoutTheFirst(t, e)
	reanchorWhatItIsAheadOn(t, e)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	retitle(t, e, "op-since", "t-1", "written since the reanchor")
	e.core.Load().log.publishPositions(ctx)
	stopNode(e, back)
	second := filepath.Join(t.TempDir(), "second")
	copyStoppedBroker(t, second, n.node.Stream.StoreDir)
	e, back = bootNode(t, &later, n.cfg)
	waitUntil(t, 20*time.Second, "the node to admit seats again", hydrated(t, e))
	retitle(t, e, "op-lost", "t-1", "after the second copy")
	e.core.Load().log.publishPositions(ctx)
	stopNode(e, back)
	restoreBroker(t, second, &n.node)
	n.drops(t, false)

	e, _ = bootNode(t, &n.node, n.cfg)
	s := e.core.Load().log
	if taken, have := newestSnapshot(s.snapshotDir); !have || taken.Domains[tracker].Generation != 0 {
		t.Fatalf("the node keeps the snapshot %+v (%v), want one of generation 0", taken.Domains[tracker], have)
	}
	if s.Domain(tracker).runner.LostRead() == nil {
		t.Fatal("the node asks nothing, so nothing was staged")
	}
	view, err := e.ReanchorStatus(ctx, stream)
	if err != nil || view.OwnSnapshot != nil && view.OwnSnapshot.Refused == "" {
		t.Fatalf("the status offers %+v (%v), want no snapshot, or why it can't be put back", view.OwnSnapshot, err)
	}
	_, err = e.AdoptOwnSnapshot(ctx, OwnSnapshotRequest{Stream: stream, By: reanchorOperator, Confirm: statelog.ConfirmationOf(view.CreatedAt)})
	if why, told := statelog.Tell(err); !told || !strings.Contains(why, "reanchor -stream "+stream) {
		t.Fatalf("it answers %v, want a refusal with the reanchor as the way on", err)
	}
	if _, err = e.Reanchor(ctx, ReanchorRequest{Stream: stream, By: reanchorOperator, Discard: true,
		Confirm: statelog.ConfirmationOf(view.CreatedAt)}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 20*time.Second, "the loop to read on in that generation", s.Domain(tracker).runner.Drained)
	if title := taskState(t, e, "t-1").title; title != "written since the reanchor" {
		t.Fatalf("the task reads %q, want what the log holds since the reanchor", title)
	}
}

// A LOG THAT KEEPS ONE RECORD A SUBJECT BEGINS WHERE ITS OLDEST CURRENT ONE IS, with nothing trimmed: a node's snapshot
// from before that costs it nothing there, since each node derives those rows from its own.
func TestReplacedUsageRecordsKeepNoSnapshotFromGoingBack(t *testing.T) {
	t.Parallel()
	ctx, n := t.Context(), readsPastACopy(t)
	e, back := bootNode(t, &n.node, n.cfg)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	s := e.core.Load().log
	taken, _ := newestSnapshot(s.snapshotDir)
	for turns, last := 1, uint64(0); last < taken.Domains[usageName].Seq+3; turns++ {
		last = putDay(t, e, "node-x", turns)
	}
	stats, err := s.Domain(usageName).log.Stats(ctx)
	if err != nil || stats.FirstSeq <= taken.Domains[usageName].Seq+1 {
		t.Fatalf("the usage log begins at %d (%v) and the snapshot ends at %d, want a gap", stats.FirstSeq, err, taken.Domains[usageName].Seq)
	}
	s.publishPositions(ctx)
	stopNode(e, back)
	n.trackerBack(t)
	n.drops(t, false)
	e, _ = bootNode(t, &n.node, n.cfg)
	stream := worklet.Domain{}.Stream().Name
	waitUntil(t, 20*time.Second, "the loop to read the log to its end", e.core.Load().log.Domain(worklet.Domain{}.Name()).runner.Drained)
	_, created, err := e.OwnSnapshotStatus(ctx, stream)
	if err != nil {
		t.Fatalf("over a usage log whose records were replaced since, it says %v", err)
	}
	if _, err = e.AdoptOwnSnapshot(ctx, OwnSnapshotRequest{Stream: stream, By: reanchorOperator, Confirm: statelog.ConfirmationOf(created)}); err != nil {
		t.Fatal(err)
	}
}

// EVERY LOG THAT GOES ON ASKING IS NAMED, one the snapshot holds nothing more of too, or the operator re-anchors all that
// were named and the node still answers nothing.
func TestTheAnswerNamesALogThatTheSnapshotDoesNotHelp(t *testing.T) {
	t.Parallel()
	for name, there := range map[string]bool{"the log lost the snapshot's place": false, "it holds that, and lost what was read since": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			namesTheLogItDoesNotHelp(t, there)
		})
	}
}

func namesTheLogItDoesNotHelp(t *testing.T, there bool) {
	t.Helper()
	ctx, n := t.Context(), readsPastACopy(t, "in-the-snapshot")
	since := filepath.Join(brokertest.TempDir(t), "since")
	copyStoppedBroker(t, since, n.node.Stream.StoreDir)
	e, back := bootNode(t, &n.node, n.cfg)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	for _, op := range []string{"one", "two", "three"} {
		writesIdentity(t, e, op)
	}
	e.core.Load().log.publishPositions(ctx)
	stopNode(e, back)
	n.brokerBack(t)
	if there {
		name := iamdomain.Domain{}.Stream().Name
		lost, kept := streamDir(t, n.node.Stream.StoreDir, name), streamDir(t, since, name)
		if err := errors.Join(os.RemoveAll(lost), os.CopyFS(lost, os.DirFS(kept))); err != nil {
			t.Fatal(err)
		}
	}
	n.drops(t, false)
	e, _ = bootNode(t, &n.node, n.cfg)
	s, other := e.core.Load().log, iamdomain.Domain{}
	if s.Domain(other.Name()).runner.LostRead() == nil {
		t.Fatal("the identity log asks nothing, so nothing was staged")
	}
	stream := worklet.Domain{}.Stream().Name
	_, created, err := e.OwnSnapshotStatus(ctx, stream)
	if err != nil {
		t.Fatal(err)
	}
	got, err := e.AdoptOwnSnapshot(ctx, OwnSnapshotRequest{Stream: stream, By: reanchorOperator, Confirm: statelog.ConfirmationOf(created)})
	if err != nil {
		t.Fatal(err)
	}
	for _, running := range s.running() {
		if running.runner.LostRead() != nil && !slices.Contains(got.Decide, running.spec.Name) {
			t.Errorf("%s still asks, and only %v were named", running.spec.Name, got.Decide)
		}
	}
	if !slices.Contains(got.Decide, other.Stream().Name) {
		t.Errorf("%v were named, want %s among them", got.Decide, other.Stream().Name)
	}
}

// EVERY LOG THIS BUILD REGISTERS IS HELD TO WHAT THE NODE HAD READ OF IT, one registered later too: it asks about each
// that it had read further, refuses it, reports it stopped, and names it to whoever goes back to a snapshot. All but a
// log that each node re-anchors for itself, whose rows were never the whole of it.
//
// Mutation: go over some of the registered logs, by a list written out by hand.
func TestEveryRegisteredLogIsHeldToWhatWasRead(t *testing.T) {
	t.Parallel()
	ctx, n := t.Context(), readsPastACopy(t)
	e, back := bootNode(t, &n.node, n.cfg)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	s, tracker := e.core.Load().log, worklet.Domain{}
	further := map[string]coord.StoodIn{}
	for _, d := range registeredDomains() {
		running := s.Domain(d.Name())
		if running == nil {
			t.Fatalf("the node runs no log of %s", d.Name())
		}
		stats, err := running.log.Stats(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if d.Name() != tracker.Name() { // which had read past the copy by itself, and past the snapshot
			further[d.Name()] = coord.StoodIn{StreamCreatedAt: stats.CreatedAt.UTC(), Seq: stats.LastSeq + 1000,
				Generation: running.runner.Committed().Generation, StoredAt: time.Now().Add(time.Hour).UTC()}
		}
	}
	s.publishing.Lock()
	maps.Copy(s.stood, further)
	s.publishing.Unlock()
	s.publishPositions(ctx)
	stopNode(e, back)
	n.brokerBack(t)
	n.drops(t, false)

	e, _ = bootNode(t, &n.node, n.cfg)
	s = e.core.Load().log
	s.publishPositions(ctx)
	r := onDutysClock(&retention{fleet: e.backends.Fleet, state: s, nodeID: n.node.Node.ID})
	report := r.Report(ctx)
	var asks []string
	for _, d := range registeredDomains() {
		running := s.Domain(d.Name())
		health, err := s.health(ctx, running, s.readFloors(ctx))
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(report.Domains, func(in statelog.DomainReport) bool { return in.Domain == d.Name() })
		if i < 0 {
			t.Fatalf("the report leaves %s out", d.Name())
		}
		said := report.Domains[i].NotReady
		says := said != nil && slices.Contains(said.Causes, statelog.CauseReadBefore)
		asked, refused := running.runner.LostRead() != nil, health.Refusal(time.Now()) == statelog.RefuseWrongStream
		if want := d.ClaimsIdentity(); asked != want || refused != want || says != want {
			t.Errorf("%s: asked %v, refused %v, reported %v (%+v), want %v", d.Name(), asked, refused, says, said, want)
		}
		if d.ClaimsIdentity() {
			asks = append(asks, running.spec.Name)
		}
	}
	_, created, err := e.OwnSnapshotStatus(ctx, tracker.Stream().Name)
	if err != nil {
		t.Fatal(err)
	}
	got, err := e.AdoptOwnSnapshot(ctx, OwnSnapshotRequest{Stream: tracker.Stream().Name, By: reanchorOperator,
		Confirm: statelog.ConfirmationOf(created)})
	if err != nil {
		t.Fatal(err)
	}
	if slices.Sort(asks); !slices.Equal(slices.Sorted(slices.Values(got.Decide)), asks) {
		t.Errorf("%v were named to decide, want %v", got.Decide, asks)
	}
}

// WHOEVER EMPTIED THE BROKER ON PURPOSE goes on once each log that asks is answered, though it holds no record at all: the
// refusal names that way, both logs take writes again, and the node asks no more once it is started again.
func TestANodeOnABrokerEmptiedOnPurposeGoesOnOnceAnswered(t *testing.T) {
	t.Parallel()
	n := readsPastACopy(t, "read-of-the-old-broker")
	n.node.Stream.StoreDir = filepath.Join(brokertest.TempDir(t), "emptied")
	n.drops(t, false)
	n.forgetsSnapshots(t)
	e, back := bootNode(t, &n.node, n.cfg)
	refusesTheTracker(t, e)
	tracker, identity := worklet.Domain{}.Name(), iamdomain.Domain{}.Name()
	said := e.core.Load().log.Domain(tracker).runner.StreamIdentity()
	if said == nil || !strings.Contains(said.Error(), "emptied the broker on purpose") ||
		!strings.Contains(said.Error(), "retention reanchor -stream "+worklet.Domain{}.Stream().Name) {
		t.Fatalf("the refusal says %v, want the way for whoever emptied the broker", said)
	}
	answered := reanchorWhatItIsAheadOn(t, e)
	if !slices.Contains(answered, tracker) || !slices.Contains(answered, identity) {
		t.Fatalf("%v asked, want the tracker's log and the identity log among them", answered)
	}
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	writesIdentity(t, e, "on-the-emptied-broker")
	at := time.Now().UTC()
	mustApply(t, e, "a project", func() (worklet.WriteResult, error) {
		return e.native.Load().writer.WriteDocument(t.Context(), "op-anew", worklet.ProjectSubject("NEW"), "",
			worklet.Project{V: worklet.DocumentVersion, Key: "NEW", Name: "Begun anew", CreatedAt: at, UpdatedAt: at},
			worklet.ChangeProjectCreated, nil)
	})
	stopNode(e, back)
	e, _ = bootNode(t, &n.node, n.cfg)
	asksNothing(t, e)
	waitUntil(t, 20*time.Second, "the node to admit seats again", hydrated(t, e))
}

// rowFirst is a register that looks, as a node's row is written, how far the node's own database says it read stream.
type rowFirst struct {
	wrappedFleet
	db     *store.DB
	stream string
	domain string

	moved, early atomic.Int64 // rows that say more than that database, and rows it already matched as they moved
	furthest     atomic.Uint64
}

func (r *rowFirst) PutPositions(ctx context.Context, row coord.NodePositions) error {
	if at := row.Domains[r.domain].Stood; at.Seq > r.furthest.Load() {
		r.furthest.Store(at.Seq)
		if known, err := statelog.ReadTo(ctx, r.db); err == nil && statelog.SameStood(known[r.stream].Stood, at) {
			r.early.Add(1)
		} else {
			r.moved.Add(1)
		}
	}
	return r.wrappedFleet.PutPositions(ctx, row)
}

// THE ROW IN THE REGISTER COMES BEFORE THE NODE'S OWN DATABASE, whose file something else can hold for seconds: a late row
// makes a healthy node look gone. Killed between the two, the node asks by the row, which says more.
func TestANodeKilledBetweenItsRowAndItsDatabaseAsksByTheRow(t *testing.T) {
	t.Parallel()
	ctx, n := t.Context(), readsPastACopy(t)
	tracker, stream := worklet.Domain{}.Name(), worklet.Domain{}.Stream().Name
	register := &rowFirst{stream: stream, domain: tracker}
	e, back := bootNodeWith(t, &n.node, n.cfg, func(b *Backends) {
		register.wrappedFleet, register.db = b.Fleet, b.Store
		b.Fleet = register
	})
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	s := e.core.Load().log
	s.publishPositions(ctx)
	before := register.moved.Load()
	older := s.ownRead(stream)
	retitle(t, e, "op-row", "t-1", "said by the row alone")
	s.publishPositions(ctx)
	if register.moved.Load() == before || register.early.Load() > 1 {
		t.Fatalf("of the rows that moved, %d came before its own database and %d after it", register.moved.Load()-before, register.early.Load())
	}
	latest := s.ownRead(stream)
	if known, err := statelog.ReadTo(ctx, s.db); err != nil || !statelog.SameStood(known[stream].Stood, latest.Stood) || latest.Stood.Seq <= older.Stood.Seq {
		t.Fatalf("a beat later its own database says %+v (%v), want %+v", known[stream], err, latest)
	}

	// WHAT A KILL BETWEEN THE TWO LEAVES: the row as it is, and the database one beat behind. The stop writes nothing
	// over it, as the node takes that database to hold it already.
	if err := statelog.WriteReadTo(ctx, s.db, map[string]statelog.KnownRead{stream: older}); err != nil {
		t.Fatal(err)
	}
	stopNode(e, back)
	n.trackerBack(t)
	n.drops(t, false)
	n.forgetsSnapshots(t)
	e, _ = bootNode(t, &n.node, n.cfg)
	s = e.core.Load().log
	lost := s.Domain(tracker).runner.LostRead()
	if lost == nil || lost.By != statelog.WitnessRegister || lost.Read.Seq != latest.Stood.Seq {
		t.Fatalf("the node asks %+v, want by its row about record %d", lost, latest.Stood.Seq)
	}
	if known, err := statelog.ReadTo(ctx, s.db); err != nil || !known[stream].Asked || !statelog.SameStood(known[stream].Stood, latest.Stood) {
		t.Fatalf("asking, its own database says %+v (%v), want the row's record", known[stream], err)
	}
}

// A NODE THAT IS STOPPED REMEMBERS ALL IT READ, what came after its last heartbeat too. Otherwise a planned stop would
// lose as much as a crash does.
func TestAStoppedNodeRemembersWhatCameAfterItsLastBeat(t *testing.T) {
	t.Parallel()
	ctx, n := t.Context(), readsPastACopy(t)
	tracker := worklet.Domain{}.Name()
	e, back := bootNode(t, &n.node, n.cfg)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	s := e.core.Load().log
	s.publishPositions(ctx)
	retitle(t, e, "op-last", "t-1", "after the last beat")
	stood, err := statelog.StoodIn(ctx, s.estate().Reader(), worklet.Domain{})
	if err != nil {
		t.Fatal(err)
	}
	stopNode(e, back)
	n.trackerBack(t)
	n.drops(t, false)
	n.forgetsSnapshots(t)
	e, _ = bootNode(t, &n.node, n.cfg)
	lost := e.core.Load().log.Domain(tracker).runner.LostRead()
	if lost == nil || lost.Read.Seq != stood.Seq || lost.By != statelog.WitnessNode {
		t.Fatalf("the node asks %+v, want by its own database about record %d", lost, stood.Seq)
	}
}

// A LOG GIVEN ANOTHER SIZE IS THE SAME LOG AND LACKS NOTHING: neither the node that runs meanwhile asks what it had read, nor
// one that starts on it with no rows left and is held to what its own database and its row say.
//
// Mutation: leave the log's own instant out as its size is changed.
func TestALogGivenAnotherSizeIsAskedNothing(t *testing.T) {
	t.Parallel()
	n := readsPastACopy(t)
	e, back := bootNode(t, &n.node, n.cfg)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	s := e.core.Load().log
	running := s.Domain(worklet.Domain{}.Name())
	stats, err := running.log.Stats(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, size := range []uint64{stats.MaxBytes / 2, stats.MaxBytes / 4 * 3} {
		resize(t, e, running, size)
		s.publishPositions(t.Context())
		asksNothing(t, e)
	}
	stopNode(e, back)
	n.drops(t, false)
	n.forgetsSnapshots(t)
	e, _ = bootNode(t, &n.node, n.cfg)
	asksNothing(t, e)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	if got := taskState(t, e, "t-1").title; got != n.last {
		t.Fatalf("the task reads %q, want %q", got, n.last)
	}
}
