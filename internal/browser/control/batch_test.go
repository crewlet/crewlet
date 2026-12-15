package control

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/httprelay"
	"github.com/crewlet/crewlet/internal/signedask"
)

// A person's input on the seat's holder: the job's batch arm, in its order,
// its records and its waits, over the memory twin.

// caseBoot is the boot the cases' batches and frames name.
const caseBoot = "0123456789abcdef"

// clickOf is a batch of one click, numbered seq.
func clickOf(seq int64) browser.Batch {
	x, y := 10.0, 20.0
	return browser.Batch{Seq: seq, Boot: caseBoot, Events: []browser.Event{{Kind: browser.EventMouse,
		Action: string(browser.MouseClick), X: &x, Y: &y, Button: browser.ButtonLeft,
		Frame: &browser.FrameRef{Boot: caseBoot, Seq: 1}}}}
}

// appliedOf is the box's outcome of the batch at epoch and seq, applied.
func appliedOf(epoch, seq int64) browser.Outcome {
	return browser.Outcome{V: 1, T: browser.OutcomeBatch, Epoch: epoch, Seq: seq, Result: browser.BatchApplied,
		Applied: 1}
}

// armed is a job of launch on c whose person took its browser as jane, its
// box checked in playing hold and batch and saying it holds the epoch.
func armed(t *testing.T, s *store, c *Controls, launch uuid.UUID) (*opened, coord.BrowserControlOwner, int64) {
	t.Helper()
	j := open(t, c, launch)
	synctest.Wait()
	owner, epoch := take(t, s, launch, "jane")
	synctest.Wait()
	j.Checkin(browser.Checkin{V: 1, Job: launch.String(), Connected: true, Supervisor: browser.SupervisorAnswering,
		Plays: []browser.Play{browser.PlayHold, browser.PlayBatch}})
	j.Box(&browser.StateHold{Job: launch.String(), Epoch: epoch, Phase: browser.HoldHeld})
	return j, owner, epoch
}

// gone is a context whose wait is spent: a batch is queued and answered
// pending at once.
func gone(t *testing.T) context.Context {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	return ctx
}

// within is a wait of browser.InputBudget, the most a holder's share of a
// batch's wait runs to: a batch asked within it waits for a read of its
// lease to land.
func within(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(t.Context(), browser.InputBudget)
	t.Cleanup(cancel)
	return ctx
}

// queued is the seqs of the batches j's poll answer carries from after,
// in order.
func queued(t *testing.T, j *opened, after int64) []int64 {
	t.Helper()
	p, err := j.Poll(after, browser.MaxPollAnswerBytes)
	if err != nil {
		t.Fatalf("the job's poll answers %v", err)
	}
	var seqs []int64
	for _, c := range p.Commands {
		if c.Kind == browser.CommandBatch {
			seqs = append(seqs, c.Batch)
		}
	}
	return seqs
}

// A BATCH IS QUEUED ONCE AND A RETRY JOINS ITS OUTCOME: two asks of one epoch
// and seq, the second while the first waits, queue one command, and the box's
// one outcome answers both; a third ask once it came is answered from the
// record, queuing nothing.
//
// Mutation: drop the record, and the retry queues a second command.
func TestABatchIsQueuedOnceAndARetryJoinsItsOutcome(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		launch := uuid.New()
		j, owner, epoch := armed(t, s, c, launch)
		var asks sync.WaitGroup
		answers := make([]batchAnswer, 2)
		for i := range answers {
			asks.Go(func() { answers[i] = j.Batch(t.Context(), owner, epoch, clickOf(1), nil) })
			synctest.Wait()
		}
		if got := queued(t, j, 0); !slices.Equal(got, []int64{1}) {
			t.Fatalf("two asks of one batch queued %v, want it once", got)
		}
		j.Outcome(appliedOf(epoch, 1))
		asks.Wait()
		for i, a := range answers {
			if a.result != InputApplied || a.outcome == nil || a.outcome.Seq != 1 {
				t.Errorf("ask %d was answered %+v, want the box's outcome", i, a)
			}
		}
		if a := j.Batch(t.Context(), owner, epoch, clickOf(1), nil); a.result != InputApplied ||
			len(queued(t, j, 0)) != 0 {
			t.Errorf("an ask once the outcome came was answered %+v, queuing %v; want the record's outcome "+
				"and nothing queued", a, queued(t, j, 0))
		}
	})
}

