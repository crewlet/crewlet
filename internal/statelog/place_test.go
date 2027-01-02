package statelog_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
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

// A FILE THAT CAN'T SAY WHERE ONE LOG STANDS SAYS IT OF THE OTHERS. That log stands at its
// beginning and claims nothing by it: it has no rows to speak for, takes no write, and no reading
// of the log's end finds or clears anything there. The load that can read the row ends it.
//
// Mutation: let the error end the others too; or leave the place it had, or a verdict on the new one.
func TestALogTheFileCannotPlaceHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	h, other := newApplyHarness(t, probeDomain{}), newApplyHarness(t, otherLog{})
	for seq := uint64(1); seq <= 3; seq++ {
		other.fetch.offer(seq, env(seq, "edit", "a", "op-"+string(rune('0'+seq)), nil))
	}
	if err := other.run(3); err != nil {
		t.Fatal(err)
	}
	file := newApplyHarness(t, probeDomain{})
	file.fetch.offer(1, env(1, "edit", "a", "op-1", nil))
	if err := file.run(1); err != nil {
		t.Fatal(err)
	}
	set := func(on *applyHarness, generation any) {
		t.Helper()
		placeOther(t, on, generation)
	}
	set(file, "unreadable")
	before := other.runner.Stance()
	if err := statelog.TakePlaces(t.Context(), file.estate.Reader(), []*statelog.Runner{other.runner, h.runner}); err != nil {
		t.Fatalf("= %v, want the other log served", err)
	}
	if at := h.runner.Reached(); at != file.runner.Reached() || h.runner.Lost() != nil || h.runner.Stance().Unread != nil {
		t.Errorf("the other log stands at %s (%v), want %s", at, h.runner.Lost(), file.runner.Reached())
	}
	had, _ := other.runner.ReachedOn()
	if err := statelog.TakePlaces(t.Context(), file.estate.Reader(), []*statelog.Runner{other.runner, h.runner}); err != nil {
		t.Fatal(err)
	}
	if again, _ := other.runner.ReachedOn(); had != before.At || again != had {
		t.Errorf("the last place known is %s, and %s after another such file, want %s", had, again, before.At)
	}
	stance := other.runner.Stance()
	if !stance.At.IsZero() || !other.runner.Reached().IsZero() || stance.Unread == nil ||
		!strings.Contains(stance.Unread.Error(), "OTHER_LOG") || other.runner.Lost() == nil || other.runner.StreamIdentity() == nil {
		t.Errorf("the log it can't place stands at %s for %v, lost %v, identity %v; want its beginning, and why",
			stance.At, stance.Unread, other.runner.Lost(), other.runner.StreamIdentity())
	}
	for name, s := range map[string]statelog.Stance{"now": stance, "before": before} {
		if established, reached := other.runner.ObserveEnd(s, 0); established || reached {
			t.Errorf("an end of the log read %s = %v, %v, want nothing judged by it", name, established, reached)
		}
	}
	set(other, int64(before.At.Generation))
	other.fetch.offer(4, env(4, "edit", "a", "op-4", nil))
	if err := other.run(4); err != nil || other.runner.Lost() != nil || other.runner.StreamIdentity() != nil {
		t.Errorf("once its row reads, it is %v, lost %v, identity %v", err, other.runner.Lost(), other.runner.StreamIdentity())
	}
}

// placeOther has on's file say generation of where OTHER_LOG stands.
func placeOther(t *testing.T, on *applyHarness, generation any) {
	t.Helper()
	if err := on.estate.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `INSERT INTO statelog_cursor (stream, generation, seq, stream_created_at, updated_at)
			VALUES ('OTHER_LOG', ?, 3, 0, 0) ON CONFLICT (stream) DO UPDATE SET generation = excluded.generation`, generation)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// A VERDICT ON THE ROWS BEFORE OUTLASTS A PLACE NOBODY COULD READ: the log's beginning is short of
