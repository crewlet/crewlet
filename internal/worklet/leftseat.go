package worklet

import (
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/changefeed"
	"github.com/crewlet/crewlet/internal/statelog"
)

// TaskLeft is how a task's work ended for a seat that works on it
// ([LeftSeat]).
type TaskLeft struct {
	// Key names the task.
	Key string

	// Status is the finished status it was moved to, "" for one removed or
	// handed on.
	Status Status

	// Removed says it was removed. With neither, it was taken off the seat, and
	// Holder is who holds it now, "" for nobody.
	Removed bool
	Holder  string

	// By is who made the change, or gave the task to Holder, "" where the task's
	// history as read does not say.
	By string

	// Before says it was over before the turn's work began.
	Before bool
}

// LeftSeat is how detail's task ended for seat, whose turn's work began at since, false
// where it did not: a task still the seat's, one that never was (a mention's turn works on
// somebody else's) or was handed on by then, one the turn itself ended, and one whose end
// started the turn, which is no news to it (startedBy). ONE OVER BY THEN IS TOLD
// ([TaskLeft.Before]): words about a finished task need not say that it is.
//
// detail is read with its history, WHICH ALONE SAYS THE SEAT HELD THE TASK and which
// turn moved it. The history is one page: a hand-over behind it is not seen, so FALSE IS
// NOT "STILL THE SEAT'S", and an end behind it is told naming nobody, since it may be
// the turn's own or the one that started it.
func LeftSeat(detail TaskDetail, seat, turn string, since time.Time, wakes []string) (TaskLeft, bool) {
	task := detail.Task
	since = statelog.AppliedInstant(since)
	left := TaskLeft{Key: task.Key}
	var ended time.Time
	var made func(HistoryEntry) bool
	switch {
	case task.Removed != nil:
		left.Removed, ended = true, task.Removed.At
		made = func(e HistoryEntry) bool { return e.Kind == string(ChangeRemoved) }
	case task.Status.Group().Finished():
		left.Status, ended = task.Status, task.StatusEnteredAt
		made = func(e HistoryEntry) bool { return movedTo(e, "status") == string(task.Status) }
	case task.Assignee == seat:
		return TaskLeft{}, false
	default:
		left.Holder = task.Assignee
		made = func(e HistoryEntry) bool { return movedFrom(e, "assignee") == seat }
	}
	for _, entry := range detail.History {
		if !made(entry) {
			continue
		}
		if left.Before = entry.At.Before(since); turn != "" && entry.TurnID == turn || startedBy(entry, seat, since, wakes) ||
			left.Before && ended.IsZero() {
			return TaskLeft{}, false
		}
		left.By = entry.Actor
		if left.Holder != "" {
			// WHO HOLDS IT NOW MAY HAVE IT FROM ANOTHER HAND than took it from
			// the seat; the newest first, as the history is.
			left.By = gaveTo(detail.History, left.Holder)
		}
		return left, true
	}
	if ended.IsZero() {
		return TaskLeft{}, false
	}
	left.Before = statelog.AppliedInstant(ended).Before(since)
	return left, true
}

// startedBy reports whether entry's change is among wakes, the ids of every event seat's
// turn was dispatched for: a wake's id derives from its change's ([changefeed.WakeID]).
// NEVER BY ITS INSTANT, which the history keeps cut to the store's precision and no earlier
// than the task's rows before it, and the wake as the log stamped it. Only a turn whose
// wakes are not known, by a record an older build wrote, goes by since, cut alike.
func startedBy(entry HistoryEntry, seat string, since time.Time, wakes []string) bool {
	if len(wakes) == 0 {
		return entry.At.Equal(since)
	}
	return slices.Contains(wakes, changefeed.WakeID(entry.ID, seat).String())
}

// gaveTo is who last made holder the task's holder in history, newest first.
func gaveTo(history []HistoryEntry, holder string) string {
	for _, entry := range history {
		if movedTo(entry, "assignee") == holder {
			return entry.Actor
		}
	}
	return ""
}

// movedFrom and movedTo are the sides of the move of field entry records, ""
// where it moved none.
func movedFrom(entry HistoryEntry, field string) string { return movedSide(entry, field, "from") }
func movedTo(entry HistoryEntry, field string) string   { return movedSide(entry, field, "to") }

func movedSide(entry HistoryEntry, field, side string) string {
	delta, _ := entry.Fields[field].(map[string]any)
	value, _ := delta[side].(string)
	return value
}