// A RETRY PAYS THE BUCKET BUT IS ANSWERED FROM THE RECORD: the steps run
// owner, bucket, record, phase. A retry of an answered batch is answered from
// its record while the box no longer says it holds the epoch, and still pays
// the job's bucket, so with the burst spent it is too_fast.
//
// Mutations, each red: phase before record; record before bucket.
func TestARetryPaysTheBucketButIsAnsweredFromTheRecord(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		launch := uuid.New()
		j, owner, epoch := armed(t, s, c, launch)
		go func() {
			synctest.Wait() // the box answers once the batch waits
			j.Outcome(appliedOf(epoch, 1))
		}()
		if a := j.Batch(t.Context(), owner, epoch, clickOf(1), nil); a.result != InputApplied {
			t.Fatalf("the batch was answered %+v", a)
		}
		j.Box(&browser.StateHold{Job: launch.String(), Epoch: epoch, Phase: browser.HoldArming})
		if a := j.Batch(t.Context(), owner, epoch, clickOf(1), nil); a.result != InputApplied {
			t.Errorf("a retry while the box arms was answered %+v, want the record's outcome", a)
		}
		if a := j.Batch(t.Context(), owner, epoch, clickOf(2), nil); a.result != InputArming {
			t.Errorf("a new batch while the box arms was answered %+v, want %s", a, InputArming)
		}
		if a := j.Batch(t.Context(), owner, epoch, clickOf(1), nil); a.result != InputApplied {
			t.Errorf("the burst's last retry was answered %+v, want the record's outcome", a)
		}
		if a := j.Batch(t.Context(), owner, epoch, clickOf(1), nil); a.result != InputTooFast || a.wait <= 0 {
			t.Errorf("a retry past the burst was answered %+v, want %s with a wait", a, InputTooFast)
		}
	})
}

// A BATCH OF ANOTHER OWNER, CREDENTIAL OR TAKE IS REFUSED AT THE HOLDER: each
// of the three differing from the live tenure's owner is control_not_held,
// nothing queued, and the owner's own batch while the box arms is
// control_arming.
//
// Mutation: check the person alone.
func TestABatchOfAnotherOwnerCredentialOrTakeIsRefusedAtTheHolder(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		launch := uuid.New()
		j, owner, epoch := armed(t, s, c, launch)
		for name, other := range map[string]func(o *coord.BrowserControlOwner){
			"another person":     func(o *coord.BrowserControlOwner) { o.Person = uuid.New() },
			"another credential": func(o *coord.BrowserControlOwner) { o.Credential += "x" },
			"another take":       func(o *coord.BrowserControlOwner) { o.Take = uuid.New() },
		} {
			o := owner
			other(&o)
			if a := j.Batch(t.Context(), o, epoch, clickOf(1), nil); a.result != InputControlNotHeld {
				t.Errorf("a batch of %s was answered %+v, want %s", name, a, InputControlNotHeld)
			}
		}
		j.Box(&browser.StateHold{Job: launch.String(), Epoch: epoch, Phase: browser.HoldArming})
		if a := j.Batch(t.Context(), owner, epoch, clickOf(1), nil); a.result != InputArming {
			t.Errorf("the owner's batch while the box arms was answered %+v, want %s", a, InputArming)
		}
		if got := queued(t, j, 0); len(got) != 0 {
			t.Errorf("refused batches queued %v", got)
		}
	})
}

// BATCHES PAST THE BUCKET ARE REFUSED TOO FAST: a job takes four at once,
// the fifth too_fast naming its wait, then twenty a second; and the node's
// bucket refuses the forty-first at once across jobs, each job's own with room.
//
// Mutation: bound the job by a least gap between batches.
func TestBatchesPastTheBucketAreRefusedTooFast(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		launch := uuid.New()
		j, owner, epoch := armed(t, s, c, launch)
		seq := int64(0)
		next := func() batchAnswer {
			seq++
			return j.Batch(gone(t), owner, epoch, clickOf(seq), nil)
		}
		for range browser.BatchBurst {
			if a := next(); a.result != InputPending {
				t.Fatalf("a batch of the burst was answered %+v, want it queued", a)
			}
		}
		a := next()
		if a.result != InputTooFast || a.wait <= 0 || a.wait > time.Second/browser.BatchRate {
			t.Fatalf("the batch past the burst was answered %+v, want %s within a batch's share of a second",
				a, InputTooFast)
		}
		seq--
		for range browser.BatchRate {
			time.Sleep(time.Second / browser.BatchRate)
			if a := next(); a.result != InputPending {
				t.Fatalf("a batch at twenty a second was answered %+v, want it queued", a)
			}
		}
		// THE NODE'S BUCKET REFILLED WHOLE, its burst at its rate, so the
		// jobs' batches above leave no mark on it.
		time.Sleep(time.Second * inputNodeBurst / inputNodeRate)
		refused := 0
		for i := range inputNodeBurst + 1 {
			if c.inputs.Take(inputScope, uuid.NewString(), 1) != nil {
				refused = i + 1
				break
			}
		}
		if refused != inputNodeBurst+1 {
			t.Errorf("the node's bucket refused the %dth batch across jobs, want the %dth", refused,
				inputNodeBurst+1)
		}
	})
}

