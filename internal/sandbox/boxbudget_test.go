package sandbox_test

import (
	"context"
	"errors"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// admitting starts an admission of weight that has to wait, returning the
// channel its admission lands on once it is in the queue.
func admitting(t *testing.T, ctx context.Context, b *sandbox.BoxBudget, weight int64) <-chan *sandbox.BoxAdmission {
	t.Helper()
	queued, done := make(chan struct{}), make(chan *sandbox.BoxAdmission, 1)
	go func() {
		a, err := b.Admit(ctx, "", weight, func() { close(queued) })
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
// PASSED (D1046): a light launch arriving behind a heavy one waits behind it
// even where it would fit beside what is held, or in room given back too small
// for the heavy one, and both go in, in order, once there is room for it.
//
// Mutations, each red: admit an arrival that fits past a waiter; grant a
// waiter behind a head that does not fit; let a launch in past the line.
func TestARunThatDoesNotFitWaitsInOrderAndAHeavyOneIsNeverPassed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	b := sandbox.NewBoxBudget(10, nil)
	first, err := b.Admit(ctx, "", 6, nil)
	if err != nil {
		t.Fatal(err)
	}
	first.Bind("box-1")
	small, err := b.Admit(ctx, "", 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	small.Bind("box-2")
	heavy := admitting(t, ctx, b, 8)
	light := admitting(t, ctx, b, 2)
	b.Release("box-2")
	if short := b.Short(); short != 4 || b.Held() != 6 {
		t.Errorf("with room for the light launch alone the head is %d short and %d held, want 4 and 6",
			short, b.Held())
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
	if _, err := b.Admit(ctx, "", 11, nil); !errors.Is(err, sandbox.ErrBoxTooHeavy) {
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
	held, err := b.Admit(t.Context(), "", 6, nil)
	if err != nil {
		t.Fatal(err)
	}
	gaveUp, cancel := context.WithCancel(t.Context())
	heavy := admitting(t, gaveUp, b, 8)
	light := admitting(t, t.Context(), b, 4)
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

// WHAT RUNS HOLD IS DERIVED FROM THE NODE'S RUNS (D1091): a run whose box went
// without a release is healed by the next recount, the correction counted, and
// the launch waiting on it let in; a recount that agrees corrects nothing.
//
// Mutation: keep a run the recount no longer lists, and it goes red.
func TestARecountHealsARunWhoseBoxWentWithoutARelease(t *testing.T) {
	t.Parallel()
	b := sandbox.NewBoxBudget(10, nil)
	a, err := b.Admit(t.Context(), "", 7, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.Bind("box-lost")
	waiting := admitting(t, t.Context(), b, 5)
	if got := b.Recount(b.Mark(), map[string]int64{"box-lost": 7}); got != 0 {
		t.Errorf("a recount that agrees corrected %d", got)
	}
	if got := b.Recount(b.Mark(), nil); got != 7 {
		t.Errorf("a recount finding the run gone corrected %d, want its 7", got)
	}
	next := <-waiting
	if next == nil || next.Weight() != 5 {
		t.Fatalf("the launch waiting on the healed run was handed %v", next)
	}
	next.Bind("box-next")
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
	gone, err := b.Admit(t.Context(), "", 3, nil)
	if err != nil {
		t.Fatal(err)
	}
	gone.Bind("box-gone")
	mark := b.Mark()
	fresh, err := b.Admit(t.Context(), "", 4, nil)
	if err != nil {
		t.Fatal(err)
	}
	fresh.Bind("box-fresh")
	b.Release("box-gone")
	if got := b.Recount(mark, map[string]int64{"box-gone": 3}); got != 0 {
		t.Errorf("a recount from a listing older than two moves corrected %d", got)
	}
	if b.Held() != 4 {
		t.Errorf("the budget holds %d, want the fresh box's 4", b.Held())
	}
	if got := b.Recount(b.Mark(), map[string]int64{"box-fresh": 4}); got != 0 {
		t.Errorf("a recount from a listing that caught up corrected %d", got)
	}
}

// A RELAUNCH'S OWN BOX IS NOT IN ITS WAY: it continues in it, holding its new
// weight in the old one's place, or reclaims it, so a launch whose row names a
// box holding most of the line is let in where another launch would wait.
//
// Mutation: count the turn's own box against its launch, and it goes red.
func TestARelaunchsOwnBoxIsNotInItsWay(t *testing.T) {
	t.Parallel()
	b := sandbox.NewBoxBudget(10, nil)
	a, err := b.Admit(t.Context(), "", 8, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.Bind("box")
	again, err := b.Admit(t.Context(), "box", 9, func() { t.Error("a relaunch waited on its own box") })
	if err != nil {
		t.Fatal(err)
	}
	again.Bind("box")
	if b.Held() != 9 || b.Holds("box") != 9 {
		t.Errorf("the budget holds %d, the box %d, want the relaunch's 9 in its box's place", b.Held(), b.Holds("turn"))
	}
}

// A NODE KEEPING NO LINE ADMITS EVERY LAUNCH AT ONCE and holds nothing.
func TestANodeKeepingNoLineAdmitsEveryLaunch(t *testing.T) {
	t.Parallel()
	b := sandbox.NewBoxBudget(0, nil)
	a, err := b.Admit(t.Context(), "", 1<<40, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.Bind("box")
	if b.Held() != 0 {
		t.Errorf("a budget with no line holds %d", b.Held())
	}
}
