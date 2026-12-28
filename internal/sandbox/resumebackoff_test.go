package sandbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// failingResume is a rig whose finished job's every resume fails with err, and
// how many of them were made.
func failingResume(t *testing.T, err error, adjust func(*CoordinatorOptions)) (*coordRig, *atomic.Int32) {
	t.Helper()
	rig := newCoordRigWith(t, adjust)
	rig.launch("t1")
	rig.coordinator.countRun("swe", StatusRunning)
	rig.runner.Finish(Result{Success: true, Text: "done"})
	var attempts atomic.Int32
	rig.resumer.during = func(context.Context, PendingRun) { attempts.Add(1) }
	rig.resumer.failWith(err)
	return rig, &attempts
}

// spentByAFailedResume holds err, what a completion whose resume failed answered,
// to the rule: the completion is spent and its run held, back in the state it was
// claimed from, until the wait [coordRig.pastItsWait] passes.
func spentByAFailedResume(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("a completion whose resume failed = %v, want it spent and its run held for the next attempt", err)
	}
}

// pastItsWait moves the rig's clock past the longest wait a failed resume leaves,
// so the next completion delivered is the job's next attempt.
func (r *coordRig) pastItsWait() { r.now = r.now.Add(resumeRetryCeiling) }

// deliver hands the coordinator one more copy of t1's completion.
func (r *coordRig) deliver(t *testing.T) error {
	t.Helper()
	payload, ev := r.completion("t1")
	return r.coordinator.OnCompleted(t.Context(), payload, ev)
}

// refiredAfter lets the wait of length after pass and runs what is armed for its end.
func (r *coordRig) refiredAfter(after time.Duration) {
	r.now = r.now.Add(after)
	r.fireRetries()
	r.coordinator.inflight.Wait()
}

// EVERY COPY OF A COMPLETION FOLLOWS ITS JOB'S ONE SCHEDULE. Each copy used to
// carry a failed resume on its own backoff in the queue, and each
// re-announcement added a copy, so the attempts came faster the longer they
// failed: 45 in four and a half minutes, each a collection and a harness launch.
//
// Mutation, each red: hand a failure back unheld; leave the count alone, or
// double by the run's own failures only.
func TestEveryCopyOfACompletionWaitsOutAFailedResumeOnOneSchedule(t *testing.T) {
	t.Parallel()
	outage := errors.New("the store did not answer")
	for name, tc := range map[string]struct {
		err     error
		counted bool
	}{
		"a failure of the run's own": {err: errors.New("the review's harness did not start"), counted: true},
		"a failure of the node's":    {err: outage},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, attempts := failingResume(t, tc.err, func(opts *CoordinatorOptions) {
				opts.NodesFailure = func(_ context.Context, err error) bool { return errors.Is(err, outage) }
			})
			if err := rig.deliver(t); err != nil {
				t.Fatalf("a failed resume's completion = %v; want it spent, its next attempt on the row", err)
			}
			for i, wait := range []time.Duration{1, 2, 4, 8, 16, 32, 64, 128, 256, 300, 300} {
				wait *= time.Second
				made := int32(i + 1)
				row := rig.get("t1")
				if row.Status != StatusRunning || row.HeldFor != ResumeFailing ||
					!row.HeldUntil.Equal(deadlineAt(rig.now.Add(wait))) {
					t.Fatalf("after failure %d the row is %s, held for %q until %v; want running, its next "+
						"attempt due in %v", made, row.Status, row.HeldFor, row.HeldUntil, wait)
				}
				for range 3 {
					if err := rig.deliver(t); err != nil {
						t.Fatalf("a copy that came inside the wait = %v; want it spent", err)
					}
				}
				if fired := rig.tick(); fired != 0 {
					t.Fatalf("the poll announced %d completions inside the wait after failure %d", fired, made)
				}
				if got := attempts.Load(); got != made {
					t.Fatalf("three copies inside the wait after failure %d left %d attempts made, want none more",
						made, got)
				}
				if delays := rig.retries.delays(); !slices.Equal(delays, []time.Duration{wait}) {
					t.Fatalf("the re-fires armed after failure %d = %v, want one, in %v", made, delays, wait)
				}
				rig.refiredAfter(wait)
				if got := attempts.Load(); got != made+1 {
					t.Fatalf("%d attempts once the wait after failure %d was over, want one more", got, made)
				}
			}
			row, want := rig.get("t1"), 0
			if tc.counted {
				want = 12
			}
			if row.Launch.ResumeFailures != want {
				t.Errorf("the give-up counts %d failures, want %d", row.Launch.ResumeFailures, want)
			}
			// THE FIRST ATTEMPT THAT CAN CARRIES THE TURN ON.
			rig.resumer.failWith(nil)
			rig.refiredAfter(resumeRetryCeiling)
			if calls := rig.resumer.calls(); len(calls) != 1 || !calls[0].Success {
				t.Errorf("the turn was carried on %d times once its resume worked, want once", len(calls))
			}
		})
	}
}

