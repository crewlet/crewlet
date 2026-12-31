package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A RESTORED REANCHOR OVER RECORDS WRITTEN AFTER THE RESTORE ASKS THE OPERATOR.
//
// Followed from its end, the log's records node B wrote after the restore are
// applied on no node. The status names the newest of them (B's last edit), the
// transition refuses without the operator's word and moves nothing, and with
// it node A keeps its rows, B's edits are discarded, and the generation record
// says so.
func TestARestoredReanchorOverRecordsWrittenAfterTheRestoreAsksTheOperator(t *testing.T) {
	t.Parallel()
	d := stageDivergedBroker(t)
	e, _ := bootNode(t, &d.a, d.cfg)
	stream := worklet.Domain{}.Stream().Name
	running := e.core.Load().log.Domain(worklet.Domain{}.Name())

	view, err := e.ReanchorStatus(t.Context(), stream)
	if err != nil {
		t.Fatalf("ReanchorStatus: %v", err)
	}
	if view.Case != statelog.ReanchorRestored || view.Cursor != d.end {
		t.Fatalf("ReanchorStatus names the %q case at %d, want restored at %d",
			view.Case, view.Cursor, d.end)
	}
	newest := fmt.Sprintf("op-b-%d", d.written)
	if view.Discards == nil || view.Discards.Writer != d.b.Node.ID ||
		!strings.Contains(view.Discards.OpID, newest) || view.Discarding == "" {
		t.Fatalf("ReanchorStatus names %+v as discarded, want node B's %s", view.Discards, newest)
	}
	if view.LeavesOut == "" || view.GivesBack != "" {
		t.Errorf("the status says %q and %q, want that later records may go too and nothing of anybody's access",
			view.LeavesOut, view.GivesBack)
	}

	// REFUSED WITHOUT THE OPERATOR'S WORD, and nothing moved.
	_, err = e.Reanchor(t.Context(), ReanchorRequest{
		Stream: stream, Confirm: statelog.ConfirmationOf(view.CreatedAt), By: reanchorOperator,
	})
	if !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(err.Error(), "discard") {
		t.Fatalf("Reanchor without -discard = %v, want the refusal naming it", err)
	}
	if got := readCursorRow(t, e, worklet.Domain{}.Name()); got.at != d.checkpoint.at {
		t.Fatalf("a refused reanchor moved the checkpoint to %s", got.at)
	}

	// WITH IT, A KEEPS ITS ROWS.
	plan, err := e.Reanchor(t.Context(), ReanchorRequest{
		Stream: stream, Confirm: statelog.ConfirmationOf(view.CreatedAt), By: reanchorOperator,
		Discard: true,
	})
	if err != nil {
		t.Fatalf("Reanchor with -discard: %v", err)
	}
	if plan.Case != statelog.ReanchorRestored || plan.Cursor != d.end || plan.Discarded == nil ||
		plan.Discarded.Seq != view.Discards.Seq {
		t.Fatalf("reanchored as %+v, want the restored case at %d naming what it "+
			"discarded", plan, d.end)
	}
	waitUntil(t, 10*time.Second, "the tracker to resume in the new generation", func() bool {
		return running.runner.StreamIdentity() == nil &&
			running.runner.Committed().Generation == plan.Generation &&
			running.runner.Committed().Seq > plan.Cursor
	})
	if got := taskState(t, e, "t-1"); got != d.before {
		t.Fatalf("the task is %+v after the reanchor, want A's own %+v — B's edits "+
			"were the ones discarded", got, d.before)
	}
	waitUntil(t, 10*time.Second, "the generation record to say what it discarded", func() bool {
		return countRows(t, e, "SELECT COUNT(*) FROM tracker_log_generations "+
			"WHERE generation = ? AND reason LIKE ?", plan.Generation, "%discarded%") == 1
	})
	res := mustApply(t, e, "an edit after the reanchor", func() (worklet.WriteResult, error) {
		title := "after the reanchor"
		return e.native.Load().writer.UpdateTask(t.Context(), "op-a-after", "t-1", "ENG",
			worklet.NoIfMatch, worklet.TaskPatch{Title: &title}, worklet.ChangeFields, nil)
	})
	if res.Position.Generation != plan.Generation {
		t.Fatalf("the edit landed at %s, want generation %d", res.Position, plan.Generation)
	}
}

