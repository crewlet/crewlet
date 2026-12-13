package sandboxtest

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// browserHoldCases are the raw cases of a person's holds of a run's browser on
// its record ([sandbox.PendingStore.RecordBrowserHold]).
var browserHoldCases = []struct {
	name string
	fn   func(*testing.T, sandbox.PendingStore, coord.SandboxRuns)
}{
	{"ABrowserHoldIsRecordedOncePerEpochAndTheRoundKeepsItsNewest",
		testABrowserHoldIsRecordedOncePerEpochAndTheRoundKeepsItsNewest},
	{"AHoldOfALaunchTheRowNoLongerRunsJoinsNoRound", testAHoldOfALaunchTheRowNoLongerRunsJoinsNoRound},
	{"TheRoundKeepsItsHoldsOldestFirstWhateverOrderTheirWritesLandIn",
		testTheRoundKeepsItsHoldsOldestFirstWhateverOrderTheirWritesLandIn},
	{"AHandBacksEndKeepsWhatThePersonSaidTheyDid", testAHandBacksEndKeepsWhatThePersonSaidTheyDid},
}

// browserHold is ada's hold of job's browser at epoch, open, taken epoch
// minutes past base.
func browserHold(job string, epoch int64) sandbox.BrowserHold {
	return sandbox.BrowserHold{Launch: job, Epoch: epoch, Seat: "ada",
		From: base.Add(time.Duration(epoch) * time.Minute)}
}

// endedHold is h ended as by, a minute after it was taken.
func endedHold(h sandbox.BrowserHold, by coord.BrowserControlEnd) sandbox.BrowserHold {
	h.To, h.EndedBy = h.From.Add(time.Minute), by
	return h
}

// A HOLD IS RECORDED ONCE AN EPOCH, AND THE ROUND KEEPS ITS NEWEST. The node
// holding the seat writes a hold as it reads it live and again as it reads it
// ended, and a seat move or a retry writes either again: a repeat of what the
// row holds writes nothing, an end completes the open entry once, the first
// end standing, and a later open never reopens it. Past sixteen the oldest
// goes and is counted; a relaunch carrying the round on keeps them, and a new
// round's review is told none of the round before.
//
// Mutation: append on every write, and the repeat is a second entry; clear the
// holds on every relaunch, and the carried round loses them; keep them across
// a new round, and its review is told of another round's holds.
func testABrowserHoldIsRecordedOncePerEpochAndTheRoundKeepsItsNewest(t *testing.T, s sandbox.PendingStore,
	runs coord.SandboxRuns) {

	ctx := t.Context()
	const turn = "t-browser-holds"
	if ok, err := s.RecordBrowserHold(ctx, turn, browserHold(uuid.NewString(), 1)); err != nil || ok {
		t.Fatalf("a hold of a run with no record = %v, %v; want false and no error", ok, err)
	}
	job := mustLaunched(t, s, run(turn))
	for name, bad := range map[string]sandbox.BrowserHold{
		"a launch that is no job's id": browserHold("job-1", 1),
		"no epoch":                     browserHold(job, 0),
		"a holder that is no seat":     {Launch: job, Epoch: 1, Seat: "ada.lovelace", From: base},
		"no start":                     {Launch: job, Epoch: 1, Seat: "ada"},
		"an end with no instant":       {Launch: job, Epoch: 1, Seat: "ada", From: base, EndedBy: coord.ControlIdle},
	} {
		if _, err := s.RecordBrowserHold(ctx, turn, bad); err == nil {
			t.Errorf("a hold with %s was recorded", name)
		}
	}
	version := func() uint64 {
		t.Helper()
		record, found, err := runs.SandboxRun(ctx, turn)
		if err != nil || !found {
			t.Fatalf("read the row: found=%v err=%v", found, err)
		}
		return record.Version
	}
	record := func(h sandbox.BrowserHold, writes bool) {
		t.Helper()
		before := version()
		if ok, err := s.RecordBrowserHold(ctx, turn, h); err != nil || !ok {
			t.Fatalf("RecordBrowserHold(%d, ended %v) = %v, %v; want it held", h.Epoch, h.Ended(), ok, err)
		}
		if wrote := version() != before; wrote != writes {
			t.Errorf("RecordBrowserHold(%d, ended %v) wrote %v, want %v", h.Epoch, h.Ended(), wrote, writes)
		}
	}
	held := func() ([]sandbox.BrowserHold, int) {
		t.Helper()
		return mustGet(t, s, turn).RoundBrowserHolds()
	}
	first := browserHold(job, 1)
	record(first, true)
	record(first, false)
	record(endedHold(first, coord.ControlReleased), true)
	record(endedHold(first, coord.ControlReleased), false)
	record(endedHold(first, coord.ControlLapsed), false)
	record(first, false)
	holds, dropped := held()
	if want := endedHold(first, coord.ControlReleased); len(holds) != 1 || dropped != 0 ||
		!holds[0].To.Equal(want.To) || holds[0].EndedBy != coord.ControlReleased || !holds[0].From.Equal(first.From) {
		t.Fatalf("the row holds %+v and %d dropped, want the first hold once, ended released", holds, dropped)
	}
	for epoch := int64(2); epoch <= sandbox.MaxBrowserHolds+2; epoch++ {
		record(browserHold(job, epoch), true)
	}
	holds, dropped = held()
	epochs := make([]int64, 0, len(holds))
	for _, h := range holds {
		epochs = append(epochs, h.Epoch)
	}
	want := make([]int64, 0, sandbox.MaxBrowserHolds)
	for epoch := int64(3); epoch <= sandbox.MaxBrowserHolds+2; epoch++ {
		want = append(want, epoch)
	}
	if !slices.Equal(epochs, want) || dropped != 2 {
		t.Fatalf("the round keeps epochs %v and %d dropped, want %v and 2", epochs, dropped, want)
	}
	carried := run(turn)
	carried.Continues = true
	mustLaunched(t, s, carried)
	if again, kept := held(); !slices.EqualFunc(again, holds, sameHold) || kept != dropped {
		t.Errorf("a relaunch carrying the round on holds %+v and %d dropped, want the round's %+v and %d",
			again, kept, holds, dropped)
	}
	mustLaunched(t, s, run(turn))
	if after, gone := held(); after != nil || gone != 0 || mustGet(t, s, turn).BrowserHolds != nil {
		t.Errorf("a new round holds %+v and %d dropped of the round before", after, gone)
	}
}

