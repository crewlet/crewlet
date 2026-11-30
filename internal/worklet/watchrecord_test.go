package worklet_test

import (
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/check"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

func watchDefinition(task string) worklet.WatchRecord {
	until := wednesday.Add(48 * time.Hour)
	return worklet.WatchRecord{Watch: "w-1", Task: task, Event: worklet.WatchRegistered, Seat: "release",
		Every: 300, Until: &until, WakeOn: worklet.WakeOnChange, Said: "watching the latest deploy.yml run",
		Check: &check.Spec{Kind: check.KindVendorProbe, Integration: "github", Probe: "workflow_run",
			Target: map[string]string{"repo": "acme/web", "workflow": "deploy.yml"},
			Cond:   check.Condition{Op: check.OpChanged}}}
}

func itemWatches(t *testing.T, r *roundTrip, id string) []worklet.Watch {
	t.Helper()
	detail, err := r.reader.Task(t.Context(), id, worklet.DetailWants{}, statelog.Freshness{Level: statelog.ReadStale})
	if err != nil {
		t.Fatalf("read %s: %v", id, err)
	}
	return detail.Watches
}

// A WATCH'S RECORDS LAND ONCE AND IN ORDER: a definition published twice is
// one watch, a result is kept only while it runs and only past the one it
// holds, the first result kept is the baseline, and an end is final.
func TestAWatchKeepsItsFirstAndLatestResultUntilItEnds(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	if _, err := r.writer.CreateTask(t.Context(), "op-create", newTask("t-w"), nil); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	r.drain()
	def := watchDefinition("t-w")
	for _, op := range []string{"op-watch", "op-watch-again"} {
		if _, err := r.writer.RecordWatch(t.Context(), op, def); err != nil {
			t.Fatalf("RecordWatch: %v", err)
		}
	}
	result := func(op string, outcome check.Outcome, observed string, at time.Time) {
		t.Helper()
		if _, err := r.writer.RecordWatch(t.Context(), op, worklet.WatchRecord{Watch: "w-1", Task: "t-w",
			Event: worklet.WatchChanged, Result: &check.Result{Outcome: outcome, Observed: observed,
				Digest: observed, At: at}}); err != nil {
			t.Fatalf("RecordWatch %s: %v", op, err)
		}
	}
	result("op-r1", check.OutcomeUnknown, "in_progress", wednesday.Add(time.Minute))
	result("op-r2", check.OutcomePassed, "success", wednesday.Add(10*time.Minute))
	result("op-stale", check.OutcomeFailed, "failure", wednesday.Add(5*time.Minute))
	r.drain()

	watches := itemWatches(t, r, "t-w")
	if len(watches) != 1 {
		t.Fatalf("the item has %d watches, want the one registered twice", len(watches))
	}
	w := watches[0]
	if !w.Active() || w.Seat != "release" || w.Every != 300 || w.Check.Probe != "workflow_run" ||
		w.First == nil || w.First.Observed != "in_progress" || w.Last == nil || w.Last.Observed != "success" {
		t.Fatalf("the watch = %+v, want running, its first result kept and its latest the newest", w)
	}

	if _, err := r.writer.RecordWatch(t.Context(), "op-end", worklet.WatchRecord{Watch: "w-1", Task: "t-w",
		Event: worklet.WatchEnded, End: worklet.WatchStopped, By: "ada"}); err != nil {
		t.Fatalf("end: %v", err)
	}
	result("op-late", check.OutcomeFailed, "failure", wednesday.Add(time.Hour))
	if _, err := r.writer.RecordWatch(t.Context(), "op-end-again", worklet.WatchRecord{Watch: "w-1",
		Task: "t-w", Event: worklet.WatchEnded, End: worklet.WatchExpired}); err != nil {
		t.Fatalf("end again: %v", err)
	}
	r.drain()
	w = itemWatches(t, r, "t-w")[0]
	if w.Active() || w.End != worklet.WatchStopped || w.EndedBy != "ada" || w.Last.Observed != "success" {
		t.Fatalf("the ended watch = %+v, want stopped by ada and nothing kept after", w)
	}
	running, err := r.reader.ActiveWatches(t.Context(), "", 10, statelog.Freshness{Level: statelog.ReadStale})
	if err != nil || len(running) != 0 {
		t.Fatalf("running watches = %v, %v; want none", running, err)
	}
}

// A WATCH GOES WITH ITS ITEM: a purge removes it, and the duty no longer
// reads it.
func TestAPurgeTakesAnItemsWatches(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	if _, err := r.writer.CreateTask(t.Context(), "op-create", newTask("t-p"), nil); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	r.drain()
	if _, err := r.writer.RecordWatch(t.Context(), "op-watch", watchDefinition("t-p")); err != nil {
		t.Fatalf("RecordWatch: %v", err)
	}
	r.drain()
	fresh := statelog.Freshness{Level: statelog.ReadStale}
	if running, _ := r.reader.ActiveWatches(t.Context(), "", 10, fresh); len(running) != 1 {
		t.Fatalf("running watches before the purge = %v, want one", running)
	}
	if bySeat, all, err := r.reader.WatchCounts(t.Context(), "release", fresh); err != nil || bySeat != 1 || all != 1 {
		t.Fatalf("counts = %d, %d, %v; want one for the seat and the company", bySeat, all, err)
	}
	if _, err := r.writer.PurgeTask(t.Context(), "op-purge", "t-p", "ENG", "spam"); err != nil {
		t.Fatalf("PurgeTask: %v", err)
	}
	r.drain()
	if running, _ := r.reader.ActiveWatches(t.Context(), "", 10, fresh); len(running) != 0 {
		t.Fatalf("running watches after the purge = %v, want none", running)
	}
}

// A WATCH RECORD THAT CANNOT SAY WHAT IT RECORDS IS REFUSED before it is
// published.
func TestAWatchRecordIsHeldToItsEvent(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	noCheck := watchDefinition("t-x")
	noCheck.Check = nil
	badWake := watchDefinition("t-x")
	badWake.WakeOn = "sometimes"
	for name, rec := range map[string]worklet.WatchRecord{
		"no check":                noCheck,
		"a wake unknown":          badWake,
		"a change with no result": {Watch: "w", Task: "t-x", Event: worklet.WatchChanged},
		"an end with no reason":   {Watch: "w", Task: "t-x", Event: worklet.WatchEnded},
	} {
		if _, err := r.writer.RecordWatch(t.Context(), "op", rec); !errors.Is(err, worklet.ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
}

// A SEAT'S VERIFIED ANSWER IS KEPT ON ITS ITEM, and one it may not give is
// refused.
func TestASeatsVerifiedAnswerIsKeptOnItsItem(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	if _, err := r.writer.CreateTask(t.Context(), "op-create", newTask("t-v"), nil); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	r.drain()
	answer := worklet.Verification{Outcome: check.OutcomePassed, Evidence: "the log shows EXPERIMENT_FLAG=variant",
		By: "release", At: wednesday}
	if _, err := r.writer.UpdateTask(t.Context(), "op-verify", "t-v", "ENG", 0,
		worklet.TaskPatch{Verified: &answer}, worklet.ChangeFields, nil); err != nil {
		t.Fatalf("verify: %v", err)
	}
	r.drain()
	if got := oneTask(t, r, "t-v").Verified; got == nil || *got != answer {
		t.Fatalf("the item's answer = %+v, want %+v", got, answer)
	}
	for _, bad := range []worklet.Verification{
		{Outcome: check.OutcomeError, By: "release", At: wednesday},
		{Outcome: check.OutcomePassed, Evidence: "line one\nline two", By: "release", At: wednesday},
		{Outcome: check.OutcomePassed},
	} {
		if _, err := r.writer.UpdateTask(t.Context(), "op-bad", "t-v", "ENG", 0,
			worklet.TaskPatch{Verified: &bad}, worklet.ChangeFields, nil); !errors.Is(err, worklet.ErrInvalid) {
			t.Errorf("answer %+v: %v, want ErrInvalid", bad, err)
		}
	}
}
