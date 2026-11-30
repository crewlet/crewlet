package watch_test

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/check"
	"github.com/crewlet/crewlet/internal/watch"
	"github.com/crewlet/crewlet/internal/worklet"
)

var now = time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

func probeSpec() check.Spec {
	return check.Spec{Kind: check.KindVendorProbe, Integration: "github", Probe: "workflow_run",
		Target: map[string]string{"repo": "acme/web", "workflow": "deploy.yml"},
		Cond:   check.Condition{Op: check.OpEquals, Value: "success"}}
}

func registration() watch.Registration {
	return watch.Registration{Item: "t-1", Seat: "release", Check: probeSpec(), Every: 5 * time.Minute,
		Until: now.Add(48 * time.Hour), WakeOn: worklet.WakeOnChange}
}

// THE WATCH CAPS HOLD: the shortest cadence per kind, the longest watch, ten
// a seat and two hundred a company, and kinds that would read as a person or
// cost a model turn are never watched.
func TestTheWatchCapsHold(t *testing.T) {
	t.Parallel()
	if err := registration().Validate(now, watch.Running{Seat: 9, Company: 199}); err != nil {
		t.Fatalf("a registration inside every cap refused: %v", err)
	}
	refused := map[string]struct {
		edit func(*watch.Registration)
		run  watch.Running
		want error
	}{
		"a probe every minute":     {func(r *watch.Registration) { r.Every = time.Minute }, watch.Running{}, watch.ErrInvalid},
		"fifteen days":             {func(r *watch.Registration) { r.Until = now.Add(15 * 24 * time.Hour) }, watch.Running{}, watch.ErrInvalid},
		"an until passed":          {func(r *watch.Registration) { r.Until = now.Add(-time.Minute) }, watch.Running{}, watch.ErrInvalid},
		"an eleventh for the seat": {func(*watch.Registration) {}, watch.Running{Seat: 10}, watch.ErrCap},
		"the company's 201st":      {func(*watch.Registration) {}, watch.Running{Company: 200}, watch.ErrCap},
		"an agent check": {func(r *watch.Registration) {
			r.Check = check.Spec{Kind: check.KindAgent, Seat: "release", Ask: "Verify it"}
		}, watch.Running{}, watch.ErrNotWatchable},
		"an engine read": {func(r *watch.Registration) {
			r.Check = check.Spec{Kind: check.KindEngineRead, Route: "GET /worklet/items/{key}"}
		}, watch.Running{}, watch.ErrNotWatchable},
		"a requirement": {func(r *watch.Registration) {
			r.Check = check.Spec{Kind: check.KindRequirement, Integration: "google_play", Requirement: "x"}
		}, watch.Running{}, watch.ErrNotWatchable},
		"a wake unknown": {func(r *watch.Registration) { r.WakeOn = "sometimes" }, watch.Running{}, watch.ErrInvalid},
	}
	for name, c := range refused {
		r := registration()
		c.edit(&r)
		if err := r.Validate(now, c.run); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	url := registration()
	url.Check = check.Spec{Kind: check.KindPublicURL, URL: &check.URL{Host: "status.acme.example"},
		Cond: check.Condition{Op: check.OpEquals, Value: "200"}}
	if err := url.Validate(now, watch.Running{}); err != nil {
		t.Errorf("a public URL every five minutes refused: %v", err)
	}
}

// A WATCH'S NEXT RUN is its cadence within a tenth either way, stretched by a
// rate limit's backoff.
func TestAWatchRunsAtItsCadenceWithinItsJitter(t *testing.T) {
	t.Parallel()
	rnd := rand.New(rand.NewPCG(1, 2))
	for range 200 {
		for _, backoff := range []int{0, 1, 2, 4} {
			got := watch.Next(now, 5*time.Minute, backoff, rnd)
			base := 5 * time.Minute * time.Duration(max(backoff, 1))
			//fixedwait:stated the test's constant now and the run Next computed from it
			if got.Before(now.Add(base*9/10)) || got.After(now.Add(base*11/10)) {
				t.Fatalf("backoff %d: next run at %s, want within a tenth of %s after %s", backoff, got, base, now)
			}
		}
	}
	if said := watch.Said(probeSpec()); said != "watching github workflow run of acme/web deploy.yml" {
		t.Errorf("Said = %q", said)
	}
}

// fakeTracker is the tracker as the duty sees it.
type fakeTracker struct {
	watches []worklet.Watch
	busy    bool
	records []worklet.WatchRecord
	woken   []string
	ops     []string
}

func (f *fakeTracker) ActiveWatches(_ context.Context, after string, limit int) ([]worklet.Watch, error) {
	var out []worklet.Watch
	for _, w := range f.watches {
		if w.Active() && w.ID > after && len(out) < limit {
			out = append(out, w)
		}
	}
	return out, nil
}

func (f *fakeTracker) InProgress(context.Context, string) (bool, error) { return f.busy, nil }

// RecordWatch applies a record the way the applier does: a change keeps the
// first and the latest result, an end stops the watch.
func (f *fakeTracker) RecordWatch(_ context.Context, opID string, rec worklet.WatchRecord) error {
	f.records, f.ops = append(f.records, rec), append(f.ops, opID)
	for i := range f.watches {
		w := &f.watches[i]
		if w.ID != rec.Watch || !w.Active() {
			continue
		}
		switch rec.Event {
		case worklet.WatchChanged:
			if w.First == nil && rec.Result.Outcome != worklet.WatchRunErrored {
				w.First = rec.Result
			}
			w.Last = rec.Result
		case worklet.WatchEnded:
			at := now
			w.Ended, w.End = &at, rec.End
		}
	}
	return nil
}

func (f *fakeTracker) Wake(_ context.Context, _, item, said string) error {
	f.woken = append(f.woken, item+": "+said)
	return nil
}

type memSchedule map[string]watch.Run

func (m memSchedule) Run(_ context.Context, id string) (watch.Run, bool, error) {
	r, ok := m[id]
	return r, ok, nil
}
func (m memSchedule) SetRun(_ context.Context, id string, r watch.Run) error { m[id] = r; return nil }
func (m memSchedule) DropRun(_ context.Context, id string) error             { delete(m, id); return nil }

// scripted answers one result per run, and counts the runs; it is the only
// thing the duty calls, so a run is never a model turn.
type scripted struct {
	results []check.Result
	errs    []error
	runs    int
}

func (s *scripted) Evaluate(context.Context, string, check.Spec, *check.Result) (check.Result, error) {
	i := s.runs
	s.runs++
	var err error
	if i < len(s.errs) {
		err = s.errs[i]
	}
	r := s.results[min(i, len(s.results)-1)]
	return r, err
}

func newDuty(tr *fakeTracker, ev watch.Evaluator, clock *time.Time) *watch.Duty {
	return &watch.Duty{Watches: tr, Schedule: memSchedule{}, Check: ev, Now: func() time.Time { return *clock },
		Rand: rand.New(rand.NewPCG(3, 4)), Limited: func(err error) bool { return strings.Contains(err.Error(), "429") }}
}

func running(wakeOn worklet.WakeOn) worklet.Watch {
	spec, _ := json.Marshal(probeSpec())
	return worklet.Watch{ID: "w-1", Task: "t-1", Seat: "release", Check: spec, Every: 300,
		Until: now.Add(48 * time.Hour), WakeOn: wakeOn}
}

func result(outcome check.Outcome, digest string) check.Result {
	return check.Result{Outcome: outcome, Said: "The latest run of deploy.yml is " + digest + ".",
		Observed: digest, Digest: digest}
}

// A WATCH WAKES ITS ITEM ONLY ON A CHANGE: the first reading is kept, the
// same reading again writes nothing and wakes nobody, and the first that
// differs is recorded, wakes the item once and ends the watch.
func TestAWatchWakesItsItemOnlyOnAChange(t *testing.T) {
	t.Parallel()
	clock := now
	tr := &fakeTracker{watches: []worklet.Watch{running(worklet.WakeOnChange)}, busy: true}
	ev := &scripted{results: []check.Result{result(check.OutcomeFailed, "in_progress"),
		result(check.OutcomeFailed, "in_progress"), result(check.OutcomeFailed, "in_progress"),
		result(check.OutcomePassed, "success")}}
	d := newDuty(tr, ev, &clock)
	for i := range 4 {
		if _, err := d.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
		if i < 3 && len(tr.woken) != 0 {
			t.Fatalf("run %d woke the item on an unchanged reading", i+1)
		}
		clock = clock.Add(6 * time.Minute)
	}
	if ev.runs != 4 || len(tr.woken) != 1 || !strings.HasPrefix(tr.woken[0], "t-1: Watch: The latest run") {
		t.Fatalf("runs %d, woken %v; want four runs and one wake", ev.runs, tr.woken)
	}
	var events []worklet.WatchEvent
	for _, r := range tr.records {
		events = append(events, r.Event)
	}
	if !slices.Equal(events, []worklet.WatchEvent{worklet.WatchChanged, worklet.WatchChanged, worklet.WatchEnded}) {
		t.Fatalf("records %v, want the first reading, the change, and the end", events)
	}
	if tr.watches[0].End != worklet.WatchWoke {
		t.Errorf("the watch ended %q, want woke", tr.watches[0].End)
	}
	clock = clock.Add(time.Hour)
	if _, err := d.Tick(context.Background()); err != nil || ev.runs != 4 {
		t.Errorf("an ended watch ran again: %d runs, %v", ev.runs, err)
	}
}

// A WATCH RUNS NO MODEL TURN, AND NOT BEFORE ITS TIME: a tick before its next
// run calls nothing, and a pass or fail wake fires on its outcome alone.
func TestAWatchRunsNoModelTurn(t *testing.T) {
	t.Parallel()
	clock := now
	tr := &fakeTracker{watches: []worklet.Watch{running(worklet.WakeOnPass)}, busy: true}
	ev := &scripted{results: []check.Result{result(check.OutcomeFailed, "a"), result(check.OutcomePassed, "a")}}
	d := newDuty(tr, ev, &clock)
	_, _ = d.Tick(context.Background())
	clock = clock.Add(time.Minute)
	_, _ = d.Tick(context.Background())
	if ev.runs != 1 {
		t.Fatalf("a tick before the next run ran the check: %d runs", ev.runs)
	}
	clock = clock.Add(5 * time.Minute)
	_, _ = d.Tick(context.Background())
	if ev.runs != 2 || len(tr.woken) != 1 {
		t.Fatalf("runs %d, woken %v; want a wake on the passed run", ev.runs, tr.woken)
	}
}

// A WATCH ENDS WITH ITS TIME OR ITS ITEM, and a vendor's rate limit stretches
// its cadence instead of failing it.
func TestAWatchEndsWithItsUntilOrItsItemAndBacksOffARateLimit(t *testing.T) {
	t.Parallel()
	clock := now
	tr := &fakeTracker{watches: []worklet.Watch{running(worklet.WakeOnChange)}, busy: true}
	ev := &scripted{results: []check.Result{result(check.OutcomeFailed, "a")},
		errs: []error{errors.New("github: 429 rate limited")}}
	d := newDuty(tr, ev, &clock)
	_, _ = d.Tick(context.Background())
	sched := d.Schedule.(memSchedule)
	//fixedwait:stated the test's constant now and the next run the duty computed from its fake clock
	if r := sched["w-1"]; r.Backoff != 2 || r.Next.Before(now.Add(9*time.Minute)) {
		t.Fatalf("after a rate limit the run is %+v, want its cadence doubled", r)
	}
	if len(tr.woken) != 0 {
		t.Fatal("a failed run woke the item")
	}

	tr.busy = false
	clock = clock.Add(20 * time.Minute)
	_, _ = d.Tick(context.Background())
	if tr.watches[0].End != worklet.WatchLeft {
		t.Errorf("a watch whose item left in progress ended %q, want left", tr.watches[0].End)
	}

	tr2 := &fakeTracker{watches: []worklet.Watch{running(worklet.WakeOnChange)}, busy: true}
	late := now.Add(49 * time.Hour)
	d2 := newDuty(tr2, &scripted{results: []check.Result{result(check.OutcomeFailed, "a")}}, &late)
	_, _ = d2.Tick(context.Background())
	if tr2.watches[0].End != worklet.WatchExpired || len(tr2.woken) != 0 {
		t.Errorf("a watch past its until ended %q with wakes %v, want expired and none", tr2.watches[0].End, tr2.woken)
	}
}

// A KEPT RESULT IS A CHECK'S RESULT: worklet keeps check.Result's fields under
// the same JSON names, so a watch's record and the rail read what the check said.
func TestAKeptResultIsTheChecksResult(t *testing.T) {
	t.Parallel()
	ck, kept := reflect.TypeFor[check.Result](), reflect.TypeFor[worklet.WatchResult]()
	if ck.NumField() != kept.NumField() {
		t.Fatalf("check.Result has %d fields and worklet.WatchResult %d", ck.NumField(), kept.NumField())
	}
	for i := range ck.NumField() {
		a, b := ck.Field(i), kept.Field(i)
		if a.Name != b.Name || a.Tag.Get("json") != b.Tag.Get("json") {
			t.Errorf("field %d: check.Result %s %q, worklet.WatchResult %s %q", i, a.Name, a.Tag.Get("json"),
				b.Name, b.Tag.Get("json"))
		}
	}
	r := check.Result{Outcome: check.OutcomePassed, Said: "s", Observed: "200", Digest: "d", At: now}
	if got := watch.Read(watch.Kept(r)); got == nil || *got != r {
		t.Errorf("a result kept and read back = %+v, want %+v", got, r)
	}
	for _, o := range worklet.VerifiedOutcomes {
		if !check.Outcome(o).Valid() || check.Outcome(o) == check.OutcomeError {
			t.Errorf("a seat's answer %q is not one of check's outcomes a seat may give", o)
		}
	}
	if worklet.WatchRunErrored != string(check.OutcomeError) {
		t.Errorf("worklet keeps %q out of a watch's baseline, and check's error is %q",
			worklet.WatchRunErrored, check.OutcomeError)
	}
}

// A READING THAT HAS NOT SETTLED IS NO CHANGE: a run still in progress, or one
// that errored, wakes nothing for change, pass or fail, and is never the
// baseline a settled reading is judged against; the settled reading that
// differs from the first wakes the item. Mutation: let a pending result wake,
// or keep an errored run as the first, and this fails.
func TestAReadingThatHasNotSettledIsNoChange(t *testing.T) {
	t.Parallel()
	for _, wakeOn := range []worklet.WakeOn{worklet.WakeOnChange, worklet.WakeOnPass, worklet.WakeOnFail} {
		first := result(check.OutcomePassed, "success")
		w := running(wakeOn)
		w.First = watch.Kept(first)
		for _, r := range []check.Result{result(check.OutcomePending, "in_progress"),
			result(check.OutcomeUnknown, "queued"), result(check.OutcomeError, "")} {
			if watch.Wakes(w, r) {
				t.Errorf("wake_on %s: a %s reading woke the item", wakeOn, r.Outcome)
			}
		}
	}

	clock := now
	tr := &fakeTracker{watches: []worklet.Watch{running(worklet.WakeOnChange)}, busy: true}
	ev := &scripted{results: []check.Result{{Outcome: check.OutcomeError, Said: "The read failed."},
		result(check.OutcomeFailed, "failure"), result(check.OutcomePending, "in_progress"),
		result(check.OutcomeFailed, "failure"), result(check.OutcomePassed, "success")}}
	d := newDuty(tr, ev, &clock)
	for i := range 5 {
		if _, err := d.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
		if i < 4 && len(tr.woken) != 0 {
			t.Fatalf("run %d woke the item: %v", i+1, tr.woken)
		}
		clock = clock.Add(6 * time.Minute)
	}
	if len(tr.woken) != 1 || !strings.Contains(tr.woken[0], "success") {
		t.Fatalf("woken %v, want one wake on the settled reading that differs from the first", tr.woken)
	}
}
