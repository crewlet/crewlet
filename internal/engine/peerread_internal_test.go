package engine

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/worklet"
)

// WHAT ANOTHER NODE HAD READ IS ASKED ABOUT BEFORE A REANCHOR HERE, though that one's rows are gone and these end past the
// log: it asks its own operator, has a snapshot that reaches further, and the reanchor would end both unanswered. The status
// says so without a flag, no node is called the furthest, and only the force flag goes on. Where these rows hold the very
// record that the other had read, nothing is lost and nobody is asked.
//
// Mutations: pass over a node whose database can't say where its rows are; weigh the other node by where its rows stand alone; call the peer's rows the furthest; ask though these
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

			p, pBack := bootNode(t, &n.aged, n.cfg)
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
				listed := 0
				for _, row := range d.LostRecords {
					if row.NodeID != n.node.Node.ID && row.NodeID != n.aged.Node.ID {
						continue // the register came back with the copy, and so did the row of who wrote that
					}
					if d.Domain == tracker {
						listed++
					}
					want := statelog.RowsReach{NodeID: row.NodeID, Seq: row.Seq, Rows: statelog.RowsWithin, Read: read}
					if row.NodeID == n.aged.Node.ID {
						want.Rows, want.Read, want.Furthest = statelog.RowsPastEnd, 0, readsAll
					}
					if d.Domain == tracker && row != want {
						t.Errorf("the table says %+v, want %+v", row, want)
					}
				}
				if d.Domain == tracker && listed != 2 {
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
			for _, want := range []string{n.node.Node.ID + " had read " + stream, fmt.Sprintf("record %d of generation 0", read),
				"newest snapshot reads up to", "look there FIRST", "force flag"} {
				if !strings.Contains(view.ReadElsewhere, want) || !strings.Contains(said, want) {
					t.Errorf("neither may leave out %q: the status says\n%s\nand the refusal\n%s", want, view.ReadElsewhere, said)
				}
			}

			// STOPPED WITH A DAMAGED DATABASE IT'S ASKED ABOUT ALIKE, by all that its row says then.
			row, _, err := pBack.Fleet.PositionsOf(t.Context(), n.node.Node.ID)
			if err != nil {
				t.Fatal(err)
			}
			was := row.Domains[tracker]
			row.Domains[tracker] = coord.DomainPosition{Unplaced: true, Stood: was.Stood, SnapshotSeq: was.SnapshotSeq, SnapshotGeneration: was.SnapshotGeneration,
				SnapshotAt: was.SnapshotAt}
			if err = pBack.Fleet.PutPositions(t.Context(), row); err != nil {
				t.Fatal(err)
			}
			_, err = p.Reanchor(t.Context(), ask)
			if damaged, _ := statelog.Tell(err); !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(damaged, fmt.Sprintf("%s reached %d", n.node.Node.ID, read)) ||
				!strings.Contains(damaged, fmt.Sprintf("the database of %q can't say where its rows are", n.node.Node.ID)) || !strings.Contains(damaged, "force flag") {
				t.Errorf("past what a stopped node with a damaged database had read = %v, want that it may hold it, and what comes first there", err)
			}
			ask.Force = true
			plan, err := p.Reanchor(t.Context(), ask)
			if err != nil || len(plan.GivenUp) != 1 || plan.GivenUp[0].Node != n.node.Node.ID || plan.GivenUp[0].Seq != read {
				t.Errorf("forced it gives up %+v (%v), want what %s had read up to %d", plan.GivenUp, err, n.node.Node.ID, read)
			}
		})
	}
}

