package worklet_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// watchEnd is a registration's end, minted on a whole microsecond as the
// registering node mints it (watch's Registration.End).
func watchEnd(d time.Duration) fleettime.Deadline {
	at := wednesday.Add(123457 * time.Microsecond)
	return fleettime.New(func() time.Time { return at }, nil).DeadlineIn(d)
}

func watchDefinition(task string) worklet.WatchRecord {
	until := watchEnd(48 * time.Hour)
	return worklet.WatchRecord{Watch: "w-1", Task: task, Event: worklet.WatchRegistered, Seat: "release",
		Every: 300, Until: &until, WakeOn: worklet.WakeOnChange, Said: "watching the latest deploy.yml run",
		Check: json.RawMessage(`{"kind":"vendor_probe","integration":"github","probe":"workflow_run",` +
			`"target":{"repo":"acme/web","workflow":"deploy.yml"},"cond":{"op":"changed"}}`)}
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
// holds, the first result kept that is not an error is the baseline, and an
// end is final. Mutation: keep an errored run as the baseline and this fails.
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
	result := func(op string, outcome, observed string, at time.Time) {
		t.Helper()
		if _, err := r.writer.RecordWatch(t.Context(), op, worklet.WatchRecord{Watch: "w-1", Task: "t-w",
			Event: worklet.WatchChanged, Result: &worklet.WatchResult{Outcome: outcome, Observed: observed,
				Digest: observed, At: at}}); err != nil {
			t.Fatalf("RecordWatch %s: %v", op, err)
		}
	}
	result("op-r0", worklet.WatchRunErrored, "", wednesday.Add(30*time.Second))
	result("op-r1", "unknown", "in_progress", wednesday.Add(time.Minute))
	result("op-r2", "passed", "success", wednesday.Add(10*time.Minute))
	result("op-stale", "failed", "failure", wednesday.Add(5*time.Minute))
	r.drain()

	watches := itemWatches(t, r, "t-w")
	if len(watches) != 1 {
		t.Fatalf("the item has %d watches, want the one registered twice", len(watches))
	}
	w := watches[0]
	if !w.Until.Equal(*def.Until) {
		t.Fatalf("the watch ends %s, want the %s its record carried", w.Until.Shown(), def.Until.Shown())
	}
	if !w.Active() || w.Seat != "release" || w.Every != 300 || !strings.Contains(string(w.Check), `"probe":"workflow_run"`) ||
		w.First == nil || w.First.Observed != "in_progress" || w.Last == nil || w.Last.Observed != "success" {
		t.Fatalf("the watch = %+v, want running, its first result kept and its latest the newest", w)
	}

	if _, err := r.writer.RecordWatch(t.Context(), "op-end", worklet.WatchRecord{Watch: "w-1", Task: "t-w",
		Event: worklet.WatchEnded, End: worklet.WatchStopped, By: "ada"}); err != nil {
		t.Fatalf("end: %v", err)
	}
	result("op-late", "failed", "failure", wednesday.Add(time.Hour))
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
	answer := worklet.Verification{Outcome: worklet.VerifiedPassed, Evidence: "the log shows EXPERIMENT_FLAG=variant",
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
		{Outcome: "error", By: "release", At: wednesday},
		{Outcome: worklet.VerifiedPassed, Evidence: "line one\nline two", By: "release", At: wednesday},
		{Outcome: worklet.VerifiedPassed},
	} {
		if _, err := r.writer.UpdateTask(t.Context(), "op-bad", "t-v", "ENG", 0,
			worklet.TaskPatch{Verified: &bad}, worklet.ChangeFields, nil); !errors.Is(err, worklet.ErrInvalid) {
			t.Errorf("answer %+v: %v, want ErrInvalid", bad, err)
		}
	}
}

// A WATCH'S END ENCODES AS ITS TIME DID: a record an older build wrote and
// one this build writes carry the same bytes, and decode to the same end.
func TestAWatchsEndEncodesAsItsTimeDid(t *testing.T) {
	t.Parallel()
	rec := watchDefinition("t-w")
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	const want = `"until":"2031-04-18T14:30:00.123457Z"`
	if !strings.Contains(string(raw), want) {
		t.Fatalf("the record encodes %s, want %s", raw, want)
	}
	var back worklet.WatchRecord
	if err := json.Unmarshal(raw, &back); err != nil || back.Until == nil || !back.Until.Equal(*rec.Until) {
		t.Fatalf("the record decodes to %v (%v), want its end %s", back.Until, err, rec.Until.Shown())
	}
	w, err := json.Marshal(worklet.Watch{Until: *rec.Until})
	if err != nil || !strings.Contains(string(w), want) {
		t.Fatalf("the watch encodes %s (%v), want %s", w, err, want)
	}
}

// A WATCH'S END IS NEVER SHORTENED BY ITS ROW: the row keeps microseconds,
// so a definition whose until is finer is refused rather than kept early.
func TestAWatchEndFinerThanItsRowIsRefused(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	if _, err := r.writer.CreateTask(t.Context(), "op-create", newTask("t-w"), nil); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	r.drain()
	def := watchDefinition("t-w")
	fine := def.Until.Plus(time.Nanosecond)
	def.Until = &fine
	if _, err := r.writer.RecordWatch(t.Context(), "op-fine", def); err == nil ||
		!strings.Contains(err.Error(), "finer than the microsecond") {
		t.Fatalf("a nanosecond until was written (%v), want it refused", err)
	}
}