// A BATCH PAST THE BOX'S RECORD IS BUSY AND QUEUES NOTHING: with
// browser.MaxOutcomeRecords of an epoch's batches waiting for the box, the
// next is busy, and neither the queue nor idle moves; once one is answered,
// the next is queued, the oldest answered let go.
//
// Mutation: queue it.
func TestABatchPastTheBoxsRecordIsBusyAndQueuesNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		launch := uuid.New()
		j, owner, epoch := armed(t, s, c, launch)
		for seq := int64(1); seq <= browser.MaxOutcomeRecords; seq++ {
			time.Sleep(time.Second / browser.BatchRate)
			if a := j.Batch(gone(t), owner, epoch, clickOf(seq), nil); a.result != InputPending {
				t.Fatalf("batch %d was answered %+v, want it queued", seq, a)
			}
		}
		time.Sleep(time.Second / browser.BatchRate)
		idleFrom := j.idleFrom
		if a := j.Batch(gone(t), owner, epoch, clickOf(browser.MaxOutcomeRecords+1), nil); a.result != InputBusy {
			t.Errorf("the batch past the box's record was answered %+v, want %s", a, InputBusy)
		}
		if got := queued(t, j, 0); len(got) != browser.MaxOutcomeRecords || j.idleFrom != idleFrom {
			t.Errorf("a busy batch left %d queued and moved idle %v, want %d and idle unmoved", len(got),
				j.idleFrom != idleFrom, browser.MaxOutcomeRecords)
		}
		j.Outcome(appliedOf(epoch, 1))
		time.Sleep(time.Second / browser.BatchRate)
		if a := j.Batch(gone(t), owner, epoch, clickOf(browser.MaxOutcomeRecords+1), nil); a.result != InputPending {
			t.Errorf("a batch once one was answered was answered %+v, want it queued", a)
		}
	})
}

// AN OUTCOME NOT IN WITHIN THE HOLDER'S SHARE IS PENDING: asked on the
// channel within browser.InputBudget, the holder waits its share, 1.5 s of
// 2 s, then answers pending; the outcome coming late answers the retry.
//
// Mutation: wait the whole budget.
func TestAnOutcomeNotInWithinTheHoldersShareIsPending(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		launch := uuid.New()
		j, owner, epoch := armed(t, s, c, launch)
		srv := newInputServer(t, jobOpenings{verdict: httprelay.Serve, job: j.Job})
		start := time.Now()
		rep, ok := askInput(t, srv, caseWires().inputs, batchRequestOf(launch, owner, epoch, clickOf(1)))
		if waited := time.Since(start); !ok || rep.Result != InputPending || waited != browser.InputBudget*3/4 {
			t.Fatalf("an outcome never in was answered %v %s after %v, want %s after %v", ok, rep.Result, waited,
				InputPending, browser.InputBudget*3/4)
		}
		j.Outcome(appliedOf(epoch, 1))
		rep, ok = askInput(t, srv, caseWires().inputs, batchRequestOf(launch, owner, epoch, clickOf(1)))
		if !ok || rep.Result != InputApplied || rep.Applied != 1 {
			t.Errorf("the retry once the outcome came was answered %v %+v, want the outcome", ok, rep)
		}
	})
}

// A BOX'S REFUSAL REACHES ITS ASKER AS THE BOX SAID IT: the index, the
// reason, the field or document it names and how many characters of a text
// it typed before it come back in the signed reply member for member, so a
// person's panel can name what to confirm and send again only the rest.
//
// Mutation: hand back the refusal without the characters typed.
func TestABoxsRefusalReachesItsAskerAsTheBoxSaidIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		launch := uuid.New()
		j, owner, epoch := armed(t, s, c, launch)
		srv := newInputServer(t, jobOpenings{verdict: httprelay.Serve, job: j.Job})
		at := 0
		var rep inputReply
		var asked sync.WaitGroup
		asked.Go(func() {
			rep, _ = askInput(t, srv, caseWires().inputs, batchRequestOf(launch, owner, epoch, clickOf(1)))
		})
		synctest.Wait()
		j.Outcome(browser.Outcome{V: 1, T: browser.OutcomeBatch, Epoch: epoch, Seq: 1, Result: browser.BatchRefused,
			Index: &at, Reason: browser.RefusedUnknownField, Field: "p4", Typed: 3})
		asked.Wait()
		p := rep.Played
		if rep.Result != InputRefused || p.Applied != 0 || p.Index == nil || *p.Index != 0 ||
			p.Reason != browser.RefusedUnknownField || p.Field != "p4" || p.Typed != 3 {
			t.Errorf("the refusal reached its asker as %s %+v, want unknown_field at 0 naming p4, 3 typed",
				rep.Result, p)
		}
	})
}

// batchRequestOf is owner's batch b of launch's browser under their tenure at
// epoch, as the node serving them asks inputOwner.
func batchRequestOf(launch uuid.UUID, owner coord.BrowserControlOwner, epoch int64, b browser.Batch) inputRequest {
	return inputRequest{V: InputWireVersion, ID: signedask.NewID(), Deadline: time.Now().Add(browser.InputBudget),
		BudgetMS: browser.InputBudget.Milliseconds(), Holder: inputOwner, Node: inputAsker, Seat: inputSeat,
		TurnID: "run-1", LaunchID: launch, Actor: actor(owner), Epoch: epoch, Kind: kindBatch, Batch: b}
}