// ONE NODE'S ANSWER ENDS THE QUESTION OF ANOTHER that lost its database too: it takes the answered rows by itself,
// though a node that asks takes no other snapshot, serves the log again, and asks no more, neither now nor started again.
//
// Mutations: call a record still lost to rows of a later generation; request no snapshot while the question is open.
func TestAnAnswerEndsTheQuestionOfANodeThatTakesItsRows(t *testing.T) {
	t.Parallel()
	stream, tracker := worklet.Domain{}.Stream().Name, worklet.Domain{}.Name()
	for name, asking := range map[string]bool{"on offer as it starts": false, "offered while it asks": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, n, older := t.Context(), beforeACopy(t), filepath.Join(t.TempDir(), "older")
			if err := os.CopyFS(older, os.DirFS(filepath.Dir(n.aged.Store.Path))); err != nil {
				t.Fatal(err)
			}
			n.readsOn(t)
			n.aged.Stream = n.node.Stream
			p, back := bootNode(t, &n.aged, n.cfg)
			waitUntil(t, 20*time.Second, "the peer to admit seats", hydrated(t, p))
			waitApplied(t, p.core.Load().log.Domain(tracker))
			stopNode(p, back)

			// BOTH LOSE THEIR DATABASES, and the peer has an older one put back, or none.
			n.brokerBack(t)
			n.aged.Stream = n.node.Stream
			n.drops(t, false)
			replicated := store.ReplicatedPath(n.aged.Store.Path, n.aged.Store.ReplicatedPath)
			n.removes(t, replicated)
			if asking {
				found, err := filepath.Glob(filepath.Join(older, filepath.Base(replicated)+"*"))
				if err != nil || len(found) == 0 {
					t.Fatalf("no older rows of the peer (%v)", err)
				}
				for _, file := range found {
					if err := copyFile(filepath.Join(filepath.Dir(replicated), filepath.Base(file)), file); err != nil {
						t.Fatal(err)
					}
				}
			}
			p, back = bootNode(t, &n.aged, n.cfg)
			refusesTheTracker(t, p)
			if p.core.Load().log.Domain(tracker).runner.LostRead() == nil {
				t.Fatal("the peer asks nothing, so nothing was staged")
			}
			stopNode(p, back)

			e, back := bootNode(t, &n.node, n.cfg)
			goesOnWithoutTheFirst(t, e)
			view, err := e.ReanchorStatus(ctx, stream)
			if err != nil {
				t.Fatal(err)
			}
			ask := ReanchorRequest{Stream: stream, By: reanchorOperator, Discard: true, Confirm: statelog.ConfirmationOf(view.CreatedAt)}
			if plan, err := e.Reanchor(ctx, ask); err != nil || plan.Case != statelog.ReanchorLost {
				t.Fatalf("the answer = %+v (%v), want case %s with the discard flag alone", plan, err, statelog.ReanchorLost)
			}
			waitUntil(t, 20*time.Second, "the answered node to admit seats", hydrated(t, e))
			retitle(t, e, "op-answered", "t-1", "written since the answer")
			e.core.Load().log.publishPositions(ctx)
			answered := trackerStands(e).Generation
			offered := snapshotOf(t, e, n.node.Node.ID)
			stopNode(e, back)

			if asking {
				p, back = bootNode(t, &n.aged, n.cfg)
				if p.core.Load().log.Domain(tracker).runner.LostRead() == nil {
					t.Fatal("the peer asks nothing before it was offered the answered rows")
				}
				offered(back)
			} else {
				p, back = bootNodeWith(t, &n.aged, n.cfg, offered)
			}
			s := p.core.Load().log
			waitUntil(t, 60*time.Second, "the peer to take the answered rows and ask no more", func() bool {
				s.rejoinMu.Lock()
				s.rejoinAfter = time.Time{} // it asks the fleet at each beat
				s.rejoinMu.Unlock()
				s.publishPositions(ctx)
				running := s.Domain(tracker)
				return running != nil && running.runner.Committed().Generation == answered && running.runner.LostRead() == nil
			})
			waitUntil(t, 20*time.Second, "the peer to admit seats again", hydrated(t, p))
			if title := taskState(t, p, "t-1").title; title != "written since the answer" {
				t.Fatalf("the peer reads %q, want what the answered node wrote", title)
			}
			retitle(t, p, "op-taken", "t-1", "written by the peer")
			s.publishPositions(ctx)
			known, err := statelog.ReadTo(ctx, s.db)
			if word := known[stream]; err != nil || word.Asked || word.Stood.Generation != answered {
				t.Fatalf("the peer's own database says %+v (%v), want no question and generation %d", word, err, answered)
			}
			if plan, err := p.Reanchor(ctx, ask); !errors.Is(err, statelog.ErrReanchorRefused) {
				t.Fatalf("the peer is let open another generation: %+v (%v)", plan, err)
			}
			stopNode(p, back)
			p, _ = bootNode(t, &n.aged, n.cfg)
			asksNothing(t, p)
			if at := trackerStands(p); at.Generation != answered {
				t.Fatalf("started again, the peer stands at %s, want generation %d", at, answered)
			}
		})
	}
}
