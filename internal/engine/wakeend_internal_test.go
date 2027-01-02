package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/agent/ledger"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// endedItem is swe's item t-1 as a person's change ended it for swe, with the
// notice of that change and the tracker that reads it so.
func endedItem(end ending) (*worklet.Notify, *staleTasks) {
	return taskAfter(end, itemTask("t-1", worklet.StatusInProgress))
}

// ended is [endedItem] for the task before.
func taskAfter(end ending, before worklet.Task) (*worklet.Notify, *staleTasks) {
	after := before
	end.change(&after)
	tasks := &staleTasks{tasks: map[string]worklet.Task{"t-1": after}}
	if end.kind == worklet.ChangeRemoved {
		delete(tasks.tasks, "t-1")
	}
	notice := worklet.Wake{Kind: end.kind, Before: before, After: after}.Notify(nil)
	// AS THE TRACKER'S WRITER STATES IT.
	notice.Snapshot.LeftUnassigned = after.Assignee == ""
	notice.Snapshot.PrevAssigneeKeepsRoles = after.Assignee == "" && before.Reporter == before.Assignee
	return notice, tasks
}

// ending is one way a task ends for the seat that held it.
type ending struct {
	kind   worklet.ChangeKind
	change func(*worklet.Task)
}

// endings are the ways a task ends under a run at work on it: it is over, or it is
// the seat's no longer.
var endings = map[string]ending{
	"cancelled":          {worklet.ChangeStatus, intoStatus(worklet.StatusCancelled)},
	"finished":           {worklet.ChangeStatus, intoStatus(worklet.StatusDone)},
	"removed":            {worklet.ChangeRemoved, func(*worklet.Task) {}},
	"handed to somebody": {worklet.ChangeAssignee, func(task *worklet.Task) { task.Assignee = "qa" }},
	"left to nobody":     {worklet.ChangeAssignee, func(task *worklet.Task) { task.Assignee = "" }},
}

func intoStatus(status worklet.Status) func(*worklet.Task) {
	return func(task *worklet.Task) { task.Status, task.StatusGroup = status, status.Group() }
}

// endDispatcher is swe's dispatcher over r's engine, its stale notices and its
// runs both asked, whose turns are counted in ran by the wakes each started on.
func endDispatcher(r *routerRig, ran *[][]string) *Dispatcher {
	return &Dispatcher{
		Conditions: func(string) inbox.Conditions {
			return inbox.Conditions{Owned: true, TurnEngineReady: true, AdmitsTriggers: true, SandboxAwaitsAnswer: true}
		},
		Ledgered: inbox.Ledgered, Completions: r.ledger, Now: time.Now,
		StaleWakes: r.e.dropStaleWakes, Beside: r.e.beside, SetAside: r.e.setAside,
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
	for name, how := range endings {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newItemRig(t)
			coordinator := besideRigOf(t, r, 3)
			notice, tasks := endedItem(how)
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

// A COMPLETED TURN THAT READ PAST AN END HIDES IT FROM NO RUN: that turn was another, and
// the one at work on the task is told all the same, no turn starting from it then or later.
// Where the task is the seat's again, the notice is what it always was, read already.
//
// Mutations: let the seen-through mark drop the notice, and the run works on; keep it
// whatever became of the task, and a turn starts on what a turn has read.
func TestATurnThatReadPastAnEndHidesItFromNoRun(t *testing.T) {
	t.Parallel()
	for name, how := range endings {
		for _, over := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, still over %v", name, over), func(t *testing.T) {
				t.Parallel()
				r := newItemRig(t)
				coordinator := besideRigOf(t, r, 3)
				notice, tasks := endedItem(how)
				if !over {
					tasks = &staleTasks{tasks: map[string]worklet.Task{"t-1": itemTask("t-1", worklet.StatusInProgress)}}
				}
				r.e.wakeTasks = tasks
				ran := subscribeBeside(t, r, func(r *routerRig, d *Dispatcher) {
					d.StaleWakes, d.SeenThrough = r.e.dropStaleWakes, r.seen
				})
				at, conversation := seenAt(trackerNotice(t, r.e.notify.registry, "op", "t-1", "ceo", worklet.AuthorHuman,
					notice, 40, "swe"))
				if err := r.seen.Advance(t.Context(), "swe", conversation, at); err != nil {
					t.Fatal(err)
				}
				ev, want := r.tracked(t, "op", "ceo", notice, 40), []string(nil)
				if over {
					want = []string{ev.ID.String()}
				}
				if filed := r.filed(t); !slices.Equal(filed, want) {
					t.Errorf("the run is handed %v, want %v", filed, want)
				}
				runLeaves(t, r, coordinator)
				if got := ran(); len(got) != 0 {
					t.Errorf("turns ran on %v, want none on what a turn has read", got)
				}
			})
		}
	}
}

