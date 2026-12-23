package duty_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/advisor/duty"
	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// recordOf is the record l holds for run, nil where it holds none.
func recordOf(l *fakeLog, run string) *duty.Run {
	if i := slices.IndexFunc(l.runs, func(r duty.Run) bool { return r.ID == run }); i >= 0 {
		return &l.runs[i]
	}
	return nil
}

// heardAt writes run's lines at each instant, as a holder that stopped left
// them, each carrying the first as the run's start.
func heardAt(t *testing.T, l *fakeLog, run string, at ...time.Time) {
	t.Helper()
	for _, a := range at {
		if err := l.Progress(t.Context(), run, fleettime.StoredStarted(at[0]), duty.Line{At: a,
			Step: advisordomain.ProgressNote, Text: "reading capacity"}); err != nil {
			t.Fatal(err)
		}
	}
}

// AN ORPHANED SLOT RUN IS RECORDED INTERRUPTED ON THE NEXT TICK: a deep run of
// an earlier slot that left lines and no record is closed as interrupted, from
// the start its lines carry to the closer's reading, saying why, whether or not
// a model is assigned, and the slot's own run starts fresh. Mutation: leave it, and it reads as
// running until its lines' retention.
func TestAnOrphanedSlotRunIsRecordedInterruptedOnTheNextTick(t *testing.T) {
	t.Parallel()
	began := time.Date(2030, 1, 6, 3, 0, 0, 0, time.UTC)
	for _, assigned := range []bool{true, false} {
		l := &fakeLog{}
		heardAt(t, l, "orphan", began, began.Add(7*time.Minute))
		d := newDuty(l, &fakeReader{signature: "r1"}, nil, &clock{now: start})
		deep := &fakeDeep{assigned: assigned, release: make(chan struct{})}
		close(deep.release)
		d.Deep = deep
		step(t, d)
		d.WaitDeep()
		got, closed := recordOf(l, "orphan"), advisor.FleetReading(d.Fleet).Started()
		if got == nil || got.Status != duty.RunInterrupted || got.Kind != advisordomain.RunKindDeep ||
			got.Trigger != duty.TriggerSchedule || !got.StartedAt.Shown().Equal(began) || !got.EndedAt.Equal(closed) {
			t.Fatalf("assigned %v: the orphan's record = %+v, want it interrupted from its start to the close",
				assigned, got)
		}
		if model, _ := got.Model.(map[string]any); model["reason"] != duty.InterruptedSaid {
			t.Errorf("assigned %v: the record says %v, want why in plain words", assigned, got.Model)
		}
		if assigned && (deep.runs != 1 || deep.resumed[0] != "" || recordOf(l, "run-1") == nil) {
			t.Errorf("the slot's own run ran %d times, handed %q; want it once, fresh, under a new id",
				deep.runs, deep.resumed)
		}
	}
}

// awayCheckpoints is the advisor log answering nothing of where a run stood until it is back.
type awayCheckpoints struct {
	*fakeLog
	back atomic.Bool
}

func (l *awayCheckpoints) Resume(ctx context.Context, run string) (json.RawMessage, error) {
	if !l.back.Load() {
		return nil, errAway
	}
	return l.fakeLog.Resume(ctx, run)
}

// stoodAt is a checkpoint of a run that had spent of its bounds.
const stoodAt = `{"agenda":[],"reads":[],"so_far":{"tokens_before":1200000,"minutes":12.5,"rounds":30,` +
	`"bounds":{"tokens":2000000,"minutes":20,"rounds":80}}}`

// A RUN NOBODY HOLDS IS CLOSED SAYING WHAT IT HAD SPENT, by the newest checkpoint it left, since
// the company was charged for it. While the log does not answer for that it is left to a later
// tick. Mutations: close it without; close it while the log is away.
func TestARunNobodyHoldsIsClosedSayingWhatItHadSpent(t *testing.T) {
	t.Parallel()
	began := time.Date(2030, 1, 6, 3, 0, 0, 0, time.UTC)
	l := &fakeLog{checkpoints: map[string]json.RawMessage{"orphan": json.RawMessage(stoodAt)}}
	heardAt(t, l, "orphan", began, began.Add(7*time.Minute))
	d, away := newDuty(l, &fakeReader{signature: "r1"}, nil, &clock{now: start}), &awayCheckpoints{fakeLog: l}
	d.Log = away
	if err := d.Step(t.Context()); !errors.Is(err, errAway) || recordOf(l, "orphan") != nil {
		t.Fatalf("with the log away: %v, record %+v; want that said and the run left", err, recordOf(l, "orphan"))
	}
	away.back.Store(true)
	step(t, d)
	got := recordOf(l, "orphan")
	if got == nil || got.Status != duty.RunInterrupted {
		t.Fatalf("the orphan's record = %+v, want it interrupted", got)
	}
	said, err := json.Marshal(got.Model)
	want := `{"bounds":{"tokens":2000000,"minutes":20,"rounds":80},"minutes":12.5,"reason":"` + duty.InterruptedSaid +
		`","status":"failed","tokens_before":1200000}`
	if err != nil || string(said) != want {
		t.Errorf("the record says %s (%v), want %s", said, err, want)
	}
}

