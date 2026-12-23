package engine

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A Worklet state notice about work the seat holds ([worklet.StateNotice],
// [worklet.Reason.Held]) whose relation ended starts no turn (ADR-0162): it
// asks nothing of the seat any more, however late it arrives, and its inbox
// row still tells it. Every such notice is moot once its item was finished,
// removed or handed to somebody else; a `blocking` one also once every
// dependent it names was finished, removed or no longer waits on the item; an
// `unblocked` one also once its item is blocked again. A flow notice, told to
// a lead, is moot once its item was finished or removed or has left the state
// it told of, judged only where the read can tell ([worklet.FlowLeft]). Words are
// never moot. The notice that itself tells an end is judged on its mark ([seatEndOf]).

// dropStaleWakes is [Dispatcher.StaleWakes]: evs less the state notices whose
// relation ended, each logged, and which of those left start no turn all the same:
// the notices of an end ([worklet.SeatEndTold]), which a run at work on the item
// hears before the dispatcher lets go of them.
func (e *Engine) dropStaleWakes(ctx context.Context, handle string,
	evs []*events.Event) (left, ends []*events.Event) {

	tasks := e.taskReads()
	if tasks == nil {
		// NONE CAN BE JUDGED: each runs but an end's, which never does.
		ends = slices.DeleteFunc(slices.Clone(evs), func(ev *events.Event) bool {
			return seatEndOf(ev) != worklet.SeatEndTold
		})
		return evs, ends
	}
	return staleWakes(ctx, tasks, worklet.TrackerNow(e.FleetTime()), handle, evs)
}

// taskReads is the tracker a seat's task is judged on, nil on a node that reads none.
func (e *Engine) taskReads() taskReader {
	if e.wakeTasks != nil {
		return e.wakeTasks
	}
	if e.router == nil {
		return nil
	}
	return e.router.Work()
}

// takenUpAt is when run's work began: the earliest of what started its turn, or, where
// nothing says, when its record was written. THE RECORD COMES AS THE TURN LAUNCHES, so a
// task that ended while it was being prepared would else be news to nobody.
// An end that started the turn together with older words is told once more as it is
// carried on: what the end says is true, and the brief asks the run to weigh it.
func takenUpAt(run sandbox.PendingRun) time.Time {
	if run.WorkSince.IsZero() {
		return run.CreatedAt
	}
	return run.WorkSince
}

// taskLeftFor is the read of how item, the task handle's turn works on, ended for the
// seat, before or after since, when that work began ([worklet.LeftSeat]), for every brief
// the turn launches on. THE FIRST TOO: words about a task that is over start a turn, a
// message may wait for its turn, for room or a run of its conversation, and the notice of
// an end that came meanwhile is let go where no run is at work on the task. A later one's
// may have found the run waiting, its box gone, or its record full. Nil for a turn on
// no task of the tracker.
func (e *Engine) taskLeftFor(handle, turn string, item *types.WorkItem,
	since time.Time) func(context.Context) (*prompts.TaskLeft, error) {

	tasks := e.taskReads()
	if tasks == nil || item == nil || item.Backend != types.WorkWorklet || item.ID == "" {
		return nil
	}
	return func(ctx context.Context) (*prompts.TaskLeft, error) {
		detail, err := tasks.Task(ctx, item.ID, worklet.DetailWants{History: true},
			statelog.Freshness{Level: statelog.DefaultReadLevel(statelog.SurfaceSeat)})
		if errors.Is(err, worklet.ErrNoTask) {
			// PURGED, its history with it.
			return &prompts.TaskLeft{Key: item.Key, Removed: true}, nil
		}
		if err != nil {
			return nil, err
		}
		left, ok := worklet.LeftSeat(detail, handle, turn, since)
		if !ok {
			return nil, nil
		}
		return &prompts.TaskLeft{Key: left.Key, Finished: string(left.Status), Removed: left.Removed,
			Holder: left.Holder, By: left.By, Before: left.Before}, nil
	}
}

// moot reports whether ev is a state notice of a relation that ended since, which
// no run is told of and dispatch drops ([Engine.dropStaleWakes]).
func (e *Engine) moot(ctx context.Context, handle string, ev *events.Event) bool {
	left, _ := e.dropStaleWakes(ctx, handle, []*events.Event{ev})
	return len(left) == 0
}

// staleWakes is [Engine.dropStaleWakes] over tasks, each item's flow read at
// now ([worklet.TrackerNow]).
func staleWakes(ctx context.Context, tasks taskReader, now time.Time, handle string,
	evs []*events.Event) (left, ends []*events.Event) {
	left = evs[:0:0]
	for _, ev := range evs {
		switch seatEndOf(ev) {
		case worklet.SeatEndWakes:
			// FOR ANOTHER ROLE OF THE SEAT, which the task's end does not settle.
			left = append(left, ev)
			continue
		case worklet.SeatEndTold:
			if n, again := heldAgain(ctx, tasks, handle, ev); again {
				noteStale(ctx, handle, ev, n.Metadata[worklet.MetaTaskID],
					worklet.Reason(n.Metadata[worklet.MetaVia]), "the task is the seat's again")
				continue
			}
			left, ends = append(left, ev), append(ends, ev)
			continue
		}
		item, reason, why := staleWake(ctx, tasks, now, handle, ev)
		if why == "" {
			left = append(left, ev)
			continue
		}
		noteStale(ctx, handle, ev, item, reason, why)
	}
	return left, ends
}

// seatEndOf is the end ev tells its seat of, "" for any other event. A task the seat
// only FILED or was mentioned on, finished, is none: that asks it to check the
// outcome, or to answer. BY THE PARSER'S MARK, never the reason, and by one rule
// however the task ended: it is news to a run at work on the task unless the task is
// open and the seat's again, and it starts a turn only for another role of the seat.
func seatEndOf(ev *events.Event) worklet.SeatEnd {
	n, _ := events.DataAs[*types.ExternalNotification](ev)
	return worklet.SeatEndOf(n)
}

// endedIn is the turn of the seat's own that made the end ev tells of, "" for any other
// event ([worklet.EndedIn]).
func endedIn(ev *events.Event) string {
	n, _ := events.DataAs[*types.ExternalNotification](ev)
	return worklet.EndedIn(n)
}

// tellsOwnEnd reports whether ev is the notice that a task the seat held is over for
// it, whatever else it is to the seat ([worklet.SeatEnd]).
func tellsOwnEnd(ev *events.Event) bool { return seatEndOf(ev) != "" }

// endTakenBack reports whether ev, the notice of an end, is no news any more: its
// task is open and handle's again. A task that could not be read is not known to be,
// so the notice is told as it was written.
func (e *Engine) endTakenBack(ctx context.Context, handle string, ev *events.Event) bool {
	tasks := e.taskReads()
	if tasks == nil {
		return false
	}
	_, again := heldAgain(ctx, tasks, handle, ev)
	return again
}

// heldAgain is [Engine.endTakenBack] over tasks, with ev's notice. The read is
// floored at the notice's own change, so a node behind it never reads the task as it
// was before.
func heldAgain(ctx context.Context, tasks taskReader, handle string,
	ev *events.Event) (*types.ExternalNotification, bool) {

	n, ok := events.DataAs[*types.ExternalNotification](ev)
	if !ok {
		return nil, false
	}
	item := n.Metadata[worklet.MetaTaskID]
	at, err := statelog.ParsePosition(notify.TriggerOf(ev))
	if item == "" || err != nil || at.IsZero() {
		return n, false
	}
	detail, err := tasks.Task(ctx, item, worklet.DetailWants{},
		statelog.FloorAt(statelog.DefaultReadLevel(statelog.SurfaceSeat), at))
	return n, err == nil && taskEnded(detail, nil) == "" && detail.Task.Assignee == handle
}

// noteStale logs ev, a wake about item under reason, dropped as why.
func noteStale(ctx context.Context, handle string, ev *events.Event, item string, reason worklet.Reason, why string) {
	log.InfoContext(ctx, "work_wake_stale", "seat", handle, "event", ev.ID.String(),
		"item", item, "reason", string(reason), "why", why,
		"detail", "the item no longer asks anything of this seat; no turn runs for this wake")
}

// noteUnheard logs the notices of an end that no run of the seat was at work to
// hear, dropped as any other wake about an item that is over.
func noteUnheard(ctx context.Context, handle string, ends []*events.Event) {
	for _, ev := range ends {
		if n, ok := events.DataAs[*types.ExternalNotification](ev); ok {
			noteStale(ctx, handle, ev, n.Metadata[worklet.MetaTaskID], worklet.Reason(n.Metadata[worklet.MetaVia]),
				"it told the item's end, and no run of the seat is at work on it")
		}
	}
}

// staleWake names ev's item, its reason and why the wake is moot, or "" for a
// wake that is no state notice about held work or the item's flow, or one a
// read could not settle. Every read is floored at the wake's own change, so a
// node behind it never reads a fresh assignment as removed.
func staleWake(ctx context.Context, tasks taskReader, now time.Time, handle string,
	ev *events.Event) (item string, reason worklet.Reason, why string) {

	n, ok := events.DataAs[*types.ExternalNotification](ev)
	if !ok {
		return "", "", ""
	}
	reason, state := worklet.StateNotice(n)
	told, flow := worklet.WakeFlow(n.Metadata)
	flow = flow && reason == worklet.ReasonFlow
	if !state || (!reason.Held() && !flow) {
		return "", "", ""
	}
	item = n.Metadata[worklet.MetaTaskID]
	at, err := statelog.ParsePosition(notify.TriggerOf(ev))
	if item == "" || err != nil || at.IsZero() {
		return "", "", ""
	}
	fresh := statelog.FloorAt(statelog.DefaultReadLevel(statelog.SurfaceSeat), at)
	var want worklet.DetailWants
	if flow {
		// THE ITEM'S FLOW NOW, which only a read at an instant answers.
		want.Clock = &worklet.DayClock{Now: now, Zone: time.UTC}
	}
	detail, err := tasks.Task(ctx, item, want, fresh)
	switch why = taskEnded(detail, err); {
	case why != "":
		return item, reason, why
	case err != nil:
		return "", "", ""
	case flow:
		// A LEAD TOLD OF A COLLEAGUE'S ITEM: not reassigned away from it.
		if worklet.FlowLeft(told, detail.Flow, detail.FlowLive) {
			return item, reason, "it left the state it told of"
		}
		return "", "", ""
	case detail.Task.Assignee != handle:
		return item, reason, "reassigned"
	case reason == worklet.ReasonUnblocked && detail.Blocked:
		return item, reason, "blocked again"
	case reason == worklet.ReasonBlocking &&
		dependentsEnded(ctx, tasks, item, worklet.WakeDependents(n.Metadata), fresh):
		return item, reason, "its dependents ended"
	}
	return "", "", ""
}

// taskEnded is why a task a read answered with err is over, "removed" or
// "finished", or "" for one still open or not read.
func taskEnded(detail worklet.TaskDetail, err error) string {
	switch {
	case errors.Is(err, worklet.ErrNoTask):
		return "removed"
	case err != nil:
		return ""
	case detail.Task.Removed != nil:
		return "removed"
	case detail.Task.Status.Group().Finished():
		return "finished"
	}
	return ""
}

// dependentsEnded reports whether a `blocking` notice on blocker named
// dependents and every one was finished, removed or no longer waits on
// blocker. One a read could not settle keeps the notice.
func dependentsEnded(ctx context.Context, tasks taskReader, blocker string, dependents []string,
	fresh statelog.Freshness) bool {

	if len(dependents) == 0 {
		return false
	}
	for _, id := range dependents {
		detail, err := tasks.Task(ctx, id, worklet.DetailWants{}, fresh)
		if taskEnded(detail, err) != "" {
			continue
		}
		if err != nil || waitsOn(detail.Task, blocker) {
			return false
		}
	}
	return true
}

// waitsOn reports whether task's own edges still name blocker as one it waits
// on.
func waitsOn(task worklet.Task, blocker string) bool {
	return slices.ContainsFunc(task.Relations, func(r worklet.Relation) bool {
		return r.Kind == worklet.RelationWaitingOn && r.Other == blocker
	})
}