// no end, and says nothing of whether the log went on from those rows.
//
// Mutation: judge an end by that beginning, and the verdict is cleared.
func TestNoVerdictIsTakenBackOnAPlaceNobodyKnows(t *testing.T) {
	t.Parallel()
	h, other, file := newApplyHarness(t, probeDomain{}), newApplyHarness(t, otherLog{}), appliedThrough(t, 1)
	for seq := uint64(1); seq <= 3; seq++ {
		other.fetch.offer(seq, env(seq, "edit", "a", "op-"+string(rune('0'+seq)), nil))
	}
	if err := other.run(3); err != nil {
		t.Fatal(err)
	}
	if established, _ := other.runner.ObserveEnd(other.runner.Stance(), 1); !established {
		t.Fatal("beforehand an end below the checkpoint establishes nothing")
	}
	placeOther(t, file, "unreadable")
	if err := statelog.TakePlaces(t.Context(), file.estate.Reader(), []*statelog.Runner{h.runner, other.runner}); err != nil {
		t.Fatal(err)
	}
	if _, cleared := other.runner.ObserveEnd(other.runner.Stance(), 9); cleared ||
		!errors.Is(other.runner.StreamIdentity(), statelog.ErrAheadOfLog) {
		t.Errorf("the log's end cleared it: %v, and it is %v", cleared, other.runner.StreamIdentity())
	}
}

// endsAfter is a context that is over once it has been asked so many times.
type endsAfter struct {
	context.Context
	left atomic.Int64
}

func (c *endsAfter) Err() error {
	if c.left.Add(-1) < 0 {
		return context.Canceled
	}
	return nil
}