// A HOLD OF A LAUNCH THE ROW NO LONGER RUNS JOINS NO ROUND. A hold is written
// by the node holding the seat as it reads the lease, which can come after the
// run relaunched its job: an end of a hold the row keeps completes it whatever
// job the row runs now, but a hold the row does not keep joins only while the
// row runs its job, so one of a job the round left behind, or of a round
// before, is never told to this round's reviewer. A row whose ending is
// decided takes none.
//
// Mutation: add a hold whatever job the row runs, and the old job's later hold
// joins the carried round, and the old round's the new one.
func testAHoldOfALaunchTheRowNoLongerRunsJoinsNoRound(t *testing.T, s sandbox.PendingStore, _ coord.SandboxRuns) {
	ctx := t.Context()
	const turn = "t-browser-hold-job"
	first := mustLaunched(t, s, run(turn))
	open := browserHold(first, 1)
	if ok, err := s.RecordBrowserHold(ctx, turn, open); err != nil || !ok {
		t.Fatalf("a hold of the job the row runs = %v, %v; want it held", ok, err)
	}
	carried := run(turn)
	carried.Continues = true
	second := mustLaunched(t, s, carried)
	if ok, err := s.RecordBrowserHold(ctx, turn, browserHold(first, 2)); err != nil || ok {
		t.Errorf("a new hold of the job the round left = %v, %v; want false and no error", ok, err)
	}
	if ok, err := s.RecordBrowserHold(ctx, turn, endedHold(open, coord.ControlJobEnded)); err != nil || !ok {
		t.Errorf("the end of the left job's hold the row keeps = %v, %v; want it completed", ok, err)
	}
	if ok, err := s.RecordBrowserHold(ctx, turn, endedHold(browserHold(second, 3), coord.ControlIdle)); err != nil ||
		!ok {
		t.Errorf("an ended hold of the job the row runs = %v, %v; want it held", ok, err)
	}
	holds, _ := mustGet(t, s, turn).RoundBrowserHolds()
	if len(holds) != 2 || holds[0].Epoch != 1 || holds[0].EndedBy != coord.ControlJobEnded || holds[1].Epoch != 3 ||
		holds[1].Launch != second {
		t.Errorf("the carried round holds %+v, want the first job's hold ended job_ended and the second's", holds)
	}
	mustLaunched(t, s, run(turn))
	if ok, err := s.RecordBrowserHold(ctx, turn, endedHold(open, coord.ControlJobEnded)); err != nil || ok {
		t.Errorf("the end of a round before's hold = %v, %v; want false and no error", ok, err)
	}
	if holds, _ := mustGet(t, s, turn).RoundBrowserHolds(); holds != nil {
		t.Errorf("the new round holds %+v of the round before", holds)
	}
	decide(t, s, turn, everyJob(sandbox.Fence{}, sandbox.Active))
	job := mustGet(t, s, turn).LaunchID
	if ok, err := s.RecordBrowserHold(ctx, turn, browserHold(job, 4)); err != nil || ok {
		t.Errorf("a hold of a run whose ending is decided = %v, %v; want false and no error", ok, err)
	}
}

