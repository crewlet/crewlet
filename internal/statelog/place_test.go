package statelog_test

import (
	"database/sql"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/statelog"
)

// A RUNNER STANDS WHERE THE FILE IT IS GIVEN DOES, WITH ALL THAT FILE SAYS: its checkpoint, back
// as well as forward, the record it holds back, and the beginning of a log it has nothing of. A
// place taken without the held record would have a write told that its record was passed by and
// left no row.
//
// Mutation: leave the deferral to the loop's own load, or a missing checkpoint as it was.
func TestARunnerTakesItsPlaceFromTheFileItIsGiven(t *testing.T) {
	t.Parallel()
	ahead := newApplyHarness(t, probeDomain{})
	for seq := uint64(1); seq <= 3; seq++ {
		ahead.fetch.offer(seq, env(seq, "edit", "a", "op-"+string(rune('0'+seq)), nil))
	}
	if err := ahead.run(3); err != nil {
		t.Fatal(err)
	}
	donor := newApplyHarness(t, probeDomain{})
	donor.fetch.offer(1, env(1, "edit", "a", "op-1", nil))
	donor.fetch.offer(2, env(2, "edit", "b", "op-2", needsLater))
	if err := donor.run(2); err != nil {
		t.Fatal(err)
	}
	if got := ahead.runner.Reached().Seq; got != 3 {
		t.Fatalf("beforehand the node reaches %d, want 3", got)
	}

	take := func(from *applyHarness) {
		t.Helper()
		if err := statelog.TakePlaces(t.Context(), from.estate.Reader(), []*statelog.Runner{ahead.runner}); err != nil {
			t.Fatal(err)
		}
	}
	take(donor)
	held, holds := ahead.runner.Deferred()
	if at := ahead.runner.Reached(); at != donor.runner.Reached() || ahead.runner.Committed() != at || !holds || held.Position.Seq != 2 {
		t.Errorf("on the donor's file it stands at %s, committed %s, holding %+v (%v), want %s and the record at 2 held",
			at, ahead.runner.Committed(), held, holds, donor.runner.Reached())
	}
	take(newApplyHarness(t, probeDomain{}))
	if at := ahead.runner.Reached(); !at.IsZero() || at.Stream != probeStream {
		t.Errorf("on a file with nothing of the log it stands at %s, want its beginning", at)
	}
	if _, holds := ahead.runner.Deferred(); holds {
		t.Error("it still holds back the last file's record")
	}
}

// A FILE THAT CAN'T SAY WHERE ONE LOG STANDS MOVES NO RUNNER, the ones it could speak of included.
//
// Mutation: move each runner as its place is read.
func TestAFileThatCannotSayMovesNoRunner(t *testing.T) {
	t.Parallel()
	h := newApplyHarness(t, probeDomain{})
	h.fetch.offer(1, env(1, "edit", "a", "op-1", nil))
	if err := h.run(1); err != nil {
		t.Fatal(err)
	}
	other := newApplyHarness(t, otherLog{})
	file := newApplyHarness(t, probeDomain{})
	if err := file.estate.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `INSERT INTO statelog_cursor (stream, generation, seq, stream_created_at, updated_at)
			VALUES ('OTHER_LOG', 'unreadable', 1, 0, 0)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	before := h.runner.Reached()
	err := statelog.TakePlaces(t.Context(), file.estate.Reader(), []*statelog.Runner{h.runner, other.runner})
	if err == nil || !strings.Contains(err.Error(), "OTHER_LOG") || h.runner.Reached() != before {
		t.Fatalf("= %v, and the first stands at %s, want an error naming the log and it still at %s", err, h.runner.Reached(), before)
	}
}

// otherLog is the probe domain on a log of its own.
type otherLog struct{ probeDomain }

func (otherLog) Stream() statelog.StreamSpec {
	spec := probeDomain{}.Stream()
	spec.Name = "OTHER_LOG"
	return spec
}