// A TAKEOVER THE LOG DOES NOT ANSWER FAILS, NEVER STARTS OVER, which would spend the run's bounds
// again; it says what the run before it spent wherever that was read. Mutations: go on without
// the checkpoint; leave what it says out of the record.
func TestATakeoverTheLogDoesNotAnswerIsNotStartedOver(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		over func(*fakeLog) duty.Log
		says bool
	}{
		"where the run stood is unread": {func(l *fakeLog) duty.Log { return &awayCheckpoints{fakeLog: l} }, false},
		"the findings are unread":       {func(l *fakeLog) duty.Log { return &fickleLog{fakeLog: l, away: readFindings} }, true},
	} {
		l := &fakeLog{checkpoints: map[string]json.RawMessage{"pressed": json.RawMessage(stoodAt)},
			requested: []duty.Request{{Run: "pressed", By: "owner", Kind: advisordomain.RunKindDeep}}}
		d, deep := newDuty(l, &fakeReader{signature: "r1"}, nil, &clock{now: start}), &paidDeep{run: concluded()}
		d.Log, d.Deep = tc.over(l), deep
		_ = d.Step(t.Context())
		d.WaitDeep()
		got := recordOf(l, "pressed")
		if deep.runs != 0 || got == nil || got.Status != duty.RunFailed {
			t.Fatalf("%s: the model ran %d times, recorded as %+v; want it failed without the model", name, deep.runs, got)
		}
		model, _ := got.Model.(map[string]any)
		if _, says := model["tokens_before"]; says != tc.says || model["reason"] == nil {
			t.Errorf("%s: the record says %v, want why, and what was spent: %t", name, model, tc.says)
		}
	}
}

// AN ORPHAN OF THE CURRENT SLOT IS RESUMED UNDER ITS OWN ID: a deep run begun
// within the slot whose holder stopped, while no deep run has concluded since,
// goes on from its checkpoint under its id, recorded once as begun when it
// began, its new lines carrying that start, and no second run starts.
// Mutations: start the slot's run under a new id, and the company pays for the
// answered items again while the orphan reads as running; carry the resumer's
// own start, and a third holder closing it shows it begun at the takeover.
func TestAnOrphanOfTheCurrentSlotIsResumedUnderItsOwnId(t *testing.T) {
	t.Parallel()
	slot := time.Date(2030, 1, 9, 3, 0, 0, 0, time.UTC)
	l := &fakeLog{checkpoints: map[string]json.RawMessage{"orphan": json.RawMessage(`{"agenda":[],"run":0}`)}}
	heardAt(t, l, "orphan", slot, slot.Add(10*time.Minute))
	c := &clock{now: slot.Add(30 * time.Minute)}
	d := newDuty(l, &fakeReader{signature: "r1"}, nil, c)
	deep := &fakeDeep{assigned: true, release: make(chan struct{})}
	close(deep.release)
	d.Deep = deep
	step(t, d)
	d.WaitDeep()
	if deep.runs != 1 || deep.resumed[0] != `{"agenda":[],"run":0}` {
		t.Fatalf("the deep run ran %d times, handed %q; want once, from the orphan's checkpoint", deep.runs, deep.resumed)
	}
	got := recordOf(l, "orphan")
	if got == nil || got.Status != duty.RunDone || !got.StartedAt.Shown().Equal(slot) || len(l.runs) != 1 {
		t.Errorf("runs = %+v, want the orphan recorded once as done, begun at its first line", l.runs)
	}
	l.mu.Lock()
	carried := l.started["orphan"]
	l.mu.Unlock()
	if !carried.Shown().Equal(slot) {
		t.Errorf("the resumed run's lines carry the start %v, want its own %v", carried.Shown(), slot)
	}
	step(t, d)
	d.WaitDeep()
	if deep.runs != 1 {
		t.Errorf("the slot ran %d deep runs, want the one taken over", deep.runs)
	}
}

// A KEPT UNRECORDED SLOT RUN IS RECORDED AGAIN, never closed or run again: a
// slot's deep run whose record the log could not take is this holder's, so
// while the log is down it is neither taken over nor closed, and the first
// tick the log takes records writes it. Mutation: record kept runs only for a
// press, and a slot's run reads as running until the next holder closes it.
func TestAKeptUnrecordedSlotRunIsRecordedAgain(t *testing.T) {
	t.Parallel()
	l, c := &fakeLog{}, &clock{now: time.Date(2030, 1, 9, 3, 30, 0, 0, time.UTC)}
	d := newDuty(l, &fakeReader{signature: "r1"}, nil, c)
	down := &refusingLog{fakeLog: l, down: true}
	d.Log = down
	deep := &fakeDeep{assigned: true, release: make(chan struct{})}
	close(deep.release)
	d.Deep = deep
	step(t, d)
	d.WaitDeep()
	if recordOf(l, "run-1") != nil {
		t.Fatalf("with the log down the slot's run was recorded: %+v", l.runs)
	}
	if err := d.Step(t.Context()); err == nil {
		t.Error("a tick that could not record the kept run said nothing")
	}
	d.WaitDeep()
	down.mu.Lock()
	down.down = false
	down.mu.Unlock()
	step(t, d)
	d.WaitDeep()
	got := recordOf(l, "run-1")
	if deep.runs != 1 || got == nil || got.Status != duty.RunFailed || got.Kind != advisordomain.RunKindDeep {
		t.Errorf("the slot ran %d deep runs and recorded %+v, want it run once and its kept record written",
			deep.runs, got)
	}
}