// A FILE THAT SPEAKS FOR NO LOG IS NONE, and neither is one that nobody waited for: an error, and
// every runner where it was.
//
// Mutation: count no log that can't be placed, or take a context's end for a damaged row.
func TestAFileThatPlacesNoLogMovesNoRunner(t *testing.T) {
	t.Parallel()
	h := appliedThrough(t, 1)
	before, runners := h.runner.Stance(), []*statelog.Runner{h.runner}
	file := appliedThrough(t, 1)
	if err := file.estate.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `UPDATE statelog_cursor SET generation = 'unreadable'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := statelog.TakePlaces(t.Context(), file.estate.Reader(), runners); err == nil || h.runner.Stance() != before {
		t.Errorf("a file that places none = %v, and it stands at %s, want an error and %s", err, h.runner.Stance().At, before.At)
	}
	// Wherever a context ends, between two logs too, it is no damage to the ones not read yet.
	other := newApplyHarness(t, otherLog{})
	runners, file = append(runners, other.runner), appliedThrough(t, 2)
	placeOther(t, file, 1)
	for asked := int64(0); ; asked++ {
		ctx := &endsAfter{Context: t.Context()}
		ctx.left.Store(asked)
		err := statelog.TakePlaces(ctx, file.estate.Reader(), runners)
		if lost := errors.Join(h.runner.Lost(), other.runner.Lost()); lost != nil {
			t.Fatalf("a context that ended after %d looks = %v, and a log is lost to it: %v", asked, err, lost)
		}
		if err == nil {
			break
		}
		if !errors.Is(err, context.Canceled) || h.runner.Stance() != before {
			t.Fatalf("a context that ended after %d looks = %v, and it stands at %s, want %s", asked, err, h.runner.Stance().At, before.At)
		}
	}
}

// otherLog is the probe domain on a log of its own.
type otherLog struct{ probeDomain }

func (otherLog) Stream() statelog.StreamSpec {
	spec := probeDomain{}.Stream()
	spec.Name = "OTHER_LOG"
	return spec
}

// WHAT WAS SAID OVER THE LAST FILE'S ROWS ISN'T SAID OF THESE: what stopped the loop there, though
// the log has nothing here to stand by, and a peer's truncation, which was judged at another
// generation. What they left out is this file's to say.
//
// Mutation: keep any of the three.
func TestARunnerTakesNoVerdictToAnotherFile(t *testing.T) {
	t.Parallel()
	halted := newApplyHarness(t, refusingDomain{})
	halted.fetch.offer(1, env(1, "edit", "a", "op-1", nil))
	halted.fetch.offer(2, env(2, "edit", "b", "op-refused", nil))
	if err := halted.run(2); !errors.Is(err, statelog.ErrStopped) || halted.runner.Stopped() == nil {
		t.Fatalf("a record nobody can read = %v, want the loop stopped", err)
	}
	take := func(on, from *applyHarness) {
		t.Helper()
		if err := statelog.TakePlaces(t.Context(), from.estate.Reader(), []*statelog.Runner{on.runner}); err != nil {
			t.Fatal(err)
		}
	}
	take(halted, newApplyHarness(t, probeDomain{}))
	if err := halted.runner.Stopped(); err != nil {
		t.Errorf("on another file it is still stopped: %v", err)
	}

	h, later := appliedThrough(t, 3), appliedThrough(t, 3)
	if established, _ := h.runner.ObserveTruncation(h.runner.Stance(), &statelog.Truncation{Peer: "node-newer", Seq: 9, Last: 3}); !established {
		t.Fatal("a peer past the log's end establishes nothing")
	}
	if err := later.estate.Tx(t.Context(), func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(t.Context(), `UPDATE statelog_cursor SET generation = generation + 1`); err != nil {
			return err
		}
		_, err := tx.ExecContext(t.Context(), `INSERT INTO statelog_left_out
			(stream, seq, generation, kind, subject, writer, op_id, stored_at) VALUES (?, 2, 0, 'edit', 'a', 'node-b', 'op-2', 1)`, probeStream)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	take(h, later)
	if err := h.runner.Truncated(); err != nil {
		t.Errorf("at the next generation it still refuses writes: %v", err)
	}
	if left := h.runner.LeftOut(); len(left) != 1 || left[0].Newest.Seq != 2 {
		t.Errorf("it left out %+v, want what the file says", left)
	}
}

// WHAT WAS FOUND OF THE LAST FILE'S ROWS ENDS WITH THEM, ALSO WHERE THE NEW FILE HOLDS NOTHING OF THE LOG, as a peer's snapshot does of
// one that it had yet to read. Kept, it stops a log that those rows only have to read from its beginning, until the node is started
// again: the place has moved by the time the runner is re-keyed, so nothing later takes it back. TWO STAY: rows without a checkpoint are
// at generation 0, so the log went on past them as well, and what the node had read was lost whatever rows it holds.
//
// Mutations: keep a divergence where the file names no checkpoint; drop any finding whatever the file holds; drop the question as well.
func TestAFindingEndsWithItsRowsWhateverTheNewFileHolds(t *testing.T) {
	t.Parallel()
	born, rebuilt := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC), time.Date(2026, 9, 10, 13, 0, 0, 0, time.UTC)
	const nothing, elsewhere, same = "a file that holds nothing of the log", "a file that stands elsewhere", "the same file"
	lost := func(h *applyHarness) error {
		_, _, err := h.runner.ObserveRead(h.runner.Stance(), &statelog.LostRead{By: statelog.WitnessNode,
			Read: statelog.HeldRecord{Seq: 9, StoredAt: born}, LogEnds: 3})
		return err
	}
	diverges := func(h *applyHarness) error {
		h.fetch.rewrite(3, otherHistory)
		_, err := h.runner.VerifyCheckpoint(t.Context())
		return err
	}
	for name, tc := range map[string]struct {
		finds func(h *applyHarness) error
		is    error
		left  map[string]error // what stands over each file, nil for nothing
	}{
		"the log was made again": {is: statelog.ErrStreamRecreated, left: map[string]error{same: statelog.ErrStreamRecreated},
			finds: func(h *applyHarness) error { h.runner.ObserveStream(rebuilt); return nil }},
		"the log went on past its generation": {is: statelog.ErrGenerationPassed,
			left:  map[string]error{same: statelog.ErrGenerationPassed, nothing: statelog.ErrGenerationPassed},
			finds: func(h *applyHarness) error { h.runner.ObserveFleetGeneration(2); return nil }},
		"the log ends before it": {is: statelog.ErrAheadOfLog, left: map[string]error{same: statelog.ErrAheadOfLog},
			finds: func(h *applyHarness) error { h.runner.ObserveEnd(h.runner.Stance(), 2); return nil }},
		"the log holds another record": {is: statelog.ErrLogDiverged, finds: diverges, left: map[string]error{same: statelog.ErrLogDiverged}},
		"what it had read is lost": {is: statelog.ErrReadBefore, finds: lost,
			left: map[string]error{same: statelog.ErrReadBefore, nothing: statelog.ErrReadBefore, elsewhere: statelog.ErrReadBefore}},
		"another record, and what it had read is lost": {is: statelog.ErrLogDiverged,
			finds: func(h *applyHarness) error { return errors.Join(diverges(h), lost(h)) },
			left:  map[string]error{same: statelog.ErrLogDiverged, nothing: statelog.ErrReadBefore, elsewhere: statelog.ErrReadBefore}},
	} {
		for _, file := range []string{nothing, elsewhere, same} {
			t.Run(name+", "+file, func(t *testing.T) {
				t.Parallel()
				h := newApplyHarness(t, probeDomain{})
				h.rebuild(probeDomain{}, born)
				h.offerThrough(1, 3)
				if err := h.run(3); err != nil {
					t.Fatal(err)
				}
				if err := tc.finds(h); err != nil || !errors.Is(h.runner.StreamIdentity(), tc.is) {
					t.Fatalf("it finds %v (%v), want %v", h.runner.StreamIdentity(), err, tc.is)
				}
				live, db := born, h.estate.Reader()
				if errors.Is(tc.is, statelog.ErrStreamRecreated) {
					live = rebuilt
				}
				switch file {
				case nothing:
					db = newApplyHarness(t, probeDomain{}).estate.Reader()
				case elsewhere:
					other := appliedThrough(t, 2)
					if err := other.estate.Tx(t.Context(), func(tx *sql.Tx) error {
						_, err := tx.ExecContext(t.Context(), `UPDATE statelog_cursor SET generation = 2, stream_created_at = ?`, store.EncodeTime(live))
						return err
					}); err != nil {
						t.Fatal(err)
					}
					db = other.estate.Reader()
				}
				if err := statelog.TakePlaces(t.Context(), db, []*statelog.Runner{h.runner}); err != nil {
					t.Fatal(err)
				}
				at, keyed, _, err := statelog.CursorFor(t.Context(), db, probeStream)
				if err == nil {
					err = h.runner.Rejoined(at, keyed, live)
				}
				if err != nil {
					t.Fatal(err)
				}
				if got, want := h.runner.StreamIdentity(), tc.left[file]; !errors.Is(got, want) {
					t.Errorf("over that file it is at %s and finds %v, want %v", h.runner.Committed(), got, want)
				}
			})
		}
	}
}

// losesItsPlace has h's runner take its place from h's own file, whose row of it can't be read,
// and answers what puts the row back.
func losesItsPlace(t *testing.T, h *applyHarness) (mend func()) {
	t.Helper()
	set := func(to string) {
		t.Helper()
		if err := h.estate.Tx(t.Context(), func(tx *sql.Tx) error {
			_, err := tx.ExecContext(t.Context(), `UPDATE statelog_cursor SET generation = `+to)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	set(`'g' || generation`)
	other := newApplyHarness(t, otherLog{})
	if err := statelog.TakePlaces(t.Context(), h.estate.Reader(), []*statelog.Runner{h.runner, other.runner}); err != nil {
		t.Fatal(err)
	}
	if h.runner.Lost() == nil {
		t.Fatal("the row reads, so nothing here is under test")
	}
	return func() { set(`CAST(substr(generation, 2) AS INTEGER)`) }
}

// failsToLoad runs h's loop until its own load has failed at that row.
func failsToLoad(t *testing.T, h *applyHarness) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	go func() { ended <- h.runner.Run(ctx) }()
	defer func() { cancel(); <-ended }()
	deadline := time.Now().Add(15 * time.Second)
	for {
		if _, stands := h.runner.Halted(time.Now()); stands {
			return
		}
		if time.Now().After(deadline) { //fixedwait:measure a poll's own deadline: its firing only ends the wait
			t.Fatal("waited 15s for the loop's load to fail")
		}
		time.Sleep(2 * time.Millisecond) //fixedwait:liveness
	}
}

// A ROW DAMAGED UNDER A FILE THAT STAYS OPEN is found by the loop's own load, and counts as one found at an opening: the log
// answers nothing, and the alarm says what to do once it failed again.
//
// Mutation: have the load only fail.
func TestALoadThatFindsNoPlaceSaysSo(t *testing.T) {
	t.Parallel()
	h := appliedThrough(t, 1)
	if err := h.estate.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `UPDATE statelog_cursor SET generation = 'g' || generation`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	failsToLoad(t, h)
	if halt, _ := h.runner.Halted(time.Now()); halt.Cause != statelog.StopUnplaced || h.runner.Lost() == nil || !h.runner.StaysUnplaced() {
		t.Errorf("the log stands at %q, lost: %v", halt.Cause, h.runner.Lost())
	}
}

// ONE FAILED READ IS NO DAMAGE: nothing is answered meanwhile, no alarm stands over it, and the
// loop's own load ends it. One that fails there too is what the alarm is for, and ends the same way.
//
// Mutation: raise the alarm over the first; or keep it, or the refusal, once the row reads.
func TestOneFailedReadOfAPlaceIsNoStop(t *testing.T) {
	t.Parallel()
	h := appliedThrough(t, 1)
	for _, again := range []bool{false, true} {
		mend, next := losesItsPlace(t, h), uint64(2)
		if again {
			next = 3
		}
		if halt, stands := h.runner.Halted(time.Now()); stands {
			t.Errorf("one failed read raises %+v", halt)
		}
		if err := h.runner.StreamIdentity(); !errors.Is(err, statelog.ErrStoreUnreadable) {
			t.Errorf("a write meanwhile is judged by %v, want the row unread", err)
		}
		if again {
			failsToLoad(t, h)
		}
		mend()
		h.fetch.offer(next, env(next, "edit", "a", fmt.Sprintf("op-%d", next), nil))
		if err := h.run(next); err != nil {
			t.Fatalf("once the row reads the loop ends with %v", err)
		}
		if halt, stands := h.runner.Halted(time.Now()); stands || h.runner.Lost() != nil {
			t.Errorf("once the row reads there is still %+v (%v), and %v", halt, stands, h.runner.Lost())
		}
	}
}

// A PLACE NOBODY EVER KNEW IS UNKNOWN, never the log's beginning, which any peer's rows hold.
//
// Mutation: name the beginning.
func TestAPlaceNeverKnownIsNotTheBeginning(t *testing.T) {
	t.Parallel()
	file := appliedThrough(t, 1)
	fresh := newApplyHarnessWith(t, probeDomain{}, func(d *statelog.RunnerDeps) { d.StreamCreatedAt = liveStreamCreatedAt })
	if _, keyed := fresh.runner.ReachedOn(); keyed.IsZero() {
		t.Fatal("before any load the runner names no log, so nothing here is under test")
	}
	placeOther(t, file, 1)
	if err := file.estate.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `UPDATE statelog_cursor SET generation = 'unreadable' WHERE stream = ?`, probeStream)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	other := newApplyHarness(t, otherLog{})
	if err := statelog.TakePlaces(t.Context(), file.estate.Reader(), []*statelog.Runner{fresh.runner, other.runner}); err != nil {
		t.Fatal(err)
	}
	if at, keyed := fresh.runner.ReachedOn(); !keyed.IsZero() || !at.IsZero() {
		t.Errorf("it had got to %s of the log made at %s, want unknown", at, keyed)
	}
}

// unidentified is the other log as one whose rows name no record.
type unidentified struct{ otherLog }

func (unidentified) ClaimsIdentity() bool { return false }

// A ROW THAT CAN'T BE READ IS NO EMPTY ONE: the guard says why, claims no place by it, and gives the
// newest record that the rows still name beside it. Only what could ask nothing is an error.
//
// Mutation: answer the damaged row as not found, or as an error; or ask a log for names it never keeps.
func TestARowThatCannotBeReadIsToldFromNone(t *testing.T) {
	t.Parallel()
	h := newApplyHarness(t, otherLog{})
	read := func(ctx context.Context, d statelog.Domain) (statelog.RowsPlace, error) {
		return statelog.PlaceOf(ctx, h.estate.Reader(), d)
	}
	none, err := read(t.Context(), otherLog{})
	if err != nil || none.Found || none.Unread != nil || !none.Checkpoint.At.IsZero() {
		t.Fatalf("a log with no row = %+v, %v, want nothing found and nothing wrong", none, err)
	}
	for seq := uint64(1); seq <= 3; seq++ {
		h.fetch.offer(seq, env(seq, "edit", "a", "op-"+string(rune('0'+seq)), nil))
	}
	if err := h.run(3); err != nil {
		t.Fatal(err)
	}
	sound, err := read(t.Context(), otherLog{})
	if err != nil || !sound.Found || sound.Unread != nil || sound.Checkpoint.At != h.runner.Committed() {
		t.Fatalf("a sound row = %+v, %v, want %s", sound, err, h.runner.Committed())
	}

	placeOther(t, h, "unreadable")
	damaged, err := read(t.Context(), otherLog{})
	if err != nil || damaged.Unread == nil || damaged.Found || damaged.Checkpoint != (statelog.Checkpoint{}) {
		t.Fatalf("a damaged row = %+v, %v, want why, and no place", damaged, err)
	}
	if !strings.Contains(damaged.Unread.Error(), "OTHER_LOG") {
		t.Errorf("it is told as %q, which names no log", damaged.Unread)
	}
	want, found, err := statelog.NewestConsumed(t.Context(), h.estate.Reader(), otherLog{})
	if err != nil || !found {
		t.Fatalf("the rows name no newest record: %v, %v", found, err)
	}
	if !damaged.Named || damaged.Newest != want {
		t.Errorf("beside it the rows name %+v (%v), want %+v", damaged.Newest, damaged.Named, want)
	}
	if nameless, err := read(t.Context(), unidentified{}); err != nil || nameless.Unread == nil || nameless.Named {
		t.Errorf("a log whose rows name no record = %+v, %v, want why alone", nameless, err)
	}

	ended, cancel := context.WithCancel(t.Context())
	cancel()
	for _, d := range []statelog.Domain{otherLog{}, unidentified{}} {
		if got, err := read(ended, d); err == nil || got.Unread != nil {
			t.Errorf("a context that ended = %+v, %v, want an error and no damage", got, err)
		}
	}
}

// THE LOOP AND THE JOIN GO BY ONE READING OF A PLACE: whatever keeps a loop from its rows is what [statelog.PlaceOf] can't
// read either, or a node asks for a snapshot at every beat and is told each time that it needs none. And where the
// checkpoint's own row reads, it is said how far the rows go: the record of the node's own reanchor above it too.
//
// Mutations: leave any of them out of what a place is; say nothing of the checkpoint beside them; or not that record.
func TestALoopAndAJoinCannotReadTheSamePlaces(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		do     string
		stands bool
		gone   bool // no value is wrong there: the store gives neither of them an answer
	}{
		"its checkpoint":             {do: `UPDATE statelog_cursor SET generation = 'g1' WHERE stream = 'OTHER_LOG'`},
		"its reanchors":              {do: `UPDATE statelog_reanchored SET held = '{' WHERE stream = 'OTHER_LOG'`, stands: true},
		"what it left out":           {do: `INSERT INTO statelog_left_out (stream, seq, generation, kind, subject, writer, op_id, stored_at) VALUES ('OTHER_LOG', 'g1', 0, '', '', '', '', 0)`, stands: true},
		"a record held back":         {do: `DROP TABLE probe_log_deferred`, gone: true},
		"what a held-back one is of": {do: `DROP TABLE probe_deferred_scope`, gone: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newApplyHarness(t, otherLog{})
			for seq := uint64(1); seq <= 3; seq++ {
				h.fetch.offer(seq, env(seq, "edit", "a", "op-"+string(rune('0'+seq)), nil))
			}
			if err := h.run(3); err != nil {
				t.Fatal(err)
			}
			stood := h.runner.Committed()
			newest, _, err := statelog.NewestConsumed(t.Context(), h.estate.Reader(), otherLog{})
			if err != nil {
				t.Fatal(err)
			}
			if err := h.estate.Tx(t.Context(), func(tx *sql.Tx) error {
				for _, one := range []string{
					// A reanchor whose own record the rows name, above their checkpoint.
					`UPDATE statelog_cursor SET seq = 2 WHERE stream = 'OTHER_LOG'`,
					`INSERT INTO statelog_reanchored (stream, generation, from_generation, stale_after, opener_seq, opener_stored_at)
						SELECT stream, generation, 0, 0, 3, 7 FROM statelog_cursor WHERE stream = 'OTHER_LOG'`,
					`INSERT INTO probe_log_deferred (position, subject, subject_kind, subject_id, payload, stored_at)
						VALUES (2, '', '', '', x'00', 0)`,
					c.do,
				} {
					if _, err := tx.ExecContext(t.Context(), one); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			place, err := statelog.PlaceOf(t.Context(), h.estate.Reader(), otherLog{})
			if c.gone {
				loop := statelog.TakePlaces(t.Context(), h.estate.Reader(), []*statelog.Runner{h.runner})
				if !store.Unanswered(err) || !store.Unanswered(loop) {
					t.Errorf("the join reads %+v, %v and the loop %v; want no answer for either", place, err, loop)
				}
				return
			}
			if err != nil || place.Unread == nil || !strings.Contains(place.Unread.Error(), "OTHER_LOG") {
				t.Fatalf("the join reads %+v, %v; want why the place can't be read, and of which log", place, err)
			}
			if err := statelog.TakePlaces(t.Context(), h.estate.Reader(), []*statelog.Runner{h.runner}); err == nil {
				t.Error("the loop can go on from what the join can't read")
			}
			if place.Stands != c.stands || place.Found != c.stands {
				t.Errorf("how far the rows go is said: %v, found %v; want %v", place.Stands, place.Found, c.stands)
			}
			if at := place.Checkpoint.Judged().At; c.stands && (at.Seq != stood.Seq || at.Generation != newest.Generation) {
				t.Errorf("the rows go to %s, want the record at %s", at, stood)
			}
		})
	}
}

// A LOG THAT STARTS WITHOUT A PLACE ANSWERS NOTHING UNTIL ITS ROW READS, AND THEN GOES ON FROM THERE.
//
// Mutation: leave the runner standing at the log's beginning as though its rows were empty.
func TestARunnerStartedWithoutAPlaceTakesItOnceTheRowReads(t *testing.T) {
	t.Parallel()
	h := newApplyHarness(t, otherLog{})
	for seq := uint64(1); seq <= 3; seq++ {
		h.fetch.offer(seq, env(seq, "edit", "a", "op-"+string(rune('0'+seq)), nil))
	}
	if err := h.run(3); err != nil {
		t.Fatal(err)
	}
	stood := h.runner.Committed()
	why := errors.New("damaged")
	h.runner.Unplaced(t.Context(), why)
	if stance := h.runner.Stance(); !errors.Is(h.runner.Lost(), why) || !errors.Is(stance.Unread, why) ||
		!stance.At.IsZero() || h.runner.StreamIdentity() == nil {
		t.Errorf("without a place it stands at %s, lost %v, identity %v; want nowhere, and why",
			stance.At, h.runner.Lost(), h.runner.StreamIdentity())
	}
	h.fetch.offer(4, env(4, "edit", "a", "op-4", nil))
	if err := h.run(4); err != nil || h.runner.Lost() != nil || h.runner.Committed().Seq != stood.Seq+1 {
		t.Errorf("once its row reads = %v, lost %v, at %s, want one past %s", err, h.runner.Lost(), h.runner.Committed(), stood)
	}
}