// THE SCHEDULE IS THE JOB'S, NOT ONE NODE'S: after a restart, and on the seat's
// next holder, a copy inside the wait resumes nothing, the resume comes at the
// wait's end, and a failure there waits twice as long, not a second again.
//
// Mutation: keep the wait in the node's memory, or count the waits there.
func TestAFailedResumesWaitOutlivesItsNode(t *testing.T) {
	t.Parallel()
	for name, fence := range map[string]Fence{
		"a restart":              rigLease,
		"the seat's next holder": {Owner: "node-b:1", Epoch: 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, attempts := failingResume(t, errors.New("the turn could not be re-entered"), nil)
			if err := rig.deliver(t); err != nil {
				t.Fatalf("OnCompleted: %v", err)
			}
			for _, wait := range []time.Duration{time.Second, 2 * time.Second} {
				rig.refiredAfter(wait)
			}
			if got := attempts.Load(); got != 3 {
				t.Fatalf("the premise: %d attempts, want 3", got)
			}
			rig.restart(t, rig.queue, "", fence, nil)
			if err := rig.recoverSeat(t.Context(), fence.Owner, fence.Epoch); err != nil {
				t.Fatalf("recovering the seat: %v", err)
			}
			rig.coordinator.inflight.Wait()
			if err := rig.deliver(t); err != nil {
				t.Fatalf("a copy inside the wait = %v; want it spent", err)
			}
			if got := attempts.Load(); got != 3 {
				t.Fatalf("%d attempts inside the wait on the new holder, want none of its own yet", got)
			}
			rig.refiredAfter(4 * time.Second)
			if got := attempts.Load(); got != 4 {
				t.Fatalf("%d attempts once the wait was over, want the new holder's one", got)
			}
			if row := rig.get("t1"); !row.HeldUntil.Equal(deadlineAt(rig.now.Add(8 * time.Second))) {
				t.Fatalf("the new holder's failure waits until %v, want eight seconds from %v", row.HeldUntil, rig.now)
			}
		})
	}
}

