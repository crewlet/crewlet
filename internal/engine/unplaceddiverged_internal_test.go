package engine

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A LOG THAT DIVERGED FROM A NODE'S ROWS STAYS DIVERGED FROM THEM once the node can't say where they are and is started again, with the
// record gone that showed it: the node's own database says so, its row tells the peers, and their writes wait for the operator.
//
// Mutations: say what the new runner found; remove what is recorded by rows that name no place; say "not diverged" where the
// database doesn't answer; take a verdict about rows that were replaced.
func TestADamagedNodeStaysDivergedOverItsRestart(t *testing.T) {
	t.Parallel()
	d := stageDivergedBroker(t)
	tracker, stream := worklet.Domain{}.Name(), worklet.Domain{}.Stream().Name
	e, back := bootNode(t, &d.a, d.cfg)
	waitUntil(t, 20*time.Second, "node A to find the divergence", e.core.Load().log.Domain(tracker).runner.Diverged)
	e.core.Load().log.publishPositions(t.Context())
	file := back.Store.ReplicatedFile()
	stopNode(e, back)
	execsOnFile(t, file, unplacesRow(stream))

	e, back = bootNode(t, &d.a, d.cfg)
	s := e.core.Load().log
	running := s.Domain(tracker)
	if running.runner.Lost() == nil {
		t.Fatal("node A started as if its row could be read")
	}
	do := func(statement string) {
		t.Helper()
		if err := back.Store.Tx(t.Context(), func(tx *sql.Tx) error {
			_, err := tx.ExecContext(t.Context(), statement)
			return err
		}); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	says := func(when string, want bool) {
		t.Helper()
		s.publishPositions(t.Context())
		row, _, err := s.fleet.PositionsOf(t.Context(), s.nodeID)
		if at := row.Domains[tracker]; err != nil || !at.Unplaced || at.LogDiverged != want {
			t.Errorf("%s node A's row says %+v (%v), want no place, and diverged %v", when, at, err, want)
		}
	}
	recorded := func(when string) {
		t.Helper()
		var rows int
		if err := back.Store.Read(t.Context(), func(tx *sql.Tx) error {
			return tx.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM statelog_diverged WHERE stream = ?`, stream).Scan(&rows)
		}); err != nil || rows != 1 {
			t.Errorf("%s node A's database has %d divergences of that log (%v), want the one it found", when, rows, err)
		}
	}
	recorded("once it has started,")
	if err := running.log.Purge(t.Context(), d.checkpoint.at.Seq+1); err != nil {
		t.Fatal(err)
	}
	says("with the record gone that showed it,", true)
	recorded("after a beat,")
	title := "refused"
	if _, err := e.native.Load().writer.UpdateTask(t.Context(), "op-refused", "t-1", "ENG",
		worklet.NoIfMatch, worklet.TaskPatch{Title: &title}, worklet.ChangeFields, nil); err == nil {
		t.Error("node A wrote to a log that its rows have no place on")
	}
	if _, err := s.logEndsOf(tracker, running.log, running.runner)(t.Context()); err != nil {
		t.Errorf("what a write asks of the log first: %v", err)
	}
	recorded("after a refused write,")

	// AS A START THAT FINDS ITS OWN DATABASE SILENT: what the last row said is all there is.
	s.knowing.Lock()
	s.stood, s.saidDiverged = nil, nil
	s.knowing.Unlock()
	do("ALTER TABLE statelog_diverged RENAME TO statelog_diverged_away")
	says("while its own database doesn't say,", true)
	do("ALTER TABLE statelog_diverged_away RENAME TO statelog_diverged")
	do("UPDATE statelog_diverged SET consumed_at = consumed_at - 60000000 WHERE stream = '" + stream + "'")
	says("with a verdict about rows that were replaced,", false)
	do("UPDATE statelog_diverged SET consumed_at = consumed_at + 60000000 WHERE stream = '" + stream + "'")
	says("with its own again,", true)
	stopNode(e, back)

	eb, _ := bootNode(t, &d.b, d.cfg)
	waitUntil(t, 20*time.Second, "node B to admit seats", hydrated(t, eb))
	eb.core.Load().log.publishPositions(t.Context())
	if err := eb.core.Load().log.Domain(tracker).runner.Truncated(); !errors.Is(err, statelog.ErrLogTruncated) {
		t.Errorf("node B's writes are held by %v, want node A's divergence", err)
	}
	_, err := eb.native.Load().writer.UpdateTask(t.Context(), "op-b-refused", "t-1", "ENG",
		worklet.NoIfMatch, worklet.TaskPatch{Title: &title}, worklet.ChangeFields, nil)
	requireTruncatedRefusal(t, err, d.a.Node.ID)
}
