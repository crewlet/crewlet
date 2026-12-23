package engine

import (
	"fmt"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/worklet"
)

// newItemRig is [newChartRig] whose run-1 works for lead on Worklet item t-1.
func newItemRig(t *testing.T) *routerRig {
	t.Helper()
	return chartRigFor(t, newRouterRigFor(t, "lead", worklet.ItemConversation("t-1")))
}

// tracked publishes to swe's inbox what the tracker's feed makes of actor's change
// n to item t-1, committed at seq of its log.
func (r *routerRig) tracked(t *testing.T, op, actor string, n *worklet.Notify, seq uint64) *events.Event {
	t.Helper()
	ev := trackerNotice(t, r.e.notify.registry, op, "t-1", actor, worklet.AuthorHuman, n, seq, "swe")
	if err := r.q.Publish(t.Context(), r.subject, ev); err != nil {
		t.Fatal(err)
	}
	return ev
}

// cancelledTask is a person's cancelling of item, which swe holds or, where another
// seat does, works on beside it.
func cancelledTask(item, assignee string) *worklet.Notify {
	before := itemTask(item, worklet.StatusInProgress)
	if before.Assignee = assignee; assignee != "swe" {
		before.Collaborators = []string{"swe"}
	}
	after := before
	after.Status, after.StatusGroup = worklet.StatusCancelled, worklet.StatusCancelled.Group()
	return worklet.Wake{Kind: worklet.ChangeStatus, Before: before, After: after}.Notify(nil)
}

// AN EVENT THE RUN'S RECORD HAD NO ROOM FOR RUNS A TURN OF ITS OWN, though the run
// read a later word. Its item was cancelled at 100 and the shared room was spent;
// the requester's word at 101 took the room kept for them and was read. That read
// says nothing of the event, which nobody was handed.
//
// Mutation: move the conversation's mark at a run's read, and the event is dropped
// unread.
func TestAnEventRefusedForRoomRunsThoughALaterWordWasRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newItemRig(t)
	const holds = (sandbox.MaxJobWakes - sandbox.KeptJobWakes) * sandbox.MaxItemWakes
	for i := range holds {
		r.tracked(t, fmt.Sprintf("op-%d", i), "ceo", personMention("t-1", fmt.Sprintf("c-%d", i)), uint64(10+i))
	}
	r.e.routeSeat(ctx, "swe", r.subject, r.group, newRouteMemo())
	refused := r.tracked(t, "op-cancelled", "ceo", cancelledTask("t-1", "qa"), 100)
	if !byPosition(refused) {
		t.Fatal("no position could drop the event, so the case proves nothing")
	}
	word := r.tracked(t, "op-word", "lead", personMention("t-1", "c-word"), 101)
	r.e.routeSeat(ctx, "swe", r.subject, r.group, newRouteMemo())
	if filed := r.filed(t); slices.Contains(filed, refused.ID.String()) || !slices.Contains(filed, word.ID.String()) {
		t.Fatalf("the record holds %v, want the requester's word and not the event", filed)
	}
	r.claims(t, word)
	surviving, skipped := r.dispatcher().dropWorked(ctx, "swe", []*events.Event{refused, word})
	if len(surviving) != 1 || surviving[0].ID != refused.ID || skipped[word.ID] != skipJoined {
		t.Errorf("%d deliveries run and %v are skipped, want the refused event run and the read word joined",
			len(surviving), skipped)
	}
}

// claims has run-1 read ev off its record, as a hook that hands it over does.
func (r *routerRig) claims(t *testing.T, ev *events.Event) {
	t.Helper()
	row, found := mustRow(t, r.store, "run-1"), false
	for _, n := range wakeItems(row.Steer.Notes) {
		for _, w := range r.runs.openWakes("run-1", n) {
			if w.ID == ev.ID.String() {
				r.runs.claim(t.Context(), identityOfRun(row), []steer.Wake{w})
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("run-1's record holds no %s to read", ev.ID)
	}
}

// AN EVENT ON THE RUN'S RECORD THAT NO STEP READ RUNS A TURN OF ITS OWN, though a
// later message of the same item was read first: the run ends, and its delivery is
// neither the run's nor read past.
//
// Mutation: move the conversation's mark at the claim, or claim what the run's
// ending never saw read, and this goes red.
func TestAFiledEventNobodyReadRunsThoughALaterMessageWasRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newItemRig(t)
	unread := r.tracked(t, "op-status", "ceo", statusNotice("t-1", nil), 100)
	later := r.tracked(t, "op-later", "lead", personMention("t-1", "c-later"), 101)
	r.e.routeSeat(ctx, "swe", r.subject, r.group, newRouteMemo())
	if filed := r.filed(t); len(filed) != 2 || !slices.Contains(filed, unread.ID.String()) {
		t.Fatalf("the record holds %v, want the event and the comment", filed)
	}
	r.claims(t, later)
	ending := r.endingRow(t, `{"outcome":"completed","delivered":true}`, nil)
	if err := r.runs.ended(ctx, ending); err != nil {
		t.Fatal(err)
	}
	surviving, skipped := r.dispatcher().dropWorked(ctx, "swe", []*events.Event{unread, later})
	if len(surviving) != 1 || surviving[0].ID != unread.ID || skipped[later.ID] != skipJoined {
		t.Errorf("%d deliveries run and %v are skipped, want the unread event run and the read comment joined",
			len(surviving), skipped)
	}
}

// A RUN IS TOLD WHAT ITS TURN IS HELD TO, and what it reads and does nothing about
// is not used up. A task assigned to the seat asks for an act on the tracker, so the
// run that reads it is told so, its turn owes it, and once that turn completes
// without it the assignment runs a turn of its own. News of an item somebody else
// holds asks for nothing, and ends with the run that read it.
//
// Mutations: tell the run only of what obliges the seat past its item, and it is not
// told; take what the turn owes from that too, and nobody works the assignment.
func TestARunIsToldWhatItsTurnOwes(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		notice *worklet.Notify
		owes   bool
	}{
		"an assignment": {statusNotice("t-1", nil), true},
		"news of an item it works on beside another seat": {cancelledTask("t-1", "qa"), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newItemRig(t)
			ev := r.tracked(t, "op", "ceo", c.notice, 40)
			r.readWakes(t, 1)
			row := mustRow(t, r.store, "run-1")
			if !slices.Equal(r.filed(t), []string{ev.ID.String()}) {
				t.Fatal("the run did not read it")
			}
			for _, n := range wakeItems(row.Steer.Notes) {
				for _, w := range r.runs.openWakes("run-1", n) {
					if w.OwesAnswer != c.owes {
						t.Errorf("the run is told it asks for something: %v, want %v", w.OwesAnswer, c.owes)
					}
				}
			}
			if got := parkedReply(t, r.runs, row); got.Awaited() != c.owes {
				t.Errorf("its turn owes %v, want something: %v", got, c.owes)
			}
			if err := r.runs.ended(ctx, r.owedRow(t, `{"outcome":"completed"}`, sandbox.EndFacts{})); err != nil {
				t.Fatal(err)
			}
			if surviving, _ := r.dispatcher().dropWorked(ctx, "swe", []*events.Event{ev}); (len(surviving) == 1) != c.owes {
				t.Errorf("after the turn did nothing about it %d deliveries run, want one: %v", len(surviving), c.owes)
			}
		})
	}
}