// A PRESSED RUN IS RESUMED, NEVER CLOSED: a press whose holder stopped mid-run
// keeps its request, and the next holder runs it from the checkpoint it left,
// recording it once as the press. Mutation: close it as interrupted, and the
// person's press is answered with nothing.
func TestAPressedRunIsResumedNeverClosed(t *testing.T) {
	t.Parallel()
	l := &fakeLog{checkpoints: map[string]json.RawMessage{"pressed": json.RawMessage(`{"agenda":[],"run":0}`)},
		requested: []duty.Request{{Run: "pressed", By: "owner", Kind: advisordomain.RunKindDeep}}}
	heardAt(t, l, "pressed", start.Add(-10*time.Minute))
	d := newDuty(l, &fakeReader{signature: "r1"}, nil, &clock{now: start})
	deep := &fakeDeep{assigned: true, release: make(chan struct{})}
	close(deep.release)
	d.Deep = deep
	step(t, d)
	d.WaitDeep()
	got := recordOf(l, "pressed")
	if deep.runs != 1 || deep.resumed[0] != `{"agenda":[],"run":0}` || got == nil ||
		got.Status == duty.RunInterrupted || got.Trigger != duty.TriggerPerson || len(l.runs) != 1 {
		t.Errorf("runs = %+v (deep runs %d, handed %q), want the press resumed and recorded once as the press",
			l.runs, deep.runs, deep.resumed)
	}
}

// A HOLDER WHOSE RENEWALS FAIL FOR THE LEASE'S TTL CANCELS ITS DEEP RUN, and
// one whose run ends past its last claim's TTL records nothing: a peer may hold
// the lease by then and close or resume the run. A renewal failing within the
// TTL leaves the run going. Mutation: keep the run going while renewals fail,
// and two holders write one run.
func TestAHolderWhoseRenewalsFailForTheLeaseTTLCancelsItsDeepRun(t *testing.T) {
	t.Parallel()
	slot := time.Date(2030, 1, 9, 3, 30, 0, 0, time.UTC)
	l, c := &fakeLog{}, &clock{now: slot}
	d := newDuty(l, &fakeReader{signature: "r1"}, nil, c)
	deep := &fakeDeep{assigned: true, release: make(chan struct{}), wrote: make(chan struct{}, 1)}
	d.Deep = deep
	var renew error
	d.Claim = func(context.Context) (bool, error) { return renew == nil, renew }
	step(t, d)
	<-deep.wrote
	renew = errors.New("coord: the store is unreachable")
	c.now = slot.Add(duty.LeaseTTL - time.Second)
	err := d.Step(t.Context())
	deep.mu.Lock()
	canceled := deep.canceled
	deep.mu.Unlock()
	if err == nil || canceled {
		t.Fatalf("a renewal failing within the TTL: %v, canceled %v; want the error and the run going", err, canceled)
	}
	c.now = slot.Add(duty.LeaseTTL)
	if err := d.Step(t.Context()); err == nil {
		t.Fatal("a failed renewal answered no error")
	}
	d.WaitDeep()
	deep.mu.Lock()
	canceled = deep.canceled
	deep.mu.Unlock()
	if !canceled || len(l.runs) != 0 {
		t.Errorf("after renewals failed for the TTL: canceled %v, runs %+v; want it stopped, nothing recorded",
			canceled, l.runs)
	}

	// A RUN ENDING PAST ITS LAST CLAIM'S TTL, before any tick noticed.
	l2, c2 := &fakeLog{}, &clock{now: slot}
	d2 := newDuty(l2, &fakeReader{signature: "r1"}, nil, c2)
	deep2 := &fakeDeep{assigned: true, release: make(chan struct{}), wrote: make(chan struct{}, 1)}
	d2.Deep = deep2
	d2.Claim = func(context.Context) (bool, error) { return true, nil }
	step(t, d2)
	<-deep2.wrote
	c2.now = slot.Add(duty.LeaseTTL + time.Minute)
	close(deep2.release)
	d2.WaitDeep()
	if len(l2.runs) != 0 || len(l2.recorded) != 0 {
		t.Errorf("a run ending past its lease wrote runs %+v and steps %+v, want nothing", l2.runs, l2.recorded)
	}
}
