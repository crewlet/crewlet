package worklet_test

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/maintenance"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
	"github.com/crewlet/crewlet/internal/worklet"
)

// logClockAt is a tracker log clock that reads at, or fails with err.
type logClockAt struct {
	at  time.Time
	err error
}

func (c logClockAt) Clock(context.Context) (time.Time, error) { return c.at, c.err }

// oneSidedEdge writes the authored half of dependent's edge on blocker alone,
// the residue a gesture leaves when its mirror step did not run, authored at
// created (zero: the writer's own clock), and answers the broker's raw instant
// for its record, at the nanosecond.
func oneSidedEdge(t *testing.T, r *roundTrip, dependent, blocker string, created time.Time) time.Time {
	t.Helper()
	if _, err := r.writer.UpdateTask(t.Context(), "op-half-"+dependent+"-"+blocker, dependent, "ENG",
		worklet.NoIfMatch, worklet.TaskPatch{Relate: &worklet.RelationIntent{
			Add: []worklet.Relation{{Kind: worklet.RelationWaitingOn, Other: blocker, CreatedAt: created}},
		}}, worklet.ChangeRelations, nil); err != nil {
		t.Fatalf("write %s's edge on %s: %v", dependent, blocker, err)
	}
	return r.lastStamp(t)
}

// lastStamp is the broker's raw instant for the log's newest record, read
// once that record is applied.
func (r *roundTrip) lastStamp(t *testing.T) time.Time {
	t.Helper()
	seq := r.logEnd(t)
	r.drain()
	_, _, raw, ok, err := r.log.At(t.Context(), seq)
	if err != nil || !ok {
		t.Fatalf("read the record at %d: (%v, %v)", seq, ok, err)
	}
	return raw.UTC()
}

// edgeStamp is the broker instant a relation row keeps, in the store's
// microseconds.
func (r *roundTrip) edgeStamp(t *testing.T, dependent, blocker string) int64 {
	t.Helper()
	return int64(r.count(`SELECT broker_at FROM tracker_relations
		WHERE task_id = ? AND other_id = ? AND kind = 'waiting_on'`, dependent, blocker))
}

// oneSidedPass runs one tick of the tracker's duty with its clock at now and
// the tracker log's at logNow, answering how many edges it settled.
func oneSidedPass(t *testing.T, r *roundTrip, now time.Time, clock worklet.LogClock) (int64, error) {
	t.Helper()
	worker, err := maintenance.New(maintenance.Options{
		Jobs: worklet.Jobs(worklet.DutyDeps{
			DB: r.db, Writer: r.writer, NodeID: "node-a", LogClock: clock,
			Logger: slog.New(slog.DiscardHandler),
		}),
		Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("build the tracker's maintenance worker: %v", err)
	}
	swept, err := worker.Tick(t.Context())
	r.drain()
	return swept["tracker_one_sided"], err
}

// repairedLate reports whether a repair of blocker's mirror woke its side as
// the late, missed step.
func repairedLate(t *testing.T, r *roundTrip, blocker string) bool {
	t.Helper()
	if !slices.Contains(r.task(t, blocker).Task.Dependents, "dep") {
		return false
	}
	for _, notify := range r.wakes(t) {
		if notify.Late && len(notify.Snapshot.Dependents) > 0 {
			return true
		}
	}
	return false
}

// A DUTY NODE AHEAD DOES NOT RACE A LIVE WRITER (ADR-0210). The writer's clock
// stamped the edge a quarter-century ago and the duty node runs an hour past
// it; on the tracker log, which took the edge, 29 seconds have passed, so the
// gesture may still be writing its mirror, and a repair now would be a second
// mirror record and a second wake. Judged on either node's clock the edge is
// long abandoned. Mutation: stamp the edge with the writer's instant, or cut
// at the duty node's now, and this goes red.
func TestADutyNodeAheadDoesNotRepairALiveWritersEdge(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	filedTask(t, r, "dep")
	filedTask(t, r, "blk")
	stamp := oneSidedEdge(t, r, "dep", "blk", time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC))
	before := r.logEnd(t)

	settled, err := oneSidedPass(t, r, wednesday.Add(time.Hour),
		logClockAt{at: stamp.Add(OneSidedAge - time.Second)})
	if err != nil {
		t.Fatalf("the pass: %v", err)
	}
	if settled != 0 || r.logEnd(t) != before {
		t.Fatalf("the pass settled %d edge(s) and appended %d record(s) 29 s of the "+
			"tracker log's time after the edge landed — it raced the gesture's own mirror",
			settled, r.logEnd(t)-before)
	}
	if !slices.Contains(r.flagged(t, "one_sided"), "dep") {
		t.Error("the edge lost its one-sided flag with no mirror written")
	}
}