// A JOB CLOSED UNDER A WAITING BATCH ANSWERS ITS OUTCOME UNKNOWN: a close,
// the seat moved, answers each batch waiting for the box pending, never
// moved: it may yet be applied.
//
// Mutation: answer moved.
func TestAJobClosedUnderAWaitingBatchAnswersItsOutcomeUnknown(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		launch := uuid.New()
		j, owner, epoch := armed(t, s, c, launch)
		var asks sync.WaitGroup
		answers := make([]batchAnswer, 2)
		for i := range answers {
			asks.Go(func() { answers[i] = j.Batch(t.Context(), owner, epoch, clickOf(int64(i+1)), nil) })
		}
		synctest.Wait()
		j.Close(false)
		asks.Wait()
		for i, a := range answers {
			if a.result != InputPending {
				t.Errorf("batch %d waiting as its job closed was answered %+v, want %s", i+1, a, InputPending)
			}
		}
	})
}

// AN ENDED HOLD'S BATCHES ARE LET GO WITH IT: the records of a hold that
// ended go as its end is traced, its box's report come, a batch still waiting
// for the box answered pending there and then rather than at its share's end;
// and as a read finds the lease no longer carrying its epoch, more ends than
// the record keeps having come between reads. So a job keeps the records of
// live holds alone.
//
// Mutations, each red: keep an ended hold's batches at its trace; keep them
// where its end goes untraced.
func TestAnEndedHoldsBatchesAreLetGoWithIt(t *testing.T) {
	t.Parallel()
	kept := func(j *opened, epoch int64) bool {
		j.mu.Lock()
		defer j.mu.Unlock()
		_, ok := j.batches[epoch]
		return ok
	}
	t.Run("traced", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			s := newStore()
			c := controlsOn(t, s)
			launch := uuid.New()
			j, owner, epoch := armed(t, s, c, launch)
			var asks sync.WaitGroup
			var applied, waiting batchAnswer
			asks.Go(func() { applied = j.Batch(t.Context(), owner, epoch, clickOf(1), nil) })
			synctest.Wait()
			j.Outcome(appliedOf(epoch, 1))
			asks.Wait()
			asks.Go(func() { waiting = j.Batch(t.Context(), owner, epoch, clickOf(2), nil) })
			synctest.Wait()
			start := time.Now()
			end(t, s, launch, owner, epoch, coord.ControlReleased)
			synctest.Wait()
			j.Report(reportOf(epoch, 0, 1))
			asks.Wait()
			if applied.result != InputApplied || waiting.result != InputPending || time.Since(start) != 0 {
				t.Errorf("the hold's batches were answered %s and %s, the second %v after its end, want %s, then "+
					"%s as its end was traced", applied.result, waiting.result, time.Since(start), InputApplied,
					InputPending)
			}
			if kept(j, epoch) {
				t.Errorf("the job kept epoch %d's batches past its traced end", epoch)
			}
		})
	})
	t.Run("untraced", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			s := newStore()
			c := controlsOn(t, s)
			launch := uuid.New()
			j, owner, epoch := armed(t, s, c, launch)
			if a := j.Batch(gone(t), owner, epoch, clickOf(1), nil); a.result != InputPending {
				t.Fatalf("the batch was answered %+v, want it queued", a)
			}
			s.deafen()
			end(t, s, launch, owner, epoch, coord.ControlReleased)
			for i := range coord.MaxBrowserControlEnds + 1 {
				o, e := take(t, s, launch, fmt.Sprintf("holder-%d", i))
				end(t, s, launch, o, e, coord.ControlReleased)
			}
			if control, _, err := s.Backend.BrowserControl(t.Context(), launch); err != nil {
				t.Fatal(err)
			} else if _, ok := control.Of(epoch); ok {
				t.Fatalf("the lease still carries epoch %d", epoch)
			}
			s.sever()
			time.Sleep(paceCeiling + paceCeiling/5)
			synctest.Wait()
			if kept(j, epoch) {
				t.Errorf("the job kept epoch %d's batches once a read found the lease no longer carrying it", epoch)
			}
		})
	})
}

// EVERY QUEUED BATCH RESTARTS THE IDLE CLOCK: idle is counted from the last
// batch queued, never from a retry or a refused one, so a person acting in
// the browser keeps it, and five minutes past their last batch it ends idle.
//
// Mutations, each red: restart on a retry; never restart.
func TestEveryQueuedBatchRestartsTheIdleClock(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		launch := uuid.New()
		j, owner, epoch := armed(t, s, c, launch)
		renewing, stop := context.WithCancel(t.Context())
		var renewals sync.WaitGroup
		defer renewals.Wait()
		defer stop()
		renewals.Go(func() {
			for {
				select {
				case <-renewing.Done():
					return
				case <-time.After(coord.BrowserControlRenewEvery):
				}
				_, _, _ = s.RenewBrowserControl(renewing, launch, owner, epoch, coord.BrowserControlTTL)
			}
		})
		time.Sleep(4 * time.Minute)
		if a := j.Batch(gone(t), owner, epoch, clickOf(1), nil); a.result != InputPending {
			t.Fatalf("the batch was answered %+v, want it queued", a)
		}
		time.Sleep(2 * time.Minute)
		if a := j.Batch(gone(t), owner, epoch, clickOf(1), nil); a.result != InputPending {
			t.Fatalf("the retry was answered %+v, want it joined", a)
		}
		if a := j.Batch(gone(t), uuidOwner(owner), epoch, clickOf(2), nil); a.result != InputControlNotHeld {
			t.Fatalf("another's batch was answered %+v", a)
		}
		synctest.Wait()
		if tenureOf(t, s, launch, epoch).Ended() {
			t.Fatal("the tenure ended idle five minutes past the hold, a batch queued since")
		}
		time.Sleep(3*time.Minute - time.Second)
		synctest.Wait()
		if tenureOf(t, s, launch, epoch).Ended() {
			t.Fatal("the tenure ended idle before five minutes past the last batch queued")
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if got := tenureOf(t, s, launch, epoch); got.EndedBy != coord.ControlIdle {
			t.Errorf("five minutes past the last batch queued the tenure is %+v, want it ended idle", got)
		}
	})
}