// WHERE NO RUN WORKS ON WHAT ENDED, ITS NOTICE STARTS NO TURN, and what came with it
// does: a person's words on the task run a turn that is not started on the notice.
//
// Mutation: keep the notice where no run took it, and a turn starts on it.
func TestAnEndNoRunWorksOnStartsNoTurn(t *testing.T) {
	t.Parallel()
	for name, how := range endings {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := chartRigFor(t, newRouterRigFor(t, "lead", "chat:C1"))
			besideRigOf(t, r, 3)
			notice, tasks := endedItem(how)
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
	for name, how := range endings {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newItemRig(t)
			besideRigOf(t, r, 3)
			notice, tasks := endedItem(how)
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

// A TASK THAT IS THE SEAT'S AGAIN ENDED FOR NOBODY, however it had ended. The notice, read
// once the task is open and the seat's, tells a run nothing and starts no turn; read while
// nobody can say, on a failed read or a node that reads no tracker, it is told as it was
// written, and still starts none.
//
// Mutations: tell the end whatever became of the task, and the run stops work that is its
// own; judge a hand-off alone so, and a reopened or restored task does; keep the notice a
// read could not settle for a turn, and one starts on a task that is over.
func TestAnEndTakenBackIsNoEnd(t *testing.T) {
	t.Parallel()
	open := map[string]worklet.Task{"t-1": itemTask("t-1", worklet.StatusInProgress)}
	for name, how := range endings {
		for now, c := range map[string]struct {
			tasks taskReader
			told  bool
		}{
			"the seat's again":  {&staleTasks{tasks: open}, false},
			"could not be read": {&staleTasks{failing: map[string]bool{"t-1": true}, tasks: open}, true},
			"no tracker read":   {nil, true},
		} {
			t.Run(name+", "+now, func(t *testing.T) {
				t.Parallel()
				r := newItemRig(t)
				notice, _ := endedItem(how)
				r.e.wakeTasks = c.tasks
				ev := r.tracked(t, "op", "ceo", notice, 40)
				r.e.routeSeat(t.Context(), "swe", r.subject, r.group, newSeatRoute())
				if told := slices.Contains(r.filed(t), ev.ID.String()); told != c.told {
					t.Errorf("the run is told of the end: %v, want %v", told, c.told)
				}
				left, ends := r.e.dropStaleWakes(t.Context(), "swe", []*events.Event{ev})
				if (len(ends) == 1) != c.told || len(left) != len(ends) {
					t.Errorf("dispatch leaves %d, %d of them an end's; want an end: %v, and nothing for a turn",
						len(left), len(ends), c.told)
				}
			})
		}
	}
}

// A SEAT THAT ALSO FILED THE TASK VERIFIES ITS OUTCOME, though it held it: with no run of
// the seat on the task its end starts the turn a reporter's notice starts, whether or not
// the task is the seat's again. Every run at work on it hears the end first, and what a run
// read starts no turn after. Nor does an end that a completed turn read past.
//
// Mutations: judge the notice by the reason it is told under, and nobody checks what the
// seat filed; tell the first run alone, and the second works on; let the mark start the
// turn, or take the answer a reporter owes for one no later turn gave, and one runs on
// what a turn has read.
func TestTheEndOfATaskTheSeatFiledStartsItsReportersTurn(t *testing.T) {
	t.Parallel()
	for name, how := range endings {
		before := itemTask("t-1", worklet.StatusInProgress)
		before.Reporter = "swe"
		notice, over := taskAfter(how, before)
		open := &staleTasks{tasks: map[string]worklet.Task{"t-1": itemTask("t-1", worklet.StatusInProgress)}}
		for now, c := range map[string]struct {
			tasks *staleTasks
			read  bool
		}{"over": {over, false}, "the seat's again": {open, false}, "read by a turn": {over, true}} {
			t.Run(name+", no run on it, "+now, func(t *testing.T) {
				t.Parallel()
				r := chartRigFor(t, newRouterRigFor(t, "lead", "chat:C1"))
				besideRigOf(t, r, 3)
				r.e.wakeTasks = c.tasks
				ev := trackerNotice(t, r.e.notify.registry, "op", "t-1", "ceo", worklet.AuthorHuman, notice, 40, "swe")
				var ran, want [][]string
				d := endDispatcher(r, &ran)
				d.SeenThrough = r.seen
				if c.read {
					at, conversation := seenAt(ev)
					if err := r.seen.Advance(t.Context(), "swe", conversation, at); err != nil {
						t.Fatal(err)
					}
				} else {
					want = [][]string{{ev.ID.String()}}
				}
				d.Dispatch(t.Context(), "swe", []*events.Event{ev})
				if !slices.EqualFunc(ran, want, slices.Equal) {
					t.Errorf("turns ran on %v, want %v", ran, want)
				}
			})
		}
		t.Run(name+", two runs on it", func(t *testing.T) {
			t.Parallel()
			r := newItemRig(t)
			coordinator := besideRigOf(t, r, 4)
			r.startRunOn(t, "run-2", "t-1")
			if err := coordinator.OnStarted(t.Context(), types.ExecutorLaunched{AgentHandle: "swe", TurnID: "run-2"}); err != nil {
				t.Fatal(err)
			}
			r.e.wakeTasks = over
			ran := subscribeBeside(t, r, func(r *routerRig, d *Dispatcher) { d.StaleWakes = r.e.dropStaleWakes })
			r.tracked(t, "op", "ceo", notice, 40)
			for _, turn := range []string{"run-1", "run-2"} {
				if got := r.heldBy(t, turn); got != 1 {
					t.Errorf("%s holds %d messages, want the end", turn, got)
				}
			}
			r.readWakes(t, 1)
			parks(t, r, coordinator, "run-2")
			runLeaves(t, r, coordinator)
			if got := ran(); len(got) != 0 {
				t.Errorf("turns ran on %v, want none on what a run read", got)
			}
		})
	}
}

// AN END OLDER THAN A RUN IS NO NEWS TO IT: it took the task up as it was by then, on a
// person's words that waited with the notice, and is not told to stop before it answers
// them. The run that was at work as the task ended is told.
//
// Mutation: tell whichever run is on the task, and the one that began on it over stops.
func TestARunThatBeganAfterAnEndIsNotToldOfIt(t *testing.T) {
	t.Parallel()
	for name, how := range endings {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newItemRig(t)
			notice, tasks := endedItem(how)
			r.e.wakeTasks = tasks
			r.tracked(t, "op", "ceo", notice, 40)
			r.startRunOn(t, "run-2", "t-1")
			r.e.routeSeat(t.Context(), "swe", r.subject, r.group, newSeatRoute())
			for turn, want := range map[string]int{"run-1": 1, "run-2": 0} {
				if got := r.heldBy(t, turn); got != want {
					t.Errorf("%s holds %d messages, want %d", turn, got, want)
				}
			}
		})
	}
}

// AN END THAT COMES WHILE A RUN'S TURN IS LAUNCHING IS TOLD: the run's record is newer than
// the end, its work is not. The end that started the turn is no news to it, and neither is
// one that came before.
//
// Mutations: go by when the record was written, and the run that was launching works on;
// tell a run whose work began on the end, and it hears of its own trigger.
func TestARunHearsOfAnEndThatCameAsItLaunched(t *testing.T) {
	t.Parallel()
	for name, how := range endings {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newItemRig(t)
			coordinator := besideRigOf(t, r, 5)
			notice, tasks := endedItem(how)
			r.e.wakeTasks = tasks
			end := trackerNotice(t, r.e.notify.registry, "op", "t-1", "ceo", worklet.AuthorHuman, notice, 40, "swe")
			for turn, since := range map[string]time.Time{
				"run-2": end.Timestamp.Add(-time.Second), "run-3": end.Timestamp, "run-4": end.Timestamp.Add(time.Second),
			} {
				r.startRunOn(t, turn, "t-1", func(run *sandbox.PendingRun) {
					run.WorkSince, run.CreatedAt = since, end.Timestamp.Add(time.Minute)
				})
				if err := coordinator.OnStarted(t.Context(), types.ExecutorLaunched{AgentHandle: "swe", TurnID: turn}); err != nil {
					t.Fatal(err)
				}
			}
			subscribeBeside(t, r, func(r *routerRig, d *Dispatcher) { d.StaleWakes = r.e.dropStaleWakes })
			if err := r.q.Publish(t.Context(), r.subject, end); err != nil {
				t.Fatal(err)
			}
			for turn, want := range map[string]int{"run-1": 1, "run-2": 1, "run-3": 0, "run-4": 0} {
				if got := r.heldBy(t, turn); got != want {
					t.Errorf("%s holds %d messages, want %d", turn, got, want)
				}
			}
		})
	}
}

