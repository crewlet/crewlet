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

// WHAT ANOTHER NODE HAD READ IS ASKED ABOUT BEFORE A REANCHOR HERE, though that one's rows are gone and these end past the
// log: it asks its own operator, has a snapshot that reaches further, and the reanchor would end both unanswered. The status
// says so without a flag, no node is called the furthest, and only the force flag goes on. Where these rows hold the very
// record that the other had read, nothing is lost and nobody is asked.
//
// Mutations: weigh the other node by where its rows stand alone; call the peer's rows the furthest; ask though these
// rows went through that record.
func TestAReanchorAsksWhatAnotherNodeHadRead(t *testing.T) {
	t.Parallel()
	stream, tracker := worklet.Domain{}.Stream().Name, worklet.Domain{}.Name()
	for name, readsAll := range map[string]bool{"past the log and short of it": false, "past it": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := beforeACopy(t)
			peerReads := func() {
				n.aged.Stream = n.node.Stream
				p, back := bootNode(t, &n.aged, n.cfg)
				waitUntil(t, 20*time.Second, "the peer to admit seats", hydrated(t, p))
				waitApplied(t, p.core.Load().log.Domain(tracker))
				stopNode(p, back)
			}
			e, back := bootNode(t, &n.node, n.cfg)
			waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
			for i := range 2 {
				retitle(t, e, fmt.Sprintf("op-both-%d", i), "t-1", fmt.Sprintf("both read this %d", i))
			}
			stopNode(e, back)
			if !readsAll {
				peerReads()
			}
			n.readsOn(t)
			if readsAll {
				peerReads()
			}
			n.brokerBack(t)
			n.aged.Stream = n.node.Stream
			n.drops(t, false)
			e, back = bootNode(t, &n.node, n.cfg)
			refusesTheTracker(t, e)
			s := e.core.Load().log
			read := s.Domain(tracker).runner.LostRead().Read.Seq
			s.publishPositions(t.Context())
			stopNode(e, back)

			p, _ := bootNode(t, &n.aged, n.cfg)
			ps := p.core.Load().log
			running := ps.Domain(tracker)
			waitUntil(t, 20*time.Second, "the peer to find its rows past the log", func() bool {
				ps.publishPositions(t.Context())
				return running.runner.StreamIdentity() != nil
			})
			reach := running.runner.Committed().Seq
			if reach >= read != readsAll {
				t.Fatalf("the peer's rows reach %d and the node had read %d, which isn't this case", reach, read)
			}
			report, runs := p.RetentionReport(t.Context())
			if !runs {
				t.Fatal("the peer has no report on its logs")
			}
			for _, d := range report.Domains {
				for _, row := range d.LostRecords {
					want := statelog.RowsReach{NodeID: row.NodeID, Seq: row.Seq, Rows: statelog.RowsWithin, Read: read}
					if row.NodeID == n.aged.Node.ID {
						want.Rows, want.Read, want.Furthest = statelog.RowsPastEnd, 0, readsAll
					}
					if d.Domain == tracker && row != want {
						t.Errorf("the table says %+v, want %+v", row, want)
					}
				}
				if d.Domain == tracker && len(d.LostRecords) != 2 {
					t.Errorf("the table lists %+v, want both nodes", d.LostRecords)
				}
			}
			view, err := p.ReanchorStatus(t.Context(), stream)
			if err != nil || view.Case != statelog.ReanchorRestored {
				t.Fatalf("the status says case %q (%v), want %s", view.Case, err, statelog.ReanchorRestored)
			}
			ask := ReanchorRequest{Stream: stream, By: reanchorOperator, Discard: true, Confirm: statelog.ConfirmationOf(view.CreatedAt)}
			if readsAll {
				if view.ReadElsewhere != "" {
					t.Errorf("these rows hold all of it, and the status says %s", view.ReadElsewhere)
				}
				if plan, err := p.Reanchor(t.Context(), ask); err != nil || len(plan.GivenUp) != 0 {
					t.Errorf("the reanchor gives up %+v (%v), want nothing and no question", plan.GivenUp, err)
				}
				return
			}
			_, err = p.Reanchor(t.Context(), ask)
			said, _ := statelog.Tell(err)
			if !errors.Is(err, statelog.ErrReanchorRefused) {
				t.Fatalf("the reanchor past what another node had read = %v, want it refused", err)
			}
			for _, want := range []string{n.node.Node.ID + " had read " + stream, fmt.Sprintf("sequence %d", read),
				"newest snapshot reads up to", "look there FIRST", "force flag"} {
				if !strings.Contains(view.ReadElsewhere, want) || !strings.Contains(said, want) {
					t.Errorf("neither may leave out %q: the status says\n%s\nand the refusal\n%s", want, view.ReadElsewhere, said)
				}
			}
			ask.Force = true
			plan, err := p.Reanchor(t.Context(), ask)
			if err != nil || len(plan.GivenUp) != 1 || plan.GivenUp[0].Node != n.node.Node.ID || plan.GivenUp[0].Seq != read {
				t.Errorf("forced it gives up %+v (%v), want what %s had read up to %d", plan.GivenUp, err, n.node.Node.ID, read)
			}
		})
	}
}