// A SECOND RESTORE TAKES NOTHING FROM WHAT THE ROWS HOLD.
//
// The broker is restored, A re-anchors, and the broker is restored again from the same
// copy, so the log ends at records A consumed a generation ago. With nothing written
// since, the second reanchor discards nothing and asks for no word: refused over A's own
// record, the operator is told to give up A's rows to keep it. A record node B wrote
// since is still named.
func TestASecondRestoredReanchorNamesNoRecordTheRowsHold(t *testing.T) {
	t.Parallel()
	for name, written := range map[string]bool{"nothing written since": false, "a record written since": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := stageRestoredBroker(t)
			again, other := d.a, d.b
			restoreBroker(t, d.a.Stream.StoreDir, &again, &other)
			stream := worklet.Domain{}.Stream().Name
			reanchor := func(e *Engine) (*statelog.TailRecord, error) {
				t.Helper()
				view, err := e.ReanchorStatus(t.Context(), stream)
				if err != nil {
					t.Fatalf("ReanchorStatus: %v", err)
				}
				plan, err := e.Reanchor(t.Context(), ReanchorRequest{
					Stream: stream, Confirm: statelog.ConfirmationOf(view.CreatedAt), By: reanchorOperator,
				})
				if err != nil {
					return view.Discards, err
				}
				running := e.core.Load().log.Domain(worklet.Domain{}.Name())
				waitUntil(t, 10*time.Second, "the tracker to resume in the new generation", func() bool {
					at := running.runner.Committed()
					return running.runner.StreamIdentity() == nil && at.Generation == plan.Generation && at.Seq > plan.Cursor
				})
				return view.Discards, nil
			}

			e, back := bootNode(t, &d.a, d.cfg)
			if named, err := reanchor(e); err != nil || named != nil {
				t.Fatalf("the first reanchor = %v, naming %v", err, named)
			}
			mustApply(t, e, "an edit after the first reanchor", func() (worklet.WriteResult, error) {
				title := "after the first reanchor"
				return e.native.Load().writer.UpdateTask(t.Context(), "op-a-between", "t-1", "ENG",
					worklet.NoIfMatch, worklet.TaskPatch{Title: &title}, worklet.ChangeFields, nil)
			})
			kept := taskState(t, e, "t-1")
			e.Stop(context.Background())
			back.Close(context.Background())

			if written {
				eb, backB := bootNode(t, &other, d.cfg)
				waitUntil(t, 20*time.Second, "node B to admit seats", hydrated(t, eb))
				mustApply(t, eb, "B's write after the second restore", func() (worklet.WriteResult, error) {
					title := "written after the second restore"
					return eb.native.Load().writer.UpdateTask(t.Context(), "op-b-since", "t-1", "ENG",
						worklet.NoIfMatch, worklet.TaskPatch{Title: &title}, worklet.ChangeFields, nil)
				})
				eb.Stop(context.Background())
				backB.Close(context.Background())
			}

			e, _ = bootNode(t, &again, d.cfg)
			named, err := reanchor(e)
			switch {
			case written && (named == nil || named.Writer != d.b.Node.ID ||
				!strings.Contains(named.OpID, "op-b-since") || !errors.Is(err, statelog.ErrReanchorRefused)):
				t.Fatalf("the second reanchor = %v, naming %v, want it refused over node B's op-b-since", err, named)
			case !written && (named != nil || err != nil):
				t.Fatalf("the second reanchor = %v, naming %v as a record the rows lack", err, named)
			}
			if got := taskState(t, e, "t-1"); got != kept {
				t.Fatalf("the task is %+v after the second restore, want A's own %+v", got, kept)
			}
		})
	}
}