// startRunOn puts a second run of swe's on the store, turn's, working item from a
// conversation of its own, whose record each of with has set further.
func (r *routerRig) startRunOn(t *testing.T, turn, item string, with ...func(*sandbox.PendingRun)) {
	t.Helper()
	ctx := t.Context()
	run := sandbox.PendingRun{TurnID: turn, AgentID: sweAgent, AgentHandle: "swe",
		Role: "SWE", Harness: "claude-code", TraceID: "tr-" + turn, CreatedAt: time.Now().UTC(), Requester: "lead",
		ConversationKey: "chat:" + turn, WorkItem: &types.WorkItem{Backend: types.WorkWorklet, ID: item, Key: "ENG-1"},
		Steer: sandbox.RunSteer{Seat: r.runs.anchor(turn, sweAgent, "swe")}}
	for _, set := range with {
		set(&run)
	}
	if _, err := r.store.BeginLaunch(ctx, run, sandbox.Fence{}); err != nil {
		t.Fatal(err)
	}
	if ok, err := r.store.MarkSuspended(ctx, turn,
		sandbox.Suspension{Launch: sandboxtest.JobOf(t, r.store, turn),
			State: json.RawMessage(`{"version":4}`), Iteration: 1}); err != nil || !ok {
		t.Fatalf("MarkSuspended = %v, %v", ok, err)
	}
}

