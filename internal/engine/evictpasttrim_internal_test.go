package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A PEER THAT TRIMMED SINCE ITS REANCHOR CAN STILL BE EVICTED by the node it left behind, the one way on once that
// peer is gone for good: its trim's floor is at its generation, which this node's rows compare with nothing of. The
// reanchor then opens the generation after it, and writes go on beside that floor.
//
// IT CAN TAKE THAT BACK, though in a fleet of two nobody else is there to ask: B then goes no further without A's
// rows, and adopts them. A IS WAITED FOR ONCE IT IS BACK, like any node that runs: neither verb touches when an engine
// last ran there, hours ago, and its first row after its start counts from then. Counted on from before, its boxes
// would be given up the moment it stopped again.
//
// Mutations: ask the floor of that eviction too; judge the readmission at the generation of this node's rows; carry
// on when it last ran past its start.
func TestANodeLeftBehindEvictsAPeerThatTrimmed(t *testing.T) {
	t.Parallel()
	t.Run("and goes on without it", func(t *testing.T) { t.Parallel(); evictsThePeerThatTrimmed(t, false) })
	t.Run("and takes it back", func(t *testing.T) { t.Parallel(); evictsThePeerThatTrimmed(t, true) })
}

// leftBehindOneThatTrimmed is node B, up on a restored broker that A re-anchored and trimmed before it went away, with
// a snapshot of A's on offer. adjust is given B's backends before it starts.
func leftBehindOneThatTrimmed(t *testing.T, adjust func(*Backends)) (d divergedBroker, offered func(*Backends),
	e *Engine, back *Backends, tracker *runningLog) {

	t.Helper()
	d = stageRestoredBroker(t)
	loseAlarmsOfA(t, d)
	_, offered = reanchorsAndOffers(t, &d.a, d.cfg)
	ea, ba := bootNode(t, &d.a, d.cfg)
	domain := worklet.Domain{}.Name()
	waitUntil(t, 20*time.Second, "A's trim to publish its floor", func() bool {
		row, found, err := ea.backends.Fleet.Floor(t.Context(), domain)
		return err == nil && found && row.Generation == 1
	})
	stopNode(ea, ba)

	e, back = bootNodeWith(t, &d.b, d.cfg, adjust)
	tracker = e.core.Load().log.Domain(domain)
	waitUntil(t, 20*time.Second, "B to see that A went past it", func() bool {
		e.core.Load().log.publishPositions(t.Context())
		return tracker.runner.StreamIdentity() != nil
	})
	return d, offered, e, back, tracker
}

func evictsThePeerThatTrimmed(t *testing.T, takesBack bool) {
	d, offered, e, back, running := leftBehindOneThatTrimmed(t, func(*Backends) {})
	rowOfA := func(by *Engine) coord.NodePositions {
		t.Helper()
		rows, _, err := by.backends.Fleet.ReadablePositions(t.Context())
		i := slices.IndexFunc(rows, func(row coord.NodePositions) bool { return row.NodeID == d.a.Node.ID })
		if err != nil || i < 0 {
			t.Fatalf("A has no row in %+v (%v)", rows, err)
		}
		return rows[i]
	}
	silent := rowOfA(e)
	silent.LastRan = coord.StoredOn[coord.InPositions](time.Now().UTC().Add(-5 * time.Hour).Truncate(time.Second))
	if err := e.backends.Fleet.PutPositions(t.Context(), silent); err != nil {
		t.Fatal(err)
	}
	if res, err := e.core.Load().gate.Evict(t.Context(), GateRequest{Node: d.a.Node.ID,
		OpID: statelog.NewOpID(time.Now(), "gone-for-good"), By: gateOperator, Force: true}); err != nil || !res.Complete() {
		t.Fatalf("B's eviction of A = %+v, %v, want every log to hold it", res, err)
	}
	if takesBack {
		res, err := e.core.Load().gate.Readmit(t.Context(), GateRequest{Node: d.a.Node.ID,
			OpID: statelog.NewOpID(time.Now(), "back"), By: gateOperator})
		if err != nil || !res.Complete() {
			t.Fatalf("B's readmission of A = %+v, %v, want every log to hold it", res, err)
		}
		// WHAT THE OPERATOR IS TOLD, on the log it is about: what other logs say ([ReanchorView.Splitting]) isn't
		// sure to be there, since B's rows may hold nothing of one that A re-anchored too.
		adopt := fmt.Sprintf("%q has re-anchored it past this node. Adopt its snapshot instead", d.a.Node.ID)
		view, err := e.ReanchorStatus(t.Context(), running.spec.Name)
		if err != nil || view.Case != "" || !strings.Contains(view.Refusal, adopt) {
			t.Fatalf("with A back the status on B says case %q, refused with %q (%v), want none, and %q",
				view.Case, view.Refusal, err, adopt)
		}
		plan, err := e.Reanchor(t.Context(), ReanchorRequest{Stream: running.spec.Name, By: reanchorOperator,
			Confirm: statelog.ConfirmationOf(view.CreatedAt), Force: true, Discard: true})
		if !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(toldOrError(err), adopt) {
			t.Fatalf("with A back a reanchor on B = %+v, %v, want it refused with %q", plan, err, adopt)
		}
		if at := rowOfA(e); at.Ran() != silent.LastRan {
			t.Errorf("evicted and taken back, A last ran at %v by its row, want %v as before", at.Ran(), silent.LastRan)
		}
		stopNode(e, back)
		ea, ba := bootNode(t, &d.a, d.cfg)
		ea.startOver() // while it starts, its row says what it said before
		waitUntil(t, 20*time.Second, "A's row to say that an engine runs there", func() bool {
			row := rowOfA(ea)
			return row.LastRan.IsZero() && silent.LastRan.Before(row.Ran())
		})
		stopNode(ea, ba)
		adoptsTheOffer(t, &d.b, d.cfg, offered, 1)
		return
	}
	view, err := e.ReanchorStatus(t.Context(), running.spec.Name)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := e.Reanchor(t.Context(), ReanchorRequest{Stream: running.spec.Name, By: reanchorOperator,
		Confirm: statelog.ConfirmationOf(view.CreatedAt)})
	if err != nil || plan.Generation != 2 {
		t.Fatalf("the reanchor past A = %+v, %v, want generation 2", plan, err)
	}
	mustEvict(t, e, "a write after the reanchor", "op-after", "node-after")
}