// A STORE THAT DOES NOT ANSWER LOSES NO FAILED RESUME. It is an ordinary cause of
// one, and then does not answer the claim's hand-back either: the completion is
// spent, and its re-fires are refused while that release is owed. The keep alone
// carries the job on once the store answers, with no new delivery and no poll,
// once, within the slowest poll's interval.
//
// Mutation: drop the completion where a re-fire is refused for the owed release,
// and nothing resumes the job; claim it past the release, and it is lost with it.
func TestAFailedResumeIsMadeAgainByItselfOnceTheStoreAnswers(t *testing.T) {
	t.Parallel()
	for name, landed := range map[string]bool{
		"the release never landed":              false,
		"the release landed, its answer missed": true,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				rig, attempts := failingResume(t, errors.New("the store did not answer"), nil)
				store := &unansweredRelease{silentStore: &silentStore{PendingStore: rig.pending}, landed: landed}
				rig.coordinator.pending = store
				timers := &dueTimers{rig: rig}
				rig.coordinator.after = timers.after
				var offered atomic.Int32
				rig.coordinator.gate = func(ctx context.Context, _, _ string, _ ResumeRoute) (context.Context, func(), error) {
					offered.Add(1)
					return ctx, func() {}, nil
				}
				// THE STORE GOES OUT DURING THE RESUME, and fails it.
				rig.resumer.during = func(context.Context, PendingRun) {
					if attempts.Add(1) == 1 {
						store.silence("ReleaseClaim", "Get")
					}
				}
				spentByAFailedResume(t, rig.deliver(t))
				rig.resumer.failWith(nil)

				timers.pass(answerWaitBackstop + 10*time.Second)
				if refires := offered.Load() - 1; refires < 2 {
					t.Fatalf("the premise: %d re-fires while the store was silent, want two at least", refires)
				}
				if got := attempts.Load(); got != 1 {
					t.Fatalf("%d attempts while the store was silent, want none past the first", got)
				}
				if failed := rig.failures(); len(failed) != 0 {
					t.Fatalf("announced %+v for a job whose store only did not answer", failed)
				}

				store.answer()
				timers.pass(answerWaitBackstop)
				if calls := rig.resumer.calls(); len(calls) != 1 || !calls[0].Success {
					t.Fatalf("the turn was carried on %d times within %v of the store answering, want once by itself",
						len(calls), answerWaitBackstop)
				}
				rig.finished("t1")
				timers.pass(4 * answerWaitBackstop)
				if got := attempts.Load(); got != 2 {
					t.Fatalf("%d attempts in all, want the one that failed and the one that carried the turn on", got)
				}
			})
		})
	}
}

// dueTimers runs what a rig's coordinator schedules when it is due on the rig's
// clock, in order, where [scheduled] runs everything waiting at once.
type dueTimers struct {
	rig     *coordRig
	mu      sync.Mutex
	elapsed time.Duration
	waiting []*dueTimer
}

type dueTimer struct {
	at  time.Duration
	run func()
}

func (d *dueTimers) after(wait time.Duration, run func()) func() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	timer := &dueTimer{at: d.elapsed + wait, run: run}
	d.waiting = append(d.waiting, timer)
	return func() bool { return d.take(timer) }
}

// take takes timer off those waiting, reporting whether it still was.
func (d *dueTimers) take(timer *dueTimer) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	i := slices.Index(d.waiting, timer)
	if i < 0 {
		return false
	}
	d.waiting = slices.Delete(d.waiting, i, i+1)
	return true
}

// next is the earliest timer due by end, nil for none.
func (d *dueTimers) next(end time.Duration) *dueTimer {
	d.mu.Lock()
	defer d.mu.Unlock()
	var first *dueTimer
	for _, timer := range d.waiting {
		if timer.at <= end && (first == nil || timer.at < first.at) {
			first = timer
		}
	}
	return first
}

// pass lets the rig's clock run on by length, each timer run as it comes due and
// what it started finished before the next. In a synctest bubble: a release still
// owed is work in flight to the coordinator, whose own wait would never end.
func (d *dueTimers) pass(length time.Duration) {
	end := d.elapsed + length
	for timer := d.next(end); timer != nil; timer = d.next(end) {
		d.runTo(timer.at)
		if d.take(timer) {
			timer.run()
			synctest.Wait()
		}
	}
	d.runTo(end)
}

func (d *dueTimers) runTo(at time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.rig.now = d.rig.now.Add(at - d.elapsed)
	d.elapsed = at
}