// EVERY RUN OF THE SEAT ON A TASK HEARS THAT IT IS OVER, once each: the one working in
// the task's own conversation, and one that came to it from elsewhere. One on another
// task hears nothing, and one that waits on a person is not waited for: it is told as
// it is carried on. What a person writes there still goes to one run.
//
// Mutations: stop at the first run that takes the notice, and the second works on; wait for
// the run that takes none, and neither is told.
func TestEveryRunOnATaskHearsThatItEnded(t *testing.T) {
	t.Parallel()
	for name, how := range endings {
		for _, capped := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, at the cap %v", name, capped), func(t *testing.T) {
				t.Parallel()
				r := newItemRig(t)
				r.startRunOn(t, "run-2", "t-1")
				r.startRunOn(t, "run-3", "t-2")
				r.startRunOn(t, "run-4", "t-1")
				r.park(t, "run-4", sandboxtest.Question("which region?", sandbox.AskToRequester), "lead")
				notice, tasks := endedItem(how)
				r.e.wakeTasks = tasks
				r.tracked(t, "op", "ceo", notice, 40)
				r.tracked(t, "op-words", "ceo", personMention("t-1", "c-1"), 41)
				memo := newRouteMemo()
				for range 2 {
					mail, err := r.q.Backlog(t.Context(), r.subject, r.group, routeReadLimit)
					if err != nil {
						t.Fatal(err)
					}
					runs, err := r.store.ListActiveForSeat(t.Context(), "swe")
					if err != nil {
						t.Fatal(err)
					}
					for _, ev := range mail {
						if answered, _, _ := r.e.routeWake(t.Context(), "swe", runs, ev, nil, capped, memo, nil); !answered {
							t.Errorf("the message %s was left undecided", ev.ID)
						}
					}
				}
				for turn, want := range map[string]int{"run-1": 2, "run-2": 1, "run-3": 0, "run-4": 0} {
					if got := r.heldBy(t, turn); got != want {
						t.Errorf("%s holds %d messages, want %d", turn, got, want)
					}
				}
			})
		}
	}
}