// THE ROUND KEEPS ITS HOLDS OLDEST FIRST, WHATEVER ORDER THEIR WRITES LAND IN.
// A write the store refused is asked again, and across a seat move two nodes
// write, so an older hold's write can land after a newer one's: each joins the
// round in its place by its start, and past sixteen the oldest goes, never the
// newest. Here seventeen land newest first.
//
// Mutation: append each hold at the end, and the round reads newest first and
// drops its newest.
func testTheRoundKeepsItsHoldsOldestFirstWhateverOrderTheirWritesLandIn(t *testing.T, s sandbox.PendingStore,
	_ coord.SandboxRuns) {

	ctx := t.Context()
	const turn = "t-browser-hold-order"
	job := mustLaunched(t, s, run(turn))
	for epoch := int64(sandbox.MaxBrowserHolds + 1); epoch >= 1; epoch-- {
		h := browserHold(job, epoch)
		if epoch%2 == 0 {
			h = endedHold(h, coord.ControlReleased)
		}
		if ok, err := s.RecordBrowserHold(ctx, turn, h); err != nil || !ok {
			t.Fatalf("RecordBrowserHold(%d) = %v, %v; want it held", epoch, ok, err)
		}
	}
	holds, dropped := mustGet(t, s, turn).RoundBrowserHolds()
	epochs := make([]int64, 0, len(holds))
	for _, h := range holds {
		epochs = append(epochs, h.Epoch)
	}
	want := make([]int64, 0, sandbox.MaxBrowserHolds)
	for epoch := int64(2); epoch <= sandbox.MaxBrowserHolds+1; epoch++ {
		want = append(want, epoch)
	}
	if !slices.Equal(epochs, want) || dropped != 1 {
		t.Errorf("the round keeps epochs %v and %d dropped, want %v and 1", epochs, dropped, want)
	}
}

// A HAND-BACK'S END KEEPS WHAT THE PERSON SAID THEY DID. The node holding the
// seat completes a hold it ended as a hand-back with the person's result,
// which the row keeps through the store for the round's review; a result on
// any other end is refused, and the note is no field of the record at all.
//
// Mutation: leave the result off the completed entry, or off the row's
// encoding, and the review reads a bare hand-back.
func testAHandBacksEndKeepsWhatThePersonSaidTheyDid(t *testing.T, s sandbox.PendingStore, _ coord.SandboxRuns) {
	ctx := t.Context()
	const turn = "t-browser-hold-handed"
	job := mustLaunched(t, s, run(turn))
	open := browserHold(job, 1)
	handed := endedHold(open, coord.ControlHandedBack)
	handed.Result = browser.HandBackCouldnt
	released := endedHold(browserHold(job, 2), coord.ControlReleased)
	released.Result = browser.HandBackDone
	if _, err := s.RecordBrowserHold(ctx, turn, released); err == nil {
		t.Errorf("a hold released with the result %q was recorded", released.Result)
	}
	for _, h := range []sandbox.BrowserHold{open, handed} {
		if ok, err := s.RecordBrowserHold(ctx, turn, h); err != nil || !ok {
			t.Fatalf("RecordBrowserHold(ended %v) = %v, %v; want it held", h.Ended(), ok, err)
		}
	}
	if holds, _ := mustGet(t, s, turn).RoundBrowserHolds(); len(holds) != 1 || !sameHold(holds[0], handed) {
		t.Errorf("the round holds %+v, want ada's hold handed back, saying she could not", holds)
	}
}

// sameHold reports whether two holds say the same, whatever zone their
// instants were read in.
func sameHold(a, b sandbox.BrowserHold) bool {
	return a.Launch == b.Launch && a.Epoch == b.Epoch && a.Seat == b.Seat && a.From.Equal(b.From) &&
		a.To.Equal(b.To) && a.EndedBy == b.EndedBy && a.Result == b.Result
}
