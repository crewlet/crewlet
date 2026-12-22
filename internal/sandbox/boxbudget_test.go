package sandbox_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// admitting starts an admission of weight that has to wait, returning the
// channel its admission lands on once it is in the queue.
func admitting(ctx context.Context, t *testing.T, b *sandbox.BoxBudget, weight int64) <-chan *sandbox.BoxAdmission {
	t.Helper()
	queued, done := make(chan struct{}), make(chan *sandbox.BoxAdmission, 1)
	go func() {
		a, err := b.Admit(ctx, weight, func() { close(queued) })
		if err != nil {
			done <- nil
			return
		}
		done <- a
	}()
	select {
	case <-queued:
	case a := <-done:
		t.Fatalf("an admission of %d was let in at once (%v), want it to wait", weight, a)
	}
	return done
}

// A RUN THAT DOES NOT FIT WAITS IN ARRIVAL ORDER, AND A HEAVY ONE IS NEVER
// PASSED: a light launch arriving behind a heavy one waits behind it
// even where it would fit beside what is held, or in room given back too small
// for the heavy one, and both go in, in order, once there is room for it.
//
// Mutations, each red: admit an arrival that fits past a waiter; grant a
// waiter behind a head that does not fit; let a launch in past the line.
func TestARunThatDoesNotFitWaitsInOrderAndAHeavyOneIsNeverPassed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	b := sandbox.NewBoxBudget(10, nil)
	first, err := b.Admit(ctx, 6, nil)
	if err != nil {
		t.Fatal(err)
	}
	first.Bind("box-1", "job-1")
	small, err := b.Admit(ctx, 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	small.Bind("box-2", "job-2")
	heavy := admitting(ctx, t, b, 8)
	light := admitting(ctx, t, b, 2)
	b.Release("box-2")
	if b.Held() != 6 {
		t.Errorf("with room for the light launch alone %d is held, want the first run's 6", b.Held())
	}
	b.Release("box-1")
	if a := <-heavy; a == nil || a.Weight() != 8 {
		t.Fatalf("the heavy launch was handed %v, want its 8", a)
	}
	if a := <-light; a == nil || a.Weight() != 2 {
		t.Fatalf("the light launch was handed %v, want its 2", a)
	}
	if b.Held() != 10 {
		t.Errorf("the budget holds %d, want the line's 10", b.Held())
	}
	if _, err := b.Admit(ctx, 11, nil); !errors.Is(err, sandbox.ErrBoxTooHeavy) {
		t.Errorf("a launch heavier than the line answered %v, want ErrBoxTooHeavy", err)
	}
}

// A WAITER THAT GIVES UP LETS THOSE BEHIND IT IN, and an admission given back
// unbound holds nothing.
//
// Mutation: keep a waiter that gave up in the queue, and it goes red.
func TestAWaiterThatGivesUpLetsThoseBehindItIn(t *testing.T) {
	t.Parallel()
	b := sandbox.NewBoxBudget(10, nil)
	held, err := b.Admit(t.Context(), 6, nil)
	if err != nil {
		t.Fatal(err)
	}
	gaveUp, cancel := context.WithCancel(t.Context())
	heavy := admitting(gaveUp, t, b, 8)
	light := admitting(t.Context(), t, b, 4)
	cancel()
	if a := <-heavy; a != nil {
		t.Fatalf("a cancelled admission was handed %v", a)
	}
	if a := <-light; a == nil || a.Weight() != 4 {
		t.Fatalf("the launch behind one that gave up was handed %v, want its 4", a)
	}
	held.Release()
	if b.Held() != 4 {
		t.Errorf("the budget holds %d after an unbound admission was given back, want 4", b.Held())
	}
}