// uuidOwner is owner under another take.
func uuidOwner(owner coord.BrowserControlOwner) coord.BrowserControlOwner {
	owner.Take = uuid.New()
	return owner
}

// A BATCH IS NEVER QUEUED FOR A BOX THAT PLAYS NO INPUT: a job whose box's
// helper checked in naming no batch answers control_unavailable, nothing
// queued; one whose helper has not checked in, its state saying it holds the
// epoch first as after a seat move, or whose relay alone has, answers
// unavailable, to be asked again; a check-in naming batch opens the queue.
//
// Mutations, each red: queue regardless; answer control_unavailable before
// the helper's check-in.
func TestABatchIsNeverQueuedForABoxThatPlaysNoInput(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		launch := uuid.New()
		j := open(t, c, launch)
		synctest.Wait()
		owner, epoch := take(t, s, launch, "jane")
		synctest.Wait()
		j.Box(&browser.StateHold{Job: launch.String(), Epoch: epoch, Phase: browser.HoldHeld})
		if a := j.Batch(gone(t), owner, epoch, clickOf(1), nil); a.result != InputUnavailable ||
			len(queued(t, j, 0)) != 0 {
			t.Errorf("a batch before any check-in was answered %+v, queuing %v; want %s and nothing", a,
				queued(t, j, 0), InputUnavailable)
		}
		j.Checkin(browser.Checkin{V: 1, Job: launch.String(), Supervisor: browser.SupervisorAbsent})
		if a := j.Batch(gone(t), owner, epoch, clickOf(1), nil); a.result != InputUnavailable {
			t.Errorf("a batch after the relay's own check-in was answered %+v, want %s", a, InputUnavailable)
		}
		checkin := browser.Checkin{V: 1, Job: launch.String(), Connected: true,
			Supervisor: browser.SupervisorAnswering, Plays: []browser.Play{browser.PlayHold}}
		j.Checkin(checkin)
		if a := j.Batch(gone(t), owner, epoch, clickOf(1), nil); a.result != InputControlUnavailable ||
			len(queued(t, j, 0)) != 0 {
			t.Errorf("a batch for a box playing hold alone was answered %+v, queuing %v; want %s and nothing", a,
				queued(t, j, 0), InputControlUnavailable)
		}
		time.Sleep(time.Second / browser.BatchRate)
		checkin.Plays = append(checkin.Plays, browser.PlayBatch)
		j.Checkin(checkin)
		if a := j.Batch(gone(t), owner, epoch, clickOf(1), nil); a.result != InputPending {
			t.Errorf("a batch once the box plays batch was answered %+v, want it queued", a)
		}
	})
}

// THE FIRST WAITING COMMAND ALWAYS FITS BESIDE THE LARGEST HOLD: the widest
// batch a panel may send, browser.MaxBatchBytes as the route reads it of text
// that the poll's encoding escapes six-fold, beside a hold whose words are at
// their bound and four ended commands as long, fits a poll's answer, and no
// answer of the queue passes browser.MaxPollAnswerBytes: the queue fits by
// bytes, the first always.
//
// Mutation: fit by a count of commands.
func TestTheFirstWaitingCommandAlwaysFitsBesideTheLargestHold(t *testing.T) {
	t.Parallel()
	words := strings.Repeat("<", browser.MaxHoldWordsBytes)
	hold := &browser.Hold{Job: uuid.NewString(), Epoch: 9, TTLMS: holdTTL.Milliseconds(), Refusal: words,
		Cut: words, Lost: words}
	batch := widestBatch(t)
	var q commandQueue
	for epoch := range int64(4) {
		q.ended(epoch+1, words)
	}
	for range 20 {
		q.batch(9, batch)
	}
	const hubs = 1 << 10
	room := browser.MaxPollAnswerBytes - hubs
	for after := int64(0); after < q.seq; {
		cursor, carried := q.fit(room, hold)
		answer := Poll{Hold: hold, Cursor: cursor, Commands: carried}
		if len(carried) == 0 || encodedLen(answer)+hubs > browser.MaxPollAnswerBytes {
			t.Fatalf("from %d the answer carried %d commands in %d bytes, want one at least within %d", after,
				len(carried), encodedLen(answer)+hubs, browser.MaxPollAnswerBytes)
		}
		q.pass(cursor)
		after = cursor
	}
}