// A STATE NOTICE OF WORK THE SEAT NO LONGER HOLDS IS NEWS TO NO RUN. Dispatch would
// drop it, so the router leaves it there and tells its writer nothing; one the seat
// still holds, and one whose item could not be read, join. SO DOES THE NOTICE THAT
// ENDED IT: it starts no turn, and a run at work on the item is told to stop by it.
//
// Mutations: file without asking whether the notice still holds, and the run is told
// of a task that moved on; judge the end's own notice as any other, and the run works
// on for hours on a cancelled task.
func TestAMootStateNoticeJoinsNoRun(t *testing.T) {
	t.Parallel()
	held := worklet.StatusInProgress
	task := itemTask("t-1", held)
	removal := worklet.Wake{Kind: worklet.ChangeRemoved, Before: task, After: task}.Notify(nil)
	handOff, _ := endedItem(endings["handed to somebody"])
	for name, c := range map[string]struct {
		notice   *worklet.Notify
		assignee string
		status   worklet.Status
		failing  bool
		joins    bool
		runs     bool
	}{
		"handed on since":           {statusNotice("t-1", nil), "qa", held, false, false, false},
		"cancelled since":           {statusNotice("t-1", nil), "swe", worklet.StatusCancelled, false, false, false},
		"still the seat's":          {statusNotice("t-1", nil), "swe", held, false, true, true},
		"could not be read":         {statusNotice("t-1", nil), "qa", held, true, true, true},
		"the notice of its end":     {cancelledTask("t-1", "swe"), "swe", worklet.StatusCancelled, false, true, false},
		"the notice of its removal": {removal, "swe", "", false, true, false},
		"the notice of a hand-off":  {handOff, "qa", held, false, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newItemRig(t)
			task := itemTask("t-1", c.status)
			task.Assignee = c.assignee
			tasks := map[string]worklet.Task{"t-1": task}
			if c.status == "" {
				delete(tasks, "t-1")
			}
			r.e.wakeTasks = &staleTasks{tasks: tasks, failing: map[string]bool{"t-1": c.failing}}
			ev := r.tracked(t, "op", "ceo", c.notice, 40)
			r.e.routeSeat(t.Context(), "swe", r.subject, r.group, newRouteMemo())
			if joined := slices.Contains(r.filed(t), ev.ID.String()); joined != c.joins {
				t.Errorf("the notice joined: %v, want %v", joined, c.joins)
			}
			if told := toldOf(r, ev); told != "" {
				t.Errorf("its writer is told %q", told)
			}
			left, ends := r.e.dropStaleWakes(t.Context(), "swe", []*events.Event{ev})
			if (len(left) == 1) != c.joins || (len(left) > len(ends)) != c.runs {
				t.Errorf("dispatch leaves %d, %d of them an end's; want one left: %v, for a turn: %v",
					len(left), len(ends), c.joins, c.runs)
			}
		})
	}
}

// BELOW THE CAP THE ROUTER SAYS NOTHING IT DOES NOT DECIDE. A message about none of
// the seat's runs is the dispatcher's, which may start it beside them: its writer
// is told it waits only where the seat is at its cap and it does.
//
// Mutation: tell whatever is left on the inbox, and a message that starts at once is
// told it runs after the running work.
func TestAMessageLeftToTheDispatcherIsToldItWaitsOnlyAtTheCap(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		limit int
		told  string
	}{"at the cap": {1, runsAfterLine}, "below it": {3, ""}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRouterRig(t)
			besideRigOf(t, r, c.limit)
			chartRigFor(t, r)
			ev := r.post(t, "ceo", "chat:C2", "and fix the logo", 8)
			r.e.routeSeat(t.Context(), "swe", r.subject, r.group, newRouteMemo())
			if filed := r.filed(t); len(filed) != 0 {
				t.Fatalf("a message about other work joined the run: %v", filed)
			}
			if told := toldOf(r, ev); told != c.told {
				t.Errorf("its writer is told %q, want %q", told, c.told)
			}
		})
	}
}