// OneSidedAge is worklet.OneSidedRepairAge, named short for the cases.
const OneSidedAge = worklet.OneSidedRepairAge

// THE REPAIR IS NEVER EARLY ON THE LOG'S OWN NANOSECONDS, though it compares
// the store's microseconds: the stamp is stored floored, so the scan takes an
// edge only strictly before its cutoff's microsecond, and is at most one
// microsecond late. Mutation: `<=` for `<`, or the age dropped, and a point
// goes red.
func TestTheRepairIsNeverEarlyOnTheLogsClock(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	filedTask(t, r, "dep")
	filedTask(t, r, "blk")
	stamp := oneSidedEdge(t, r, "dep", "blk", time.Time{})
	floored := store.DecodeTime(store.EncodeTime(stamp))
	if got := r.edgeStamp(t, "dep", "blk"); got != store.EncodeTime(stamp) {
		t.Fatalf("the edge keeps %d, want its record's broker instant %d", got, store.EncodeTime(stamp))
	}
	before := r.logEnd(t)

	for _, early := range []struct {
		name string
		at   time.Time
	}{
		// A nanosecond short of the age, on the instant the broker took it.
		{"the age less a nanosecond", stamp.Add(OneSidedAge - time.Nanosecond)},
		// The age on the stored stamp, which may be up to a microsecond
		// before the broker's own: `<=` takes the edge here, early.
		{"the age on the floored stamp", floored.Add(OneSidedAge)},
	} {
		settled, err := oneSidedPass(t, r, wednesday, logClockAt{at: early.at})
		if err != nil {
			t.Fatalf("the pass at %s: %v", early.name, err)
		}
		if settled != 0 || r.logEnd(t) != before {
			t.Fatalf("the pass at %s settled %d edge(s): the gesture may still "+
				"be writing its mirror", early.name, settled)
		}
	}
	settled, err := oneSidedPass(t, r, wednesday, logClockAt{at: floored.Add(OneSidedAge + time.Microsecond)})
	if err != nil {
		t.Fatalf("the pass a microsecond past the age: %v", err)
	}
	if settled != 1 || !repairedLate(t, r, "blk") {
		t.Errorf("the pass a microsecond past the age settled %d edge(s), want the "+
			"one, mirrored with a late wake", settled)
	}
}

// AN UNREAD LOG CLOCK REPAIRS NOTHING, however far the duty node's own clock
// runs ahead, and the pass says it could not judge: no other clock stands in
// (ADR-0210). Mutation: fall back to the duty node's now, or swallow the
// failure, and a case goes red.
func TestAnUnreadLogClockRepairsNothing(t *testing.T) {
	t.Parallel()
	for _, unread := range []struct {
		name  string
		clock worklet.LogClock
	}{
		{"a failed read", logClockAt{err: errors.New("no leader")}},
		{"a zero reading", logClockAt{}},
		{"no clock at all", nil},
	} {
		t.Run(unread.name, func(t *testing.T) {
			t.Parallel()
			r := newRoundTrip(t)
			filedTask(t, r, "dep")
			filedTask(t, r, "blk")
			oneSidedEdge(t, r, "dep", "blk", time.Time{})
			before := r.logEnd(t)

			settled, err := oneSidedPass(t, r, wednesday.AddDate(10, 0, 0), unread.clock)
			if err == nil || !strings.Contains(err.Error(), "tracker_one_sided") {
				t.Errorf("the pass on %s answered %v, want its failure to judge", unread.name, err)
			}
			if settled != 0 || r.logEnd(t) != before {
				t.Errorf("the pass on %s settled %d edge(s): it judged on a clock "+
					"that is not the log's", unread.name, settled)
			}
		})
	}
}

// AN EDGE KEEPS THE INSTANT THE LOG FIRST TOOK IT. Every task apply rewrites
// the task's relation rows, and a busy task is the one that acquires
// dependencies: re-stamped at each touch, its repair would wait for the task
// to go quiet. Mutation: stamp every apply's instant, and this goes red.
func TestAnEdgeKeepsTheInstantTheLogFirstTookIt(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	filedTask(t, r, "dep")
	filedTask(t, r, "blk")
	first := oneSidedEdge(t, r, "dep", "blk", time.Time{})
	title := "touched since"
	if _, err := r.writer.UpdateTask(t.Context(), "op-touch", "dep", "ENG",
		worklet.NoIfMatch, worklet.TaskPatch{Title: &title}, worklet.ChangeFields, nil); err != nil {
		t.Fatalf("touch the task: %v", err)
	}
	touched := r.lastStamp(t)
	if store.EncodeTime(touched) == store.EncodeTime(first) {
		t.Fatal("the touch landed in the edge's own microsecond, so this case cannot tell them apart")
	}
	if got := r.edgeStamp(t, "dep", "blk"); got != store.EncodeTime(first) {
		t.Fatalf("after a touch the edge keeps %d, want the instant the log first took it, %d "+
			"(the touch's is %d)", got, store.EncodeTime(first), store.EncodeTime(touched))
	}
	floored := store.DecodeTime(store.EncodeTime(first))
	settled, err := oneSidedPass(t, r, wednesday, logClockAt{at: floored.Add(OneSidedAge + time.Microsecond)})
	if err != nil || settled != 1 {
		t.Errorf("the pass past the edge's age, before the touch's, = (%d, %v), want the "+
			"edge repaired", settled, err)
	}
}

