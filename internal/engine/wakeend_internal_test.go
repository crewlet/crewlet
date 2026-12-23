package engine

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/agent/ledger"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/worklet"
)

// endedItem is swe's item t-1 as a person's change ended it, as status or removed
// (""), with the notice of that change and the tracker that reads it so.
func endedItem(status worklet.Status) (*worklet.Notify, *staleTasks) {
	before := itemTask("t-1", worklet.StatusInProgress)
	if status == "" {
		return worklet.Wake{Kind: worklet.ChangeRemoved, Before: before, After: before}.Notify(nil), &staleTasks{}
	}
	after := before
	after.Status, after.StatusGroup = status, status.Group()
	return worklet.Wake{Kind: worklet.ChangeStatus, Before: before, After: after}.Notify(nil),
		&staleTasks{tasks: map[string]worklet.Task{"t-1": after}}
}

// endings are the ways a task ends under a run at work on it.
var endings = map[string]worklet.Status{
	"cancelled": worklet.StatusCancelled, "finished": worklet.StatusDone, "removed": "",
}

// endDispatcher is swe's dispatcher over r's engine, its stale notices and its
// runs both asked, whose turns are counted in ran by the wakes each started on.
func endDispatcher(r *routerRig, ran *[][]string) *Dispatcher {
	return &Dispatcher{
		Conditions: func(string) inbox.Conditions {
			return inbox.Conditions{Owned: true, TurnEngineReady: true, AdmitsTriggers: true, SandboxAwaitsAnswer: true}
		},
		Ledgered: inbox.Ledgered, Completions: r.ledger, Now: time.Now, NoteDeferred: func(string) {},
		StaleWakes: r.e.dropStaleWakes, Beside: r.e.beside, SetAside: r.e.setAside, HoldAside: r.e.holdAside,
		Turn: func(_ context.Context, req Request) (turn.Result, error) {
			*ran = append(*ran, wakeIDsOf(req.Events))
			return turn.Result{Decision: phase.Done}, nil
		},
	}
}

// BELOW THE SEAT'S CAP A RUN HEARS THAT ITS TASK IS OVER. There the dispatcher takes
// the notice, not the router, and it both drops the notices of work that is over and
// hands a run what is about its work: the run is told, no turn starts from it, and
// none does once the run has left either.
//
// Mutation: drop the end's own notice with the others, before the seat's runs are
// asked, and no run is ever told; keep it past them, and a turn starts on a task that
// is over.
func TestBelowTheCapARunHearsThatItsTaskEnded(t *testing.T) {
	t.Parallel()
	for name, status := range endings {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newItemRig(t)
			coordinator := besideRigOf(t, r, 3)
			notice, tasks := endedItem(status)
			r.e.wakeTasks = tasks
			ran := subscribeBeside(t, r, func(r *routerRig, d *Dispatcher) { d.StaleWakes = r.e.dropStaleWakes })
			ev := r.tracked(t, "op", "ceo", notice, 40)
			if filed := r.filed(t); !slices.Equal(filed, []string{ev.ID.String()}) {
				t.Errorf("the run is handed %v, want the notice of its task's end", filed)
			}
			runLeaves(t, r, coordinator)
			if got := ran(); len(got) != 0 {
				t.Errorf("turns ran on %v, want none on a task that is over", got)
			}
		})
	}
}

// WHERE NO RUN WORKS ON WHAT ENDED, ITS NOTICE STARTS NO TURN, and what came with it
// does: a person's words on the task run a turn that is not started on the notice.
//
// Mutation: keep the notice where no run took it, and a turn starts on it.
func TestAnEndNoRunWorksOnStartsNoTurn(t *testing.T) {
	t.Parallel()
	for name, status := range endings {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := chartRigFor(t, newRouterRigFor(t, "lead", "chat:C1"))
			besideRigOf(t, r, 3)
			notice, tasks := endedItem(status)
			r.e.wakeTasks = tasks
			end := trackerNotice(t, r.e.notify.registry, "op-end", "t-1", "qa", worklet.AuthorHuman, notice, 41, "swe")
			words := trackerNotice(t, r.e.notify.registry, "op-words", "t-1", "qa", worklet.AuthorHuman,
				personMention("t-1", "c-1"), 40, "swe")
			var ran [][]string
			d := endDispatcher(r, &ran)
			if got := d.Dispatch(t.Context(), "swe", []*events.Event{end}); got.Outcome != queue.OutcomeAck || len(ran) != 0 {
				t.Errorf("the notice alone answered %v and ran %v, want acked unrun", got.Outcome, ran)
			}
			d.Dispatch(t.Context(), "swe", []*events.Event{words, end})
			if len(ran) != 1 || !slices.Equal(ran[0], []string{words.ID.String()}) {
				t.Errorf("turns ran on %v, want one on the words alone", ran)
			}
			if filed := r.filed(t); len(filed) != 0 {
				t.Errorf("a run at work on something else is handed %v", filed)
			}
		})
	}
}