// A RUN THAT ENDS ITS TASK TELLS THE SEAT'S OTHER RUNS ON IT, and never itself: one on
// another task hears nothing, and no turn starts. The notice waits for no run: where the one
// that made it is alone on the task it is let go of at once, since set aside it would wait
// on that run and cut its harness's passes short.
//
// Mutations: hand it to the run that made it, and that run reads its own change; let it
// wait aside as mail does, and it waits on its maker; tell no run, and the other works on.
func TestARunThatEndsItsTaskTellsTheSeatsOtherRuns(t *testing.T) {
	t.Parallel()
	for name, how := range endings {
		for _, alone := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, alone on it %v", name, alone), func(t *testing.T) {
				t.Parallel()
				r := newItemRig(t)
				coordinator := besideRigOf(t, r, 5)
				want := map[string]int{"run-1": 0, "run-3": 0}
				on := map[string]string{"run-3": "t-2"}
				if !alone {
					want["run-2"], on["run-2"] = 1, "t-1"
				}
				for turn, item := range on {
					r.startRunOn(t, turn, item)
					if err := coordinator.OnStarted(t.Context(), types.ExecutorLaunched{AgentHandle: "swe", TurnID: turn}); err != nil {
						t.Fatalf("OnStarted: %v", err)
					}
				}
				notice, tasks := endedItem(how)
				r.e.wakeTasks = tasks
				end := trackerNotice(t, r.e.notify.registry, "op", "t-1", "swe", worklet.AuthorAgent, notice, 40, "swe",
					func(record *worklet.MutationRecord) { record.TurnID = "run-1" })
				var ran [][]string
				d := endDispatcher(r, &ran)
				d.SetAside = func(context.Context, string, besideAnswer, []*events.Event) error {
					t.Error("the notice waits aside")
					return nil
				}
				if got := d.Dispatch(t.Context(), "swe", []*events.Event{end}); got.Outcome != queue.OutcomeAck || len(ran) != 0 {
					t.Errorf("the notice answered %v and ran %v, want acked unrun", got.Outcome, ran)
				}
				for turn, want := range want {
					if got := r.heldBy(t, turn); got != want {
						t.Errorf("%s holds %d messages, want %d", turn, got, want)
					}
				}
			})
		}
	}
}

// A RUN CARRIED ON READS WHAT BECAME OF ITS TASK, for whichever tracker task it works on:
// one over, one removed with its history, one a colleague holds now. A run on no task
// of the tracker reads none, and a read that fails is an error, never "still yours". An
// end from while its turn was launching is told, and the one that started it is not.
//
// Mutations: answer nothing for a task that is gone, or go by when the run's record was
// written, and the run works on.
func TestACarriedOnRunReadsWhatBecameOfItsTask(t *testing.T) {
	t.Parallel()
	began := time.Now().UTC()
	run := sandbox.PendingRun{TurnID: "run-1", AgentHandle: "swe", CreatedAt: began,
		WorkItem: &types.WorkItem{Backend: types.WorkWorklet, ID: "t-1", Key: "ENG-1"}}
	over := itemTask("t-1", worklet.StatusCancelled)
	over.Key, over.StatusEnteredAt = "ENG-1", began.Add(time.Minute)
	for name, c := range map[string]struct {
		tasks *staleTasks
		want  *prompts.TaskLeft
		fails bool
	}{
		"cancelled": {tasks: &staleTasks{tasks: map[string]worklet.Task{"t-1": over}},
			want: &prompts.TaskLeft{Key: "ENG-1", Finished: "cancelled"}},
		"gone": {tasks: &staleTasks{}, want: &prompts.TaskLeft{Key: "ENG-1", Removed: true}},
		"still its seat's": {tasks: &staleTasks{tasks: map[string]worklet.Task{
			"t-1": itemTask("t-1", worklet.StatusInProgress)}}},
		"not read": {tasks: &staleTasks{failing: map[string]bool{"t-1": true}}, fails: true},
	} {
		e := &Engine{wakeTasks: c.tasks}
		got, err := e.taskLeftFor("swe", "run-1", run.WorkItem, takenUpAt(run), nil)(t.Context())
		if (err != nil) != c.fails || (got == nil) != (c.want == nil) || got != nil && *got != *c.want {
			t.Errorf("a run whose task is %s reads %+v, %v; want %+v, failing %v", name, got, err, c.want, c.fails)
		}
	}
	for name, c := range map[string]struct {
		since time.Time
		told  bool
	}{
		"while its turn was launching": {since: began, told: true},
		"and started its turn":         {since: over.StatusEnteredAt},
	} {
		late := run
		late.CreatedAt, late.WorkSince = over.StatusEnteredAt.Add(time.Second), c.since
		e := &Engine{wakeTasks: &staleTasks{tasks: map[string]worklet.Task{"t-1": over},
			history: cancelledAt("op-end", over.StatusEnteredAt)}}
		got, err := e.taskLeftFor("swe", "run-1", late.WorkItem, takenUpAt(late), nil)(t.Context())
		if err != nil || (got != nil) != c.told {
			t.Errorf("a run whose task ended %s reads %+v, %v; want it told: %v", name, got, err, c.told)
		}
	}
	elsewhere := run
	elsewhere.WorkItem = &types.WorkItem{Backend: "desk", ID: "t-1"}
	if (&Engine{wakeTasks: &staleTasks{}}).taskLeftFor("swe", "run-1", elsewhere.WorkItem, began, nil) != nil {
		t.Error("a run on another tracker's item reads the engine's own tracker")
	}
}