// widestBatch is the batch of text events of "<" whose JSON as a panel
// writes it, unescaped as the route reads it, takes browser.MaxBatchBytes,
// each text at most browser.MaxTextChars and the last cut to fit: a body
// naming its tenure beside it takes more, so no batch a person sends is
// wider as the poll writes it, where each "<" takes six bytes.
func widestBatch(t *testing.T) browser.Batch {
	t.Helper()
	text := func(n int) browser.Event {
		return browser.Event{Kind: browser.EventText, Text: strings.Repeat("<", n), Source: browser.SourcePaste}
	}
	b := browser.Batch{Seq: 1, Boot: caseBoot}
	for {
		b.Events = append(b.Events, text(1))
		room := browser.MaxBatchBytes - panelLen(t, b)
		if room < 0 {
			b.Events = b.Events[:len(b.Events)-1]
			break
		}
		b.Events[len(b.Events)-1] = text(min(1+room, browser.MaxTextChars))
		if 1+room <= browser.MaxTextChars {
			break
		}
	}
	if n := panelLen(t, b); n != browser.MaxBatchBytes || browser.CheckBatch(b, nil) != nil {
		t.Fatalf("the widest batch takes %d bytes as a panel writes it, refused %v; want %d, read whole", n,
			browser.CheckBatch(b, nil), browser.MaxBatchBytes)
	}
	return b
}

// panelLen is how many bytes v takes as a panel's JSON writes it, no
// character escaped that need not be.
func panelLen(t *testing.T, v any) int {
	t.Helper()
	var raw bytes.Buffer
	enc := json.NewEncoder(&raw)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		t.Fatal(err)
	}
	return raw.Len() - len("\n")
}

// A BATCH WHOSE OUTCOME NEVER CAME IS QUEUED AGAIN ON ITS RETRY: once a poll's
// after passed a batch's command and no outcome came, its retry queues it
// again, one copy waiting at most however often it is retried, and only once
// the box holds the epoch, as a new batch; the box's one outcome answers
// every wait and withdraws the copy still waiting, which the box would only
// answer again from its record.
//
// Mutations, each red: join the old wait, and the retry queues nothing; queue
// it again while the box arms; keep the copy once the outcome came.
func TestABatchWhoseOutcomeNeverCameIsQueuedAgainOnItsRetry(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		launch := uuid.New()
		j, owner, epoch := armed(t, s, c, launch)
		if a := j.Batch(gone(t), owner, epoch, clickOf(1), nil); a.result != InputPending {
			t.Fatalf("the batch was answered %+v", a)
		}
		p := pollOf(t, j)
		if _, err := j.Poll(p.Cursor, browser.MaxPollAnswerBytes); err != nil {
			t.Fatal(err)
		}
		j.Box(&browser.StateHold{Job: launch.String(), Epoch: epoch, Phase: browser.HoldArming})
		time.Sleep(time.Second / browser.BatchRate)
		if a := j.Batch(gone(t), owner, epoch, clickOf(1), nil); a.result != InputArming ||
			len(queued(t, j, p.Cursor)) != 0 {
			t.Fatalf("a retry while the box arms was answered %+v, queuing %v; want %s and nothing", a,
				queued(t, j, p.Cursor), InputArming)
		}
		j.Box(&browser.StateHold{Job: launch.String(), Epoch: epoch, Phase: browser.HoldHeld})
		var asks sync.WaitGroup
		answers := make([]batchAnswer, 2)
		for i := range answers {
			time.Sleep(time.Second / browser.BatchRate)
			asks.Go(func() { answers[i] = j.Batch(t.Context(), owner, epoch, clickOf(1), nil) })
			synctest.Wait()
		}
		if got := queued(t, j, p.Cursor); !slices.Equal(got, []int64{1}) {
			t.Fatalf("two retries past the passed command queued %v, want one copy", got)
		}
		j.Outcome(appliedOf(epoch, 1))
		asks.Wait()
		for i, a := range answers {
			if a.result != InputApplied {
				t.Errorf("retry %d was answered %+v, want the outcome", i, a)
			}
		}
		if got := queued(t, j, p.Cursor); len(got) != 0 {
			t.Errorf("once the outcome came the queue still carries %v, want the copy withdrawn", got)
		}
	})
}