// WHAT MAY HAVE CHANGED THE CAUSE ENDS THE WAIT: the signal a person resuming the
// seat, or a published company, gives resumes the job at once.
//
// Mutation: hold the row for no condition, or for another.
func TestASignalEndsAFailedResumesWait(t *testing.T) {
	t.Parallel()
	rig, attempts := failingResume(t, errors.New("the turn could not be re-entered"), nil)
	if err := rig.deliver(t); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	rig.resumer.failWith(nil)
	rig.coordinator.Readmit(ResumeFailing, "swe")
	rig.coordinator.inflight.Wait()
	if got, calls := attempts.Load(), rig.resumer.calls(); got != 2 || len(calls) != 1 {
		t.Fatalf("%d attempts, %d carrying the turn on, once the wait was signalled over; want the second to",
			got, len(calls))
	}
}

// A FAILURE ANOTHER NODE CAN GET PAST HOLDS OFF THIS NODE ALONE. An older build
// that meets a newer one's parked state fails every resume of it; held on the
// row, the seat's next holder, which reads the state, would wait minutes for
// nothing.
//
// Mutation: hold the row for it, or let this node's copies through.
func TestAFailureAnotherNodeCanGetPastWaitsHereAlone(t *testing.T) {
	t.Parallel()
	rig, attempts := failingResume(t, fmt.Errorf("%w: written by a newer build", ErrResumeElsewhere),
		func(opts *CoordinatorOptions) {
			opts.ResumableElsewhere = func(context.Context, PendingRun) (bool, error) { return true, nil }
		})
	for copies := range 3 {
		var refused *TurnRefused
		if err := rig.deliver(t); !errors.As(err, &refused) || refused.Condition != ResumeFailing {
			t.Fatalf("copy %d = %v, want it refused for the failing resume", copies+1, err)
		}
	}
	if got := attempts.Load(); got != 1 {
		t.Fatalf("three copies made %d attempts, want one and a wait", got)
	}
	if row := rig.get("t1"); row.HeldFor != "" || row.Launch.ResumeBackoffs != 1 {
		t.Fatalf("the row is held for %q after %d waits, want it free for the next holder, one counted",
			row.HeldFor, row.Launch.ResumeBackoffs)
	}
	rig.resumer.failWith(nil)
	rig.restart(t, rig.queue, "", Fence{Owner: "node-b:1", Epoch: 2}, nil)
	// Published before the recovery, whose own re-fire may end the run first.
	payload, ev := rig.completion("t1")
	if err := rig.recoverSeat(t.Context(), "node-b:1", 2); err != nil {
		t.Fatalf("recovering the seat: %v", err)
	}
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("the next holder's delivery = %v", err)
	}
	rig.coordinator.inflight.Wait()
	if calls := rig.resumer.calls(); len(calls) != 1 {
		t.Fatalf("the next holder carried the turn on %d times inside the first one's wait, want once", len(calls))
	}
}

// AN ATTEMPT THIS NODE CUT SHORT WAITS FOR NOTHING: its stop, or the loss of the
// seat, says nothing of the next holder's attempt, which is made at once.
//
// Mutation: back off whatever ended the attempt.
func TestAResumeItsNodeCutShortWaitsForNothing(t *testing.T) {
	t.Parallel()
	for name, cut := range map[string]func(rig *coordRig, stop context.CancelFunc){
		"the node stops":         func(_ *coordRig, stop context.CancelFunc) { stop() },
		"the node lost the seat": func(rig *coordRig, _ context.CancelFunc) { rig.coordinator.lease = notLeased },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, _ := failingResume(t, context.Canceled, nil)
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			rig.resumer.during = func(context.Context, PendingRun) { cut(rig, stop) }
			payload, ev := rig.completion("t1")
			if err := rig.coordinator.OnCompleted(ctx, payload, ev); err == nil {
				t.Fatal("the attempt cut short was spent, want its delivery handed back")
			}
			if row := rig.get("t1"); row.Status != StatusRunning || row.HeldFor != "" || row.Launch.ResumeBackoffs != 0 {
				t.Fatalf("the row is %s, held for %q after %d waits; want it running and free", row.Status,
					row.HeldFor, row.Launch.ResumeBackoffs)
			}
		})
	}
}