// A NEW EDGE TAKES ITS OWN RECORD'S INSTANT, beside an older one on the same
// task and after a removal of itself: a removed edge's row is gone, and a
// gesture adding it again is a new gesture, whose mirror may still be coming.
// Mutation: carry an instant by the task alone, and this goes red.
func TestANewEdgeTakesItsOwnRecordsInstant(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	for _, id := range []string{"dep", "blk-a", "blk-b"} {
		filedTask(t, r, id)
	}
	first := oneSidedEdge(t, r, "dep", "blk-a", time.Time{})
	second := oneSidedEdge(t, r, "dep", "blk-b", time.Time{})
	if store.EncodeTime(first) == store.EncodeTime(second) {
		t.Fatal("the two edges landed in one microsecond, so this case cannot tell them apart")
	}
	if a, b := r.edgeStamp(t, "dep", "blk-a"), r.edgeStamp(t, "dep", "blk-b"); a != store.EncodeTime(first) ||
		b != store.EncodeTime(second) {
		t.Fatalf("the edges keep (%d, %d), want each its own record's (%d, %d)",
			a, b, store.EncodeTime(first), store.EncodeTime(second))
	}

	if _, err := r.writer.UpdateTask(t.Context(), "op-unwait", "dep", "ENG",
		worklet.NoIfMatch, worklet.TaskPatch{Relate: &worklet.RelationIntent{
			Remove: []worklet.Relation{{Kind: worklet.RelationWaitingOn, Other: "blk-a"}},
		}}, worklet.ChangeRelations, nil); err != nil {
		t.Fatalf("remove the edge: %v", err)
	}
	r.lastStamp(t)
	if _, err := r.writer.UpdateTask(t.Context(), "op-rewait", "dep", "ENG",
		worklet.NoIfMatch, worklet.TaskPatch{Relate: &worklet.RelationIntent{
			Add: []worklet.Relation{{Kind: worklet.RelationWaitingOn, Other: "blk-a"}},
		}}, worklet.ChangeRelations, nil); err != nil {
		t.Fatalf("add the edge again: %v", err)
	}
	again := r.lastStamp(t)
	if got := r.edgeStamp(t, "dep", "blk-a"); got != store.EncodeTime(again) {
		t.Errorf("the edge added again keeps %d, want its new record's %d (its first was %d)",
			got, store.EncodeTime(again), store.EncodeTime(first))
	}
}

// EVERY NODE KEEPS ONE INSTANT FOR AN EDGE, its record's broker instant as the
// store keeps it: the duty runs on whichever node holds it, and two nodes
// judging two instants would repair one edge at two ages. Mutation: stamp the
// node's own clock, or the writer's authored instant, and this goes red.
func TestEveryNodeKeepsTheEdgesBrokerInstant(t *testing.T) {
	t.Parallel()
	a := newRoundTrip(t)
	dbNode, db := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node-b.db"), store.Options{}, 1)
	t.Cleanup(func() { _ = dbNode.Close() })
	b := newRoundTripOn(t, a.broker, a.log, dbNode, db, "node-b")
	filedTask(t, a, "dep")
	filedTask(t, a, "blk")
	stamp := oneSidedEdge(t, a, "dep", "blk", time.Time{})
	b.drain()

	want := store.EncodeTime(stamp)
	if got := a.edgeStamp(t, "dep", "blk"); got != want {
		t.Errorf("node a keeps %d, want the record's broker instant %d", got, want)
	}
	if got := b.edgeStamp(t, "dep", "blk"); got != want {
		t.Errorf("node b keeps %d, want the record's broker instant %d", got, want)
	}
	if history := int64(a.count(`SELECT MAX(broker_at) FROM tracker_history WHERE subject_id = ?`,
		"dep")); history != want {
		t.Errorf("the edge's record's history row keeps %d, the edge %d: replicated "+
			"migration 0228 backfills an edge from that row", history, want)
	}
}