// AN OUT_OF_ORDER ANSWERS EVERY RETRY OF ITS BATCH FOR GOOD: the box answers a
// batch that overtook one it never got once its gap of browser.InputBudget
// ends, past the holder's share, so the person learns it from the retry,
// answered from the record and handed nothing. The box gave that seq up with
// every one before it, naming the seq after it: the release sent as that seq
// applies, and so does the next batch; a retry of the batch given up, sent
// after both, is still out_of_order as first answered, handed nothing, and a
// second out_of_order of it, posted late as a copy's, changes no answer.
//
// Mutations, each red: let go of an out_of_order once a batch at the seq it
// names applies; let go of one as it comes; take a later outcome of a batch
// answered already.
func TestAnOutOfOrderAnswersEveryRetryOfItsBatchForGood(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		launch := uuid.New()
		j, owner, epoch := armed(t, s, c, launch)
		srv := newInputServer(t, jobOpenings{verdict: httprelay.Serve, job: j.Job})
		// relayed asks b on the channel, reports whether a poll handed the
		// box its command, and has the box answer out where it did: within
		// the wait, or late, as its gap ends.
		relayed := func(b browser.Batch, out browser.Outcome, late bool) (inputReply, bool) {
			t.Helper()
			var rep inputReply
			var asked sync.WaitGroup
			asked.Go(func() { rep, _ = askInput(t, srv, caseWires().inputs, batchRequestOf(launch, owner, epoch, b)) })
			synctest.Wait()
			p := pollOf(t, j)
			handed := slices.ContainsFunc(p.Commands, func(c browser.Command) bool {
				return c.Kind == browser.CommandBatch && c.Batch == b.Seq
			})
			if _, err := j.Poll(p.Cursor, browser.MaxPollAnswerBytes); err != nil {
				t.Fatal(err)
			}
			reached := time.Now()
			if handed && !late {
				j.Outcome(out)
			}
			asked.Wait()
			if handed && late {
				time.Sleep(browser.InputBudget - time.Since(reached))
				j.Outcome(out)
			}
			return rep, handed
		}
		outOfOrder := func(seq, expected int64) browser.Outcome {
			return browser.Outcome{V: 1, T: browser.OutcomeBatch, Epoch: epoch, Seq: seq,
				Result: browser.BatchOutOfOrder, Expected: expected}
		}
		release := func(seq int64) browser.Batch {
			return browser.Batch{Seq: seq, Boot: caseBoot, Events: []browser.Event{{Kind: browser.EventRelease}}}
		}
		next, retry := time.Second/browser.BatchRate, time.Second // the latter the 503's Retry-After
		for _, step := range []struct {
			name     string
			posted   browser.Outcome // the box's word posted before it is sent
			after    time.Duration
			b        browser.Batch
			out      browser.Outcome
			late     bool
			handed   bool
			want     InputResult
			expected int64
		}{
			{"a batch that overtook one the box never got", browser.Outcome{}, next, clickOf(2), outOfOrder(2, 3),
				true, true, InputPending, 0},
			{"its retry", browser.Outcome{}, retry, clickOf(2), browser.Outcome{}, false, false, InputOutOfOrder, 3},
			{"the release sent as the seq expected", browser.Outcome{}, next, release(3), appliedOf(epoch, 3), false,
				true, InputApplied, 0},
			{"the next batch, numbered after it", browser.Outcome{}, next, clickOf(4), appliedOf(epoch, 4), false,
				true, InputApplied, 0},
			{"a retry of the batch given up, a copy's out_of_order posted late", outOfOrder(2, 5), retry, clickOf(2),
				browser.Outcome{}, false, false, InputOutOfOrder, 3},
			{"a retry of the next batch", browser.Outcome{}, next, clickOf(4), browser.Outcome{}, false, false,
				InputApplied, 0},
		} {
			if step.posted.Seq != 0 {
				j.Outcome(step.posted)
			}
			time.Sleep(step.after)
			rep, handed := relayed(step.b, step.out, step.late)
			if handed != step.handed || rep.Result != step.want || rep.Expected != step.expected {
				t.Errorf("%s reached the box %v and was answered %+v, want it reached %v and %s expecting %d",
					step.name, handed, rep, step.handed, step.want, step.expected)
			}
		}
	})
}

// AN ANSWERED BATCH IS ANSWERED FROM ITS RECORD HOWEVER LITTLE WAIT IS LEFT:
// a retry whose share of the asker's wait is spent before it is asked still
// gets the box's outcome its record holds, never pending.
//
// Mutation: wait on the record and the spent wait as equals, and a retry is
// pending.
func TestAnAnsweredBatchIsAnsweredFromItsRecordHoweverLittleWaitIsLeft(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		j, owner, epoch := armed(t, s, c, uuid.New())
		go func() {
			synctest.Wait()
			j.Outcome(appliedOf(epoch, 1))
		}()
		if a := j.Batch(t.Context(), owner, epoch, clickOf(1), nil); a.result != InputApplied {
			t.Fatalf("the batch was answered %+v", a)
		}
		for i := range 32 {
			time.Sleep(time.Second / browser.BatchRate)
			if a := j.Batch(gone(t), owner, epoch, clickOf(1), nil); a.result != InputApplied {
				t.Fatalf("retry %d, its wait spent, was answered %+v, want the record's outcome", i+1, a)
			}
		}
	})
}