// statedFloorFleet is a coordination store that answers with the floor it is given for that one's log, once it is.
type statedFloorFleet struct {
	wrappedFleet
	stated atomic.Pointer[coord.TrimFloor]
}

func (f *statedFloorFleet) Floor(ctx context.Context, domain string) (coord.TrimFloor, bool, error) {
	if stated := f.stated.Load(); stated != nil && stated.Domain == domain {
		return *stated, true, nil
	}
	return f.wrappedFleet.Floor(ctx, domain)
}

// BELOW A TRIM'S FLOOR EACH VERB ANSWERS a node that a peer re-anchored past. The log holds an eviction of that peer and
// its readmission, so an eviction still counts: the status and the reanchor name it, and it is the way on.
//
// Mutations: ask the case itself who can be evicted, which never answers; say that none can be.
func TestEveryVerbAnswersANodeLeftBehindBelowTheFloor(t *testing.T) {
	t.Parallel()
	fleet := &statedFloorFleet{}
	d, _, e, _, running := leftBehindOneThatTrimmed(t, func(b *Backends) {
		fleet.wrappedFleet = b.Fleet
		b.Fleet = fleet
	})
	gate := func(what string, takes func(context.Context, GateRequest) (GateResult, error)) {
		t.Helper()
		if res, err := takes(t.Context(), GateRequest{Node: d.a.Node.ID, OpID: statelog.NewOpID(time.Now(), what),
			By: gateOperator, Force: true}); err != nil || !res.Complete() {
			t.Fatalf("%s of A = %+v, %v, want every log to hold it", what, res, err)
		}
	}
	gates := e.core.Load().gate
	gate("the first eviction", gates.Evict)
	gate("the readmission", gates.Readmit)

	stats, err := running.log.Stats(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	at := running.runner.Committed()
	fleet.stated.Store(&coord.TrimFloor{Domain: running.domain.Name(), Generation: at.Generation, TrimTo: at.Seq + 1,
		Floor: at.Seq + 2, RemovedFrom: stats.CreatedAt})

	evict := fmt.Sprintf("retention evict %s -confirm %s", d.a.Node.ID, d.a.Node.ID)
	view, err := e.ReanchorStatus(t.Context(), running.spec.Name)
	if err != nil || view.Case != "" || !strings.Contains(view.Refusal, evict) ||
		!strings.Contains(view.Refusal, "the log still holds an earlier eviction or readmission of it") {
		t.Fatalf("the status says case %q, refused with %q (%v), want the eviction of A named, and why it counts",
			view.Case, view.Refusal, err)
	}
	asked := ReanchorRequest{Stream: running.spec.Name, By: reanchorOperator,
		Confirm: statelog.ConfirmationOf(view.CreatedAt)}
	forced := asked
	forced.Force, forced.Discard = true, true
	if plan, err := e.Reanchor(t.Context(), forced); !errors.Is(err, statelog.ErrReanchorRefused) ||
		!strings.Contains(toldOrError(err), evict) {
		t.Fatalf("a reanchor with both flags = %+v, %v, want it refused, and the eviction of A named", plan, err)
	}
	gate("the second eviction", gates.Evict)
	if plan, err := e.Reanchor(t.Context(), asked); err != nil || plan.Generation != 2 {
		t.Fatalf("the reanchor past A = %+v, %v, want generation 2", plan, err)
	}
}
