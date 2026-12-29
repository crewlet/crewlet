package engine

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A NODE'S ROW SAYS WHERE IT STOOD after its database was replaced by one that doesn't, and no row is
// written over the last one before that was read.
//
// Mutations: say what the rows say alone; write the row where the last one couldn't be read; read every node's
// for it; ask without the row.
func TestANodesRowSaysWhereItStoodAfterItsDatabaseWasReplaced(t *testing.T) {
	t.Parallel()
	d := stageRestoredBroker(t)
	loseAlarmsOfA(t, d)
	tracker := worklet.Domain{}.Name()
	reanchorsAndOffers(t, &d.a, d.cfg)
	becomes(t, &d.a, &d.b)

	var register *refusingPositions
	e, back := bootNodeWith(t, &d.a, d.cfg, func(back *Backends) {
		register = &refusingPositions{fleetRegister: back.Fleet}
		back.Fleet = register
	})
	s := e.core.Load().log
	row := func() coord.NodePositions {
		t.Helper()
		rows, err := register.fleetRegister.Positions(t.Context())
		i := slices.IndexFunc(rows, func(row coord.NodePositions) bool { return row.NodeID == d.a.Node.ID })
		if err != nil || i < 0 {
			t.Fatalf("A has no row in %+v (%v)", rows, err)
		}
		return rows[i]
	}
	says := func(when string) {
		t.Helper()
		if at := row().Domains[tracker]; at.Generation != 0 || at.Stood.Generation != 1 || at.Stood.Seq == 0 ||
			at.Stood.StoredAt.IsZero() || !statelog.SameRecord(at.Stood.StreamCreatedAt, at.StreamCreatedAt) {
			t.Fatalf("%s A's row says generation %d and that it stood in %+v, want 0 and the record that opened 1",
				when, at.Generation, at.Stood)
		}
	}
	s.publishPositions(t.Context())
	says("booted on older rows,")

	// AS IF IT HAD JUST STARTED, on a register that doesn't answer.
	register.armed.Store(true)
	register.own.Store(true)
	s.publishing.Lock()
	s.stood = nil
	s.publishing.Unlock()
	before := row().At
	s.publishPositions(t.Context())
	if now := row().At; !now.Equal(before) {
		t.Errorf("A wrote its row at %s with the last one unread, want it left as it was at %s", now, before)
	}
	register.own.Store(false) // and still not for every node's
	s.publishPositions(t.Context())
	register.armed.Store(false)
	if now := row().At; now.Equal(before) {
		t.Error("A writes no row once its own can be read")
	}
	says("once its own can be read,")

	// AN EARLIER LOG'S PLACE OUTLIVES THE BEATS ON THIS ONE, and the verb asks about it.
	earlier := coord.StoodIn{StreamCreatedAt: row().Domains[tracker].StreamCreatedAt.Add(-time.Hour), Seq: 1_000_000,
		StoredAt: before}
	s.publishing.Lock()
	s.stood[tracker] = earlier
	s.publishing.Unlock()
	// As a start on that row and the database beside it finds both.
	s.setOwnRead(worklet.Domain{}.Stream().Name, statelog.KnownRead{By: statelog.WitnessNode, Stood: earlier})
	s.knowing.Lock()
	s.stoodBefore[tracker] = earlier
	s.knowing.Unlock()
	s.publishPositions(t.Context())
	if got := row().Domains[tracker].Stood; got.Seq != earlier.Seq || got.Generation != 0 {
		t.Errorf("A's row says it stood in %+v, want the earlier log's %+v", got, earlier)
	}
	view, err := e.ReanchorStatus(t.Context(), worklet.Domain{}.Stream().Name)
	if err != nil || !strings.Contains(view.Discarding, "had read the log that this one was built in place of up to record 1000000") {
		t.Errorf("a reanchor asks about %q (%v), want what the replaced database had read", view.Discarding, err)
	}
	stopNode(e, back)
}

// A NODE WRITES OVER A LAST ROW OF ITS OWN THAT DOESN'T DECODE, and says so once: it would stay for good, and while
// it stands no node can list the register, so no log is trimmed and no verb that asks it answers. What the row said
// is lost with it, so the node says where its rows stand.
//
// Mutation: take a row that doesn't decode for a register that doesn't answer, and it is never written again.
func TestANodeWritesOverARowOfItsOwnThatDoesNotDecode(t *testing.T) {
	logs := captureLogs(t)
	e, js := aRunningNodeWith(t, nativeCleanupCompany, Options{})
	ctx, s := t.Context(), e.core.Load().log
	mustEvict(t, e, "a record for its rows to stand at", "op-gone", "node-gone")
	s.publishPositions(ctx)
	bucket, err := js.KeyValue(ctx, "crewlet_statelog_positions")
	if err != nil {
		t.Fatalf("open the register's bucket: %v", err)
	}
	s.publishing.Lock() // the heartbeat's own beat waits
	_, err = bucket.Put(ctx, coord.PositionKey(s.nodeID), []byte(`{"domains": 7}`))
	_, unread := s.fleet.Positions(ctx)
	s.stood = nil // as if it had just started
	s.publishing.Unlock()
	if err != nil || !errors.Is(unread, coord.ErrPositionsUnreadable) || errors.Is(unread, coord.ErrUnavailable) {
		t.Fatalf("the premise: the damaged register (%v) answers %v, want a row that doesn't decode", err, unread)
	}
	s.publishPositions(ctx)
	s.publishPositions(ctx)
	row, found, err := s.fleet.PositionsOf(ctx, s.nodeID)
	at := row.Domains[worklet.Domain{}.Name()]
	if err != nil || !found || at.Seq == 0 || at.Stood.Seq != at.Seq {
		t.Errorf("the node's row is %+v (%v, %v), want it written again with where its rows stand", row, found, err)
	}
	said := 0
	for _, line := range logs.records(t) {
		if line["msg"] == "statelog_own_row_unreadable" {
			said++
		}
	}
	if said != 1 {
		t.Errorf("the log says it %d times, want once", said)
	}
}
