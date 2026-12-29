package sandbox

import (
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
)

// EVERY EVENT OF A RUN SAYS WHAT ITS TURN HOLDS OF ITS AGENT'S EMAILS as the event goes out: it is kept
// longer than the run's row can be, and whoever may not read those emails is shown it without its words. The
// emails came in the middle of this run, after its launch said that it held none.
//
// Mutation: build one of them with events.New, or stamp it from the launch.
func TestEveryEventOfARunSaysWhatItHoldsOfEmails(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(*coordRig){
		"it answers": func(r *coordRig) { r.runner.Finish(Result{Success: true}) },
		"it is lost": func(r *coordRig) {
			r.runner.Finish(Result{Success: true})
			r.runner.CollectErr = errBoxGoneMidRead
		},
		"it asks": func(r *coordRig) {
			r.ask("t1", Ask{Question: "which one?", To: AskToTeam, Decision: choosing("which one?")})
			r.runner.Finish(Result{})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			rig.launch("t1")
			launched := rig.queue.count()
			if _, err := rig.pending.HoldEmails(t.Context(), "t1", executorkeep.EmailOfMany); err != nil {
				t.Fatal(err)
			}
			end(rig)
			payload, ev := rig.completion("t1")
			if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
				t.Fatalf("OnCompleted: %v", err)
			}
			rig.queue.mu.Lock()
			defer rig.queue.mu.Unlock()
			if len(rig.queue.published) == launched {
				t.Fatal("nothing was published of how it went on, so this proves nothing")
			}
			for i, p := range rig.queue.published {
				want := executorkeep.EmailOfMany
				if i < launched {
					want = executorkeep.EmailNone
				}
				if p.event.Emails != want {
					t.Errorf("%s says that its turn held %q of its agent's emails, want %q", p.event.Type, p.event.Emails, want)
				}
			}
		})
	}
}

// SO DOES WHAT IS HANDED TO A RUN ON ITS SEAT'S CONTROL TOPIC, which is built apart from the run's other events.
//
// Mutation: leave the word off one of the two.
func TestWhatIsHandedToARunSaysWhatItHoldsOfEmails(t *testing.T) {
	t.Parallel()
	for name, hand := range map[string]func(*coordRig, types.ExecutorFinished, *events.Event) error{
		"its completion, announced afresh": func(r *coordRig, ev types.ExecutorFinished, trigger *events.Event) error {
			return r.coordinator.renew(r.t.Context(), ev, trigger)
		},
		"an answer to its question": func(r *coordRig, ev types.ExecutorFinished, _ *events.Event) error {
			_, err := AnswerDesk{Pending: r.pending, Queue: r.queue}.Deliver(r.t.Context(),
				types.ExecutorAnswerGiven{TurnID: ev.TurnID, LaunchID: ev.LaunchID, Answer: "The blue one."})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			rig.launch("t1")
			if _, err := rig.pending.HoldEmails(t.Context(), "t1", executorkeep.EmailOfMany); err != nil {
				t.Fatal(err)
			}
			rig.runner.Finish(Result{Success: true})
			ev, trigger := rig.completion("t1")
			trigger.Emails = executorkeep.EmailOfMany // As the waiter that announced it says.
			before := rig.queue.count()
			if err := hand(rig, ev, trigger); err != nil {
				t.Fatal(err)
			}
			rig.queue.mu.Lock()
			defer rig.queue.mu.Unlock()
			handed := rig.queue.published[before:]
			if len(handed) != 1 || handed[0].event.Emails != executorkeep.EmailOfMany {
				t.Errorf("handed over is %+v, want one event that says that its turn held emails", handed)
			}
		})
	}
}

// WHY A LAUNCH FAILED BEGINS WITH NO WORD THAT ITS RUN WROTE, since the first line of it is shown to whoever may not
// read the emails that the run held: neither its last text, which a harness can give for its error, nor the question
// it had asked. Whoever may read them finds all of it below, and an error of the harness's own stays where it was.
//
// Mutation: put what the run had asked or reported on the line that says why the engine ended it, or record a last
// text as the error that it was given for.
func TestWhyALaunchFailedBeginsWithNoWordOfTheRun(t *testing.T) {
	t.Parallel()
	const words = "The zebra offer: 4,200 EUR by Friday."
	const said = words + "\nI stopped there."
	const atCap = "the run was ended at its turn's wall-clock cap, 1970-01-01T00:00:00Z, before it finished; what it had " +
		"done by then is collected."
	for name, c := range map[string]struct {
		result Result
		line   string
	}{
		"its last text is its error": {Result{Text: said, Error: said}, "the run ended in an error, and this was its last text"},
		"it stands after how the run ended": {Result{Text: said, Error: "error_during_execution: " + said},
			"the run ended in an error, and this was its last text"},
		"its server went away": {cutOff(Result{Text: said, Error: said}, LossBoxGone),
			"the run was cut off before it finished, when " + LossBoxGone.Why() + "."},
		"the engine ended it":                   {endedAtDeadline(Result{Text: said, Error: said}, time.Unix(0, 0), ""), atCap},
		"the engine ended it, and it had asked": {endedAtDeadline(Result{Error: said}, time.Unix(0, 0), said), atCap},
		"its harness had an error":              {Result{Text: said, Error: "Not logged in\n" + said}, "Not logged in"},
	} {
		why, _ := launchFailure(PendingRun{}, c.result)
		if line := types.ReasonLine(why); line != c.line {
			t.Errorf("%s: it failed on %q, want %q", name, line, c.line)
		}
		if !strings.Contains(why, said) {
			t.Errorf("%s: what the run said is lost from\n%s", name, why)
		}
	}
}