// WHAT RUNS HOLD IS DERIVED FROM THE NODE'S RUNS: a run whose box went
// without a release is healed by the next recount, the correction counted, and
// the launch waiting on it let in; a recount that agrees corrects nothing.
//
// Mutations, each red: keep a run the recount no longer lists; correct nothing
// for one.
func TestARecountHealsARunWhoseBoxWentWithoutARelease(t *testing.T) {
	t.Parallel()
	b := sandbox.NewBoxBudget(10, nil)
	a, err := b.Admit(t.Context(), 7, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.Bind("box-lost", "job")
	waiting := admitting(t.Context(), t, b, 5)
	if got := b.Recount(b.Mark(), map[string]sandbox.BoxHold{"box-lost": {Launch: "job", Weight: 7}}); got != 0 {
		t.Errorf("a recount that agrees corrected %d", got)
	}
	if got := b.Recount(b.Mark(), nil); got != 7 {
		t.Errorf("a recount finding the run gone corrected %d, want its 7", got)
	}
	next := <-waiting
	if next == nil || next.Weight() != 5 {
		t.Fatalf("the launch waiting on the healed run was handed %v", next)
	}
	next.Bind("box-next", "job-next")
	if b.Held() != 5 {
		t.Errorf("the budget holds %d, want the next run's 5", b.Held())
	}
}

// A RECOUNT LEAVES ALONE A BOX THAT MOVED AFTER ITS LISTING WAS ASKED FOR: a
// box bound since is not dropped for the listing missing it, and one released
// since is not put back for the listing still naming it.
//
// Mutation: apply the listing to a box moved after the mark, and it goes red.
func TestARecountLeavesAloneABoxThatMovedAfterItsListing(t *testing.T) {
	t.Parallel()
	b := sandbox.NewBoxBudget(10, nil)
	gone, err := b.Admit(t.Context(), 3, nil)
	if err != nil {
		t.Fatal(err)
	}
	gone.Bind("box-gone", "job-gone")
	mark := b.Mark()
	fresh, err := b.Admit(t.Context(), 4, nil)
	if err != nil {
		t.Fatal(err)
	}
	fresh.Bind("box-fresh", "job-fresh")
	b.Release("box-gone")
	if got := b.Recount(mark, map[string]sandbox.BoxHold{"box-gone": {Launch: "job-gone", Weight: 3}}); got != 0 {
		t.Errorf("a recount from a listing older than two moves corrected %d", got)
	}
	if b.Held() != 4 {
		t.Errorf("the budget holds %d, want the fresh box's 4", b.Held())
	}
	if got := b.Recount(b.Mark(), map[string]sandbox.BoxHold{"box-fresh": {Launch: "job-fresh", Weight: 4}}); got != 0 {
		t.Errorf("a recount from a listing that caught up corrected %d", got)
	}
}

// at is weight held in box for job, as a launch's attach binds it.
func at(t *testing.T, b *sandbox.BoxBudget, box, job string, weight int64) {
	t.Helper()
	a, err := b.Admit(t.Context(), weight, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.Bind(box, job)
}

// says is a listing whose one row has job in box, holding weight of the line.
func says(box, job string, weight int64) map[string]sandbox.BoxHold {
	return map[string]sandbox.BoxHold{box: {Launch: job, Weight: weight}}
}

// TWO RUNS TOO BIG FOR THE LINE TOGETHER TAKE TURNS: a run's next launch waits
// behind the one waiting for its memory, so that one must be let in by the end
// of its job alone, its box still kept for the run. Waiting for the box to go,
// each would wait for the other for good.
//
// Mutation: give nothing back when a job is over, and it goes red.
func TestTwoRunsTooBigForTheLineTogetherTakeTurns(t *testing.T) {
	t.Parallel()
	b := sandbox.NewBoxBudget(10, nil)
	at(t, b, "box-1", "job-1", 7)
	second := admitting(t.Context(), t, b, 7)
	b.JobOver("box-1", "job-1")
	if b.Held() != 7 || b.Holds("box-1") != 0 {
		t.Fatalf("once the first job is over %d is held, %d of it by its box; want the waiting launch's 7 alone",
			b.Held(), b.Holds("box-1"))
	}
	(<-second).Bind("box-2", "job-2")
	next := admitting(t.Context(), t, b, 7)
	b.JobOver("box-2", "job-2")
	(<-next).Bind("box-1", "job-3")
	if b.Held() != 7 || b.Holds("box-1") != 7 {
		t.Errorf("the first run's next job holds %d of the %d held, want its 7 alone", b.Holds("box-1"), b.Held())
	}
}

// A JOB KNOWN OVER HOLDS NOTHING HOWEVER LONG ITS ROW READS AS RUNNING, nor does
// one whose box is gone: the row says so once its completion is claimed, which
// may be many passes later, and no recount before then gives its weight back.
// The box's next job holds its own.
//
// Mutations, each red: forget a job's end at the recount after it; take the
// row's word over the budget's; remember no job for a box gone.
func TestAJobKnownOverHoldsNothingHoweverLongItsRowReadsAsRunning(t *testing.T) {
	t.Parallel()
	for name, over := range map[string]func(*sandbox.BoxBudget){
		"over":         func(b *sandbox.BoxBudget) { b.JobOver("box", "job-1") },
		"its box gone": func(b *sandbox.BoxBudget) { b.Release("box") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := sandbox.NewBoxBudget(10, nil)
			at(t, b, "box", "job-1", 7)
			over(b)
			for pass := range 3 {
				if got := b.Recount(b.Mark(), says("box", "job-1", 7)); got != 0 || b.Held() != 0 {
					t.Fatalf("pass %d corrected %d and holds %d for a job already over, want nothing",
						pass, got, b.Held())
				}
			}
			if got := b.Recount(b.Mark(), says("box", "job-2", 4)); got != 4 || b.Held() != 4 {
				t.Errorf("the box's next job corrected %d and holds %d, want its 4", got, b.Held())
			}
		})
	}
}

// A JOB'S END LEARNED BEFORE THE LISTING CAUGHT UP IS REMEMBERED: a recount from
// a listing older than the job knows nothing of it, and forgetting the job there
// would hold its memory again at the next.
//
// Mutation: forget a job no listing names whatever the listing's age, and it
// goes red.
func TestAJobsEndIsRememberedPastAListingOlderThanTheJob(t *testing.T) {
	t.Parallel()
	b := sandbox.NewBoxBudget(10, nil)
	b.Recount(b.Mark(), nil)
	mark := b.Mark()
	b.JobOver("box", "job")
	b.Recount(mark, nil)
	if got := b.Recount(b.Mark(), says("box", "job", 7)); got != 0 || b.Held() != 0 {
		t.Errorf("a recount corrected %d and holds %d for a job already over, want nothing", got, b.Held())
	}
}

// A LATE WORD OF AN EARLIER JOB FREES NOTHING OF THE ONE AT WORK in the same
// box: a poll started before the box's next launch may answer after it.
//
// Mutation: free what the box holds whichever job is said to be over, and it
// goes red.
func TestALateWordOfAnEarlierJobFreesNothingOfTheOneAtWork(t *testing.T) {
	t.Parallel()
	b := sandbox.NewBoxBudget(10, nil)
	at(t, b, "box", "job-2", 7)
	b.JobOver("box", "job-1")
	if b.Holds("box") != 7 {
		t.Errorf("the box holds %d after a late word of its earlier job, want the 7 of the one at work", b.Holds("box"))
	}
	b.JobOver("box", "job-2")
	if b.Held() != 0 {
		t.Errorf("%d is held once the job at work is over, want nothing", b.Held())
	}
}

// boxTold keeps what the budget last told its meter it holds, and all it corrected.
type boxTold struct{ held, corrected int64 }

func (m *boxTold) BoxWaited(bool, time.Duration) {}
func (m *boxTold) BoxHeld(bytes int64)           { m.held = bytes }
func (m *boxTold) BoxCorrected(bytes int64)      { m.corrected += bytes }

// A CORRECTION IS A MISS, never news: the runs at work from before the node
// started, found by its first count, are none, nor is a row saying the job it
// names is over, whose room goes on at once all the same. A job at work the budget
// did not hold is one.
//
// Mutations, each red: count the first count's finds, count a row's word that
// its job is over, count nothing found later, or let nobody in on a row's word.
func TestARecountCorrectsOnlyWhatTheBudgetMissed(t *testing.T) {
	t.Parallel()
	told := &boxTold{}
	b := sandbox.NewBoxBudget(10, told)
	if b.Counted() {
		t.Fatal("the premise: a new budget reads as counted")
	}
	if got := b.Recount(b.Mark(), says("box-1", "job-1", 3)); got != 0 || b.Holds("box-1") != 3 || !b.Counted() {
		t.Fatalf("the first count corrected %d and holds %d (counted %v), want the run's 3 held and nothing corrected",
			got, b.Holds("box-1"), b.Counted())
	}
	next := admitting(t.Context(), t, b, 8)
	if got := b.Recount(b.Mark(), says("box-1", "job-1", 0)); got != 0 || b.Held() != 8 {
		t.Fatalf("a row saying its job is over corrected %d and left %d held, want nothing corrected and the "+
			"waiting launch's 8 alone", got, b.Held())
	}
	(<-next).Release()
	if got := b.Recount(b.Mark(), says("box-2", "job-2", 4)); got != 4 || b.Holds("box-2") != 4 {
		t.Errorf("a job at work the budget missed corrected %d and holds %d, want its 4", got, b.Holds("box-2"))
	}
	if told.corrected != 4 || told.held != 4 {
		t.Errorf("the meter was told of %d corrected and %d held, want 4 and 4", told.corrected, told.held)
	}
}

// A NODE KEEPING NO LINE ADMITS EVERY LAUNCH AT ONCE and holds nothing.
func TestANodeKeepingNoLineAdmitsEveryLaunch(t *testing.T) {
	t.Parallel()
	b := sandbox.NewBoxBudget(0, nil)
	a, err := b.Admit(t.Context(), 1<<40, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.Bind("box", "job")
	if b.Held() != 0 {
		t.Errorf("a budget with no line holds %d", b.Held())
	}
}