// A BATCH ON A LEASE READ LONGER AGO THAN A RENEWAL IS QUEUED ONLY AFTER A
// READ: past coord.BrowserControlRenewEvery since the job's last live read, a
// batch reads the lease first, two batches meanwhile making one read: live for
// its owner and epoch, both are queued; ended unheard, control_not_held, the
// retry of a batch a poll passed with no outcome included; a read the store
// fails, unavailable; nothing queued for either; and while the lease is unread
// every batch is unavailable.
//
// Mutations, each red: queue on the job's last read whatever its age; queue a
// retry again on it.
func TestABatchOnALeaseReadLongerAgoThanARenewalIsQueuedOnlyAfterARead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		launch := uuid.New()
		j, owner, epoch := armed(t, s, c, launch)
		time.Sleep(coord.BrowserControlRenewEvery + time.Second)
		reads := s.readsOf(launch)
		s.hold()
		share := within(t)
		var asks sync.WaitGroup
		answers := make([]batchAnswer, 2)
		for i := range answers {
			asks.Go(func() { answers[i] = j.Batch(share, owner, epoch, clickOf(int64(i+1)), nil) })
		}
		synctest.Wait()
		if got := queued(t, j, 0); len(got) != 0 || s.readsOf(launch) != reads+1 {
			t.Errorf("before the read landed %v were queued on %d reads, want none on one", got,
				s.readsOf(launch)-reads)
		}
		s.release()
		asks.Wait()
		if got := queued(t, j, 0); !slices.Equal(slices.Sorted(slices.Values(got)), []int64{1, 2}) {
			t.Errorf("once the read found the tenure live %v were queued, want both", got)
		}
		for i, a := range answers {
			if a.result != InputPending {
				t.Errorf("batch %d, queued past a stale read, was answered %+v, want %s", i+1, a, InputPending)
			}
		}

		cursor := pollOf(t, j).Cursor
		if _, err := j.Poll(cursor, browser.MaxPollAnswerBytes); err != nil {
			t.Fatal(err)
		}
		s.deafen()
		if _, _, err := s.Backend.EndBrowserControl(t.Context(), launch, owner, epoch,
			coord.ControlReleased); err != nil {
			t.Fatal(err)
		}
		time.Sleep(coord.BrowserControlRenewEvery + time.Second)
		reads = s.readsOf(launch)
		for _, b := range []browser.Batch{clickOf(1), clickOf(3)} {
			if a := j.Batch(within(t), owner, epoch, b, nil); a.result != InputControlNotHeld {
				t.Errorf("batch %d on a tenure ended unheard was answered %+v, want %s", b.Seq, a,
					InputControlNotHeld)
			}
		}
		if got := queued(t, j, cursor); len(got) != 0 || s.readsOf(launch) == reads {
			t.Errorf("on a tenure ended unheard %v were queued on %d reads, want none on a read",
				got, s.readsOf(launch)-reads)
		}

		launch2 := uuid.New()
		s2 := newStore()
		c2 := controlsOn(t, s2)
		j2, owner2, epoch2 := armed(t, s2, c2, launch2)
		time.Sleep(coord.BrowserControlRenewEvery + time.Second)
		s2.fail(true)
		if a := j2.Batch(within(t), owner2, epoch2, clickOf(1), nil); a.result != InputUnavailable ||
			len(queued(t, j2, 0)) != 0 {
			t.Errorf("a batch whose read failed was answered %+v, queuing %v; want %s and nothing", a,
				queued(t, j2, 0), InputUnavailable)
		}
		time.Sleep(coord.BrowserControlTTL)
		synctest.Wait()
		if a := j2.Batch(gone(t), owner2, epoch2, clickOf(1), nil); a.result != InputUnavailable {
			t.Errorf("a batch while the lease is unread was answered %+v, want %s", a, InputUnavailable)
		}
	})
}

// A HAND-BACK FROM THIS BUILD READS WHOLE AT AN OLDER HOLDER: a hand_back
// request this build encodes carries exactly the members a holder that
// carries no batch declares, batch and latency left out at their zero, so
// that holder reads it with nothing undeclared; a batch's carries no
// hand_back, nor latency where it hands on none.
//
// Mutations, each red: send batch at its zero; send latency at its zero.
func TestAHandBackFromThisBuildReadsWholeAtAnOlderHolder(t *testing.T) {
	t.Parallel()
	owner := coord.BrowserControlOwner{Person: uuid.New(), Credential: "session:x", Take: uuid.New()}
	older := []string{"actor", "budget_ms", "deadline", "epoch", "hand_back", "holder", "id", "kind", "launch_id",
		"node", "seat", "turn_id", "v"}
	for _, tc := range []struct {
		req  inputRequest
		want []string
	}{
		{handBackOf(uuid.New(), owner, 2, HandBack{Result: browser.HandBackDone}), older},
		{batchRequestOf(uuid.New(), owner, 2, clickOf(1)), append(slices.DeleteFunc(slices.Clone(older),
			func(k string) bool { return k == "hand_back" }), "batch")},
	} {
		raw, err := json.Marshal(tc.req)
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]json.RawMessage
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		slices.Sort(tc.want)
		if got := slices.Sorted(maps.Keys(body)); !slices.Equal(got, tc.want) {
			t.Errorf("a %s request carries %v, want %v", tc.req.Kind, got, tc.want)
		}
	}
}
