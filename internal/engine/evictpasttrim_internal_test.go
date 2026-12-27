package engine

import (
	"errors"
	"fmt"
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