// cancelledAt is the history of a task the change op cancelled at, as the store keeps it.
func cancelledAt(op string, at time.Time) []worklet.HistoryEntry {
	return []worklet.HistoryEntry{{ID: op, Kind: string(worklet.ChangeStatus), Actor: "ceo",
		At: statelog.AppliedInstant(at), Fields: map[string]any{"status": map[string]any{
			"from": string(worklet.StatusInProgress), "to": string(worklet.StatusCancelled)}}}}
}

// NO BRIEF OF A TURN TELLS IT THE END THAT STARTED IT, its first nor a relaunch's, off the
// wake as the tracker's feed and parser make it: alone, or beside older words. The run's
// row keeps which wakes started the turn, for a relaunch by any node; one an older build
// wrote back has lost them, and the end of a single wake stays untold. An end that did not
// start the turn is told, at the very instant of the words that did.
//
// Mutations, each red: go by the instants alone; keep no wake on the row; lose them as the
// row's turn is resumed; or, for a row without them, compare the instants uncut.
func TestNoBriefTellsATurnTheEndThatStartedIt(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 9, 0, 0, 123_456_789, time.UTC)
	for name, c := range map[string]struct {
		op    string
		older bool
		told  bool
	}{
		"alone":                       {op: "op-end"},
		"beside older words":          {op: "op-end", older: true},
		"another end at that instant": {op: "op-other", told: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, _ := spendingEngine(t)
			notice, tasks := endedItem(endings["cancelled"])
			over := tasks.tasks["t-1"]
			over.StatusEnteredAt = statelog.AppliedInstant(at)
			tasks.tasks["t-1"], tasks.history = over, cancelledAt(c.op, at)
			e.wakeTasks = tasks
			rig := rigRuns(t, e, nil)
			// THE FEED'S STAMP on the wake: the log's own instant, uncut.
			end := trackerNotice(t, e.notify.registry, "op-end", "t-1", "ceo", worklet.AuthorHuman, notice, 41, "swe")
			end.Timestamp = at
			evs := []*events.Event{end}
			if c.older {
				words := taskWake("t-1", over.Key)
				words.Timestamp = at.Add(-time.Hour)
				evs = []*events.Event{words, end}
			}
			if _, err := e.runTurn(t.Context(), Request{Handle: "swe", RunID: "run-1", Events: evs,
				WorkKey:   inbox.WorkKeyFor(evs, inbox.Ledgered),
				WorkSince: inbox.WorkSinceFor(evs, inbox.Ledgered)}); err != nil {
				t.Fatalf("runTurn: %v", err)
			}
			started := rig.runners["claude-code"].Started()
			if len(started) != 1 {
				t.Fatalf("the turn started %d jobs, want its first", len(started))
			}
			said := over.Key + " was set to cancelled by ceo after this work was asked for"
			if told := strings.Contains(started[0].Brief, "was set to cancelled"); told != c.told ||
				told && !strings.Contains(started[0].Brief, said) {
				t.Errorf("the first brief tells the end: %v, want %v, as after\n%s", told, c.told, started[0].Brief)
			}
			row := rig.row(t, "run-1")
			if !slices.Equal(row.WakeIDs, wakeIDsOf(evs)) {
				t.Errorf("the row says %v started its turn, want %v", row.WakeIDs, wakeIDsOf(evs))
			}
			rows := map[string]sandbox.PendingRun{"its own row": row}
			if !c.older && !c.told {
				rows["a row an older build wrote back"] = writtenBackWithout(t, row, "wake_ids")
			}
			for which, row := range rows {
				company := e.Company()
				in := resumeInput{Company: company, Run: row, Turn: resumedTurn(row,
					company.Org.AgentSeatByHandle("swe"), company.Org, turnctx.NewHolds(nil))}
				input, _, err := e.parkedTurnRunner(t.Context(), company, in, nil)
				if err != nil {
					t.Fatalf("the relaunch by %s: %v", which, err)
				}
				left, err := input.TaskLeft(t.Context())
				if err != nil || (left != nil) != c.told || left != nil && left.Before {
					t.Errorf("a relaunch by %s reads %+v, %v; want the end told: %v, as after", which, left, err, c.told)
				}
				if got := input.Turn.Context.WakeIDs; !slices.Equal(got, row.WakeIDs) {
					t.Errorf("a relaunch by %s carries the wakes %v, want %v", which, got, row.WakeIDs)
				}
			}
		})
	}
}

