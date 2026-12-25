package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A PEER THAT TRIMMED SINCE ITS REANCHOR CAN STILL BE EVICTED by the node it left behind, which is
// the one way on once that peer is gone for good: its trim leaves a floor at its generation,
// within moments of its start, that this node's rows compare with nothing of. The reanchor then
// opens the generation after it, and writes go on beside that floor.
//
// IT CAN TAKE THAT BACK: A's position and that floor are both of A's generation, whatever this
// node's rows are at, and in a fleet of two nobody else is there to ask. A counts again then:
// B goes no further without A's rows, and adopts them.
//
// Mutations: ask the floor of that eviction too; judge the readmission at the generation of this
// node's rows.
func TestANodeLeftBehindEvictsAPeerThatTrimmed(t *testing.T) {
	t.Parallel()
	t.Run("and goes on without it", func(t *testing.T) { t.Parallel(); evictsThePeerThatTrimmed(t, false) })
	t.Run("and takes it back", func(t *testing.T) { t.Parallel(); evictsThePeerThatTrimmed(t, true) })
}

func evictsThePeerThatTrimmed(t *testing.T, takesBack bool) {
	d := stageRestoredBroker(t)
	loseAlarmsOfA(t, d)
	_, offered := reanchorsAndOffers(t, &d.a, d.cfg)
	ea, ba := bootNode(t, &d.a, d.cfg)
	domain := worklet.Domain{}.Name()
	waitUntil(t, 20*time.Second, "A's trim to publish its floor", func() bool {
		row, found, err := ea.backends.Fleet.Floor(t.Context(), domain)
		return err == nil && found && row.Generation == 1
	})
	stopNode(ea, ba)

	e, back := bootNode(t, &d.b, d.cfg)
	running := e.core.Load().log.Domain(domain)
	waitUntil(t, 20*time.Second, "B to see that A went past it", func() bool {
		e.core.Load().log.publishPositions(t.Context())
		return running.runner.StreamIdentity() != nil
	})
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
		view, err := e.ReanchorStatus(t.Context(), running.spec.Name)
		if err != nil || !strings.Contains(view.Splitting, d.a.Node.ID) {
			t.Fatalf("with A back a reanchor on B is refused with %q (%v), want it to name A", view.Splitting, err)
		}
		stopNode(e, back)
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
