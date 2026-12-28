package engine

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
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
	if _, err = e.Reanchor(ctx, ask); err == nil || !strings.Contains(err.Error(), asked.Read.String()) {
		t.Fatalf("with no flag it says %v, want it to name %v", err, asked.Read)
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
	if err = fleet.PutFloor(t.Context(), coord.TrimFloor{Domain: running.domain.Name(), Floor: to, Removed: to,
		Generation: running.runner.Committed().Generation, RemovedFrom: stats.CreatedAt, At: time.Now().UTC(),
		RemovedAt: removed, LeftAt: left}); err != nil {
		t.Fatal(err)
	}
	if err = running.log.Purge(t.Context(), to); err != nil {
		t.Fatal(err)
	}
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