// writtenBackWithout is row as a build that does not know field reads it and writes it
// back: every other field as it was.
func writtenBackWithout(t *testing.T, row sandbox.PendingRun, field string) sandbox.PendingRun {
	t.Helper()
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields[field]; !ok {
		t.Fatalf("the row holds no %q", field)
	}
	delete(fields, field)
	var back sandbox.PendingRun
	if raw, err = json.Marshal(fields); err == nil {
		err = json.Unmarshal(raw, &back)
	}
	if err != nil {
		t.Fatal(err)
	}
	return back
}

// A TURN'S FIRST BRIEF SAYS THAT ITS TASK IS OVER, and whether it was before the words that
// started the turn or came after them: they may be about a finished task, or have waited
// for room or for a run of their conversation, the notice of the end being news to no run.
// A tracker that does not answer keeps no turn from launching.
//
// Mutations, each red: read it for a relaunch alone; go by when the turn began, by which
// every such end is old; or leave out one over before.
func TestAFirstBriefSaysItsTaskIsOver(t *testing.T) {
	t.Parallel()
	asked := time.Now().UTC().Add(-time.Hour)
	over := itemTask("t-1", worklet.StatusCancelled)
	over.StatusEnteredAt = asked.Add(time.Minute)
	tasks := map[string]worklet.Task{"t-1": over}
	for name, c := range map[string]struct {
		tasks *staleTasks
		since time.Time
		told  string
	}{
		"ended while it waited": {tasks: &staleTasks{tasks: tasks}, since: asked, told: "after"},
		"over when it was written": {tasks: &staleTasks{tasks: tasks}, since: over.StatusEnteredAt.Add(time.Minute),
			told: "before"},
		"still its seat's": {tasks: &staleTasks{tasks: map[string]worklet.Task{
			"t-1": itemTask("t-1", worklet.StatusInProgress)}}, since: asked},
		"not read": {tasks: &staleTasks{failing: map[string]bool{"t-1": true}}, since: asked},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, _ := spendingEngine(t)
			e.wakeTasks = c.tasks
			rig := rigRuns(t, e, nil)
			if _, err := e.runTurn(t.Context(), Request{Handle: "swe", WorkKey: "wk-1", RunID: "run-1",
				WorkSince: c.since, Events: []*events.Event{taskWake("t-1", "ENG-1")}}); err != nil {
				t.Fatalf("runTurn: %v", err)
			}
			started := rig.runners["claude-code"].Started()
			if len(started) != 1 {
				t.Fatalf("the turn started %d jobs, want its first", len(started))
			}
			for _, when := range []string{"before", "after"} {
				said := "ENG-1 was set to cancelled " + when + " this work was asked for"
				if told := strings.Contains(started[0].Brief, said); told != (when == c.told) {
					t.Errorf("the first brief says %q: %v, want its task told as ended %q\n%s", said, told, c.told, started[0].Brief)
				}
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
	for name, how := range endings {
		notice, tasks := endedItem(how)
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
