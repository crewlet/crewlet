package engine

import (
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/worklet"
)

// losesItsRows takes node's replicated database away, as a lost volume does.
func losesItsRows(t *testing.T, node *config.Bootstrap) {
	t.Helper()
	for _, file := range []string{"", "-wal"} {
		if err := os.Remove(store.ReplicatedPath(node.Store.Path, "") + file); err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("lose %s's rows: %v", node.Node.ID, err)
		}
	}
}

// A NODE THAT LOST ITS DATABASE GIVES UP NO RECORD UNASKED once the only other one is gone for
// good and evicted, though that one stood in the newest generation: this node opened it and
// goes on in it, or it wrote there and is told what the reanchor would lose.
//
// Mutations: abandon the generation an evicted node's row, or its trim floor, stands at,
// whoever opened it; ask about no record of the generations a reanchor skips.
func TestANodeThatLostItsDatabaseGivesUpNothingUnasked(t *testing.T) {
	t.Parallel()
	for name, opened := range map[string]bool{"it opened the generation": true, "it only wrote there": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := stageRestoredBroker(t)
			loseAlarmsOfA(t, d)
			// A OPENS THE GENERATION, AND B TAKES ITS ROWS by the engine's own transfer.
			_, offered := reanchorsAndOffers(t, &d.a, d.cfg)
			eb := adoptsTheOffer(t, &d.b, d.cfg, offered, 1)
			waitUntil(t, 20*time.Second, "B to admit seats", hydrated(t, eb))
			retitle(t, eb, "op-b", "t-1", "on B at generation 1")
			eb.core.Load().log.publishPositions(t.Context())
			stopNode(eb, eb.backends)

			left, gone := &d.a, d.b.Node.ID
			if !opened {
				left, gone = &d.b, d.a.Node.ID
			}
			losesItsRows(t, left)
			e, _ := bootNode(t, left, d.cfg)
			running := e.core.Load().log.Domain(worklet.Domain{}.Name())
			waitUntil(t, 20*time.Second, "the empty node to stop at the reanchor", func() bool {
				return running.runner.StreamIdentity() != nil || running.runner.Stopped() != nil
			})
			if res, err := e.core.Load().gate.Evict(t.Context(), GateRequest{Node: gone,
				OpID: statelog.NewOpID(time.Now(), "lost-for-good"), By: gateOperator, Force: true}); err != nil || !res.Complete() {
				t.Fatalf("evict %s: %v (%+v)", gone, err, res)
			}
			// THE GONE ONE LEFT ITS ROW AND A TRIM FLOOR, both at the generation it stood in.
			quietRetention(t, e)
			if err := e.backends.Fleet.PutFloor(t.Context(), coord.TrimFloor{Domain: running.domain.Name(), Generation: 1,
				TrimTo: 1, Floor: 1, RemovedFrom: running.runner.StreamCreatedAt(), At: time.Now().UTC(), By: gone}); err != nil {
				t.Fatalf("publish the floor %s left: %v", gone, err)
			}
			view, err := e.ReanchorStatus(t.Context(), running.spec.Name)
			if err != nil {
				t.Fatal(err)
			}
			if !opened {
				// A STATUS THAT HAS NO TIME TO COUNT SAYS SO, never that nothing is lost.
				short, err := e.ReanchorStatusWithin(t.Context(), running.spec.Name, time.Nanosecond)
				if err != nil || short.Uncounted == "" || short.Discards != nil || view.Uncounted != "" {
					t.Fatalf("in no time the status answers %+v (%v), want it to say that it didn't count", short, err)
				}
			}
			ask := ReanchorRequest{Stream: running.spec.Name, Confirm: statelog.ConfirmationOf(view.CreatedAt), By: reanchorOperator}
			plan, err := e.Reanchor(t.Context(), ask)
			if !opened {
				if !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(err.Error(), `by "`+left.Node.ID+`"`) ||
					view.Discards == nil || view.Discards.Writer != left.Node.ID || !strings.Contains(view.Discarding, "discard flag") {
					t.Fatalf("the reanchor answers %+v, %v and the status %+v, want both to ask about %s's own records",
						plan, err, view, left.Node.ID)
				}
				ask.Discard = true
				if plan, err = e.Reanchor(t.Context(), ask); err != nil || plan.Generation != 2 || plan.Discarded == nil {
					t.Fatalf("on the word it answers %+v, %v, want generation 2 and what it gave up", plan, err)
				}
				mustEvict(t, e, "a write after the reanchor", "op-after", "node-after")
				return
			}
			if err != nil || plan.Generation != 1 || view.Discards != nil {
				t.Fatalf("the reanchor answers %+v, %v and the status %+v, want generation 1 with nothing given up", plan, err, view)
			}
			waitUntil(t, 20*time.Second, "the edit on B to be back", func() bool {
				return countRows(t, e, `SELECT COUNT(*) FROM tracker_tasks WHERE id = 't-1' AND title = 'on B at generation 1'`) == 1
			})
			mustEvict(t, e, "a write after the reanchor", "op-after", "node-after")
		})
	}
}