// THE NOTICE OF AN END IS NOBODY'S ANSWER, AND LOSES NONE. A run parked on a question
// is offered what a person wrote and never the notice beside it, which is newer and
// would lend it its instant and its text; and the notice outlives the answer it came
// with, so the run that carries on is told. A delivery that comes back, its node gone
// before it was settled, gives the answer once and still tells the end.
//
// Mutations: offer the whole delivery, and the notice is part of the answer; settle it
// with the answer, and the run is never told.
func TestTheNoticeOfAnEndIsNobodysAnswer(t *testing.T) {
	t.Parallel()
	for name, status := range endings {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newItemRig(t)
			besideRigOf(t, r, 3)
			notice, tasks := endedItem(status)
			r.e.wakeTasks = tasks
			words := trackerNotice(t, r.e.notify.registry, "op-words", "t-1", "ceo", worklet.AuthorHuman,
				personMention("t-1", "c-1"), 40, "swe")
			end := trackerNotice(t, r.e.notify.registry, "op-end", "t-1", "ceo", worklet.AuthorHuman, notice, 41, "swe")
			var ran, offered [][]string
			d := endDispatcher(r, &ran)
			d.Answer = func(_ context.Context, _ string, reply sandbox.Reply) (sandbox.AnswerDisposition, error) {
				offered = append(offered, wakeIDsOf(reply.Events))
				return sandbox.AnswerConsumed, nil
			}
			for _, delivery := range []string{"the first time", "come back"} {
				got := d.Dispatch(t.Context(), "swe", []*events.Event{words, end})
				if got.Outcome != queue.OutcomeAside {
					t.Errorf("%s: the delivery answered %v, want set aside for the run", delivery, got.Outcome)
				}
				if len(offered) != 1 || !slices.Equal(offered[0], []string{words.ID.String()}) {
					t.Errorf("%s: the answers offered are %v, want the words alone, once", delivery, offered)
				}
				if filed := r.filed(t); !slices.Equal(filed, []string{end.ID.String()}) {
					t.Errorf("%s: the run is handed %v, want the end alone", delivery, filed)
				}
			}
			d.Dispatch(t.Context(), "swe", []*events.Event{end})
			if len(offered) != 1 || len(ran) != 0 {
				t.Errorf("the notice alone was offered as an answer or ran a turn: %v, %v", offered, ran)
			}
		})
	}
}

// stoppedRun is the phases of a turn whose run ended having done nothing, counting the
// rounds it is sent back for.
type stoppedRun struct{ rounds int }

func (s *stoppedRun) Resume(context.Context, []ledger.Iteration) (turn.Work, turn.Surface, error) {
	return turn.Work{Outcome: turn.OutcomeNoAction, Summary: "the task is over, so I stopped"}, turn.Surface{}, nil
}

func (s *stoppedRun) Execute(context.Context, int, string, []ledger.Iteration) (turn.Work, turn.Surface, error) {
	s.rounds++
	return turn.Work{Outcome: turn.OutcomeNoAction, Summary: "still nothing to do"}, turn.Surface{}, nil
}

func (s *stoppedRun) Review(context.Context, int, turn.Work, []ledger.Iteration) (turn.Review, error) {
	return turn.Review{Decision: phase.Done}, nil
}

// A RUN TOLD THAT ITS TASK IS OVER MAY STOP. The notice asks for no answer and no act,
// so the turn owes nothing for it: a run that stops ends its turn, with no round more
// and nothing left to run again. News of a task the seat filed for somebody else still
// asks it to check the outcome.
//
// Mutations: have the end owe what an assignment does, and the run is sent back to
// write on a task that is over; have no finished task owe anything, and nobody checks
// what the seat filed.
func TestARunToldItsTaskIsOverMayStop(t *testing.T) {
	t.Parallel()
	type told struct {
		notice *worklet.Notify
		tasks  *staleTasks
		owes   bool
	}
	cases := map[string]told{}
	for name, status := range endings {
		notice, tasks := endedItem(status)
		cases[name] = told{notice, tasks, false}
	}
	before := itemTask("t-1", worklet.StatusInProgress)
	before.Assignee, before.Reporter = "qa", "swe"
	after := before
	after.Status, after.StatusGroup = worklet.StatusDone, worklet.StatusDone.Group()
	cases["finished, filed by the seat"] = told{
		worklet.Wake{Kind: worklet.ChangeStatus, Before: before, After: after}.Notify(nil),
		&staleTasks{tasks: map[string]worklet.Task{"t-1": after}}, true}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newItemRig(t)
			r.e.wakeTasks = c.tasks
			ev := r.tracked(t, "op", "ceo", c.notice, 40)
			r.readWakes(t, 1)
			row := mustRow(t, r.store, "run-1")
			for _, n := range wakeItems(row.Steer.Notes) {
				for _, w := range r.runs.openWakes("run-1", n) {
					if w.OwesAnswer != c.owes {
						t.Errorf("the run is told it asks for something: %v, want %v", w.OwesAnswer, c.owes)
					}
				}
			}
			run := &stoppedRun{}
			res, err := turn.Run(t.Context(), run, turn.Settings{MaxIterations: 3},
				turn.Input{RunID: "run-1", Reply: parkedReply(t, r.runs, row), Resume: true, Round: 1})
			if err != nil {
				t.Fatal(err)
			}
			if (run.rounds > 0) != c.owes || (!c.owes && res.Decision != phase.Skipped) {
				t.Errorf("the run that stopped was sent back %d times and its turn ended %q; want sent back: %v",
					run.rounds, res.Decision, c.owes)
			}
			if err := r.runs.ended(t.Context(), r.owedRow(t, `{"outcome":"completed"}`, sandbox.EndFacts{})); err != nil {
				t.Fatal(err)
			}
			if left, _ := r.dispatcher().dropWorked(t.Context(), "swe", []*events.Event{ev}); (len(left) == 1) != c.owes {
				t.Errorf("after the turn %d deliveries are left to run, want one: %v", len(left), c.owes)
			}
		})
	}
}