// appendOwnGeneration appends node A's own record opening the tracker's next
// generation exactly as a reanchor would, and nothing else (what an attempt
// that failed after its append leaves), and answers its sequence.
func appendOwnGeneration(t *testing.T, e *Engine) uint64 {
	t.Helper()
	running := e.core.Load().log.Domain(worklet.Domain{}.Name())
	in, err := e.reanchorInputs(t.Context(), running)
	if err != nil {
		t.Fatalf("reanchorInputs: %v", err)
	}
	gen := max(in.Generation, in.Abandoned) + 1
	record, keeps, err := worklet.GenerationRecord{}.GenerationRecord(statelog.GenerationFacts{
		Generation: gen, Case: statelog.ReanchorRestored, Inputs: in,
		By: "ops-1", Writer: e.core.Load().nodeID, At: time.Now().UTC(),
	})
	if err != nil || !keeps {
		t.Fatalf("encode the generation record: (%v, %v)", keeps, err)
	}
	zero := uint64(0)
	seq, _, err := running.log.Append(t.Context(),
		worklet.Domain{}.Stream().SubjectPrefix+"."+record.Subject.String(),
		record.OpID, &zero, running.signer.Seal(record.Payload))
	if err != nil {
		t.Fatalf("append the first attempt's generation record: %v", err)
	}
	return seq
}

// A RE-RUN OF A RESTORED REANCHOR THAT FAILED AFTER ITS APPEND FINISHES.
//
// The first attempt's generation record is on the log and nothing else moved.
// The re-run reads the log's end after that record, so its walk for records
// written after the restore, and its checkpoint, stop one below the node's own
// record: otherwise the walk refuses naming that record, hiding every real one
// beneath it, and a discard puts the checkpoint above it, applied nowhere.
// With nothing written after the restore the re-run just finishes; over node
// B's records it names B's, and with the discard the resumed applier applies
// the generation record first.
func TestARerunOfARestoredReanchorThatFailedAfterItsAppendFinishes(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		stage func(t *testing.T) divergedBroker
		// discards is whether node B's writes are below the record.
		discards bool
	}{
		{"nothing written after the restore", stageRestoredBroker, false},
		{"the log written past this node's rows", stageDivergedBroker, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d := c.stage(t)
			e, _ := bootNode(t, &d.a, d.cfg)
			stream := worklet.Domain{}.Stream().Name
			running := e.core.Load().log.Domain(worklet.Domain{}.Name())
			opened := appendOwnGeneration(t, e)

			view, err := e.ReanchorStatus(t.Context(), stream)
			if err != nil {
				t.Fatalf("ReanchorStatus: %v", err)
			}
			if view.Case != statelog.ReanchorRestored || view.Cursor != opened-1 {
				t.Fatalf("the re-run's status names the %q case at %d, want restored "+
					"at %d, one below its own record at %d", view.Case, view.Cursor,
					opened-1, opened)
			}
			switch {
			case !c.discards && view.Discards != nil:
				t.Fatalf("the re-run would discard %+v — its own generation record "+
					"is not a record written after the restore", view.Discards)
			case c.discards && (view.Discards == nil || view.Discards.Writer != d.b.Node.ID):
				t.Fatalf("the re-run would discard %+v, want node B's newest record "+
					"— the one its own record hid", view.Discards)
			}
			req := ReanchorRequest{Stream: stream,
				Confirm: statelog.ConfirmationOf(view.CreatedAt), By: reanchorOperator}
			if c.discards {
				if _, err := e.Reanchor(t.Context(), req); !errors.Is(err,
					statelog.ErrReanchorRefused) || !strings.Contains(err.Error(), d.b.Node.ID) {
					t.Fatalf("the re-run without -discard = %v, want the refusal naming "+
						"node B's record", err)
				}
				req.Discard = true
			}
			plan, err := e.Reanchor(t.Context(), req)
			if err != nil {
				t.Fatalf("the re-run: %v", err)
			}
			if plan.Cursor != opened-1 {
				t.Fatalf("the re-run's checkpoint is at %d, want %d — at the end it "+
					"read, its own record at %d is applied nowhere", plan.Cursor,
					opened-1, opened)
			}
			waitUntil(t, 10*time.Second, "the tracker to apply its own generation record", func() bool {
				return countRows(t, e, "SELECT COUNT(*) FROM tracker_log_generations "+
					"WHERE generation = ?", plan.Generation) == 1
			})
			if got := taskState(t, e, "t-1"); got != d.before {
				t.Fatalf("the task is %+v after the re-run, want A's own %+v", got, d.before)
			}
			if running.runner.StreamIdentity() != nil {
				t.Fatalf("the tracker still refuses after the re-run: %v",
					running.runner.StreamIdentity())
			}
		})
	}
}
