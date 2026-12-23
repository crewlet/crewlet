package worklet

import (
	"time"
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

	// By is who made the change, "" where the task's history as read does not
	// say.
	By string
}

// LeftSeat is how detail's task ended for seat since a turn of it began at
// since, false where it did not: a task still the seat's, one that never was
// (a turn a mention started works on somebody else's), one over before the turn
// began, and one the turn itself ended, which is no news to it.
//
// detail is read with its history, WHICH ALONE SAYS THE SEAT HELD THE TASK and which
// turn moved it. A hand-over behind the changes read, or one the read has not
// reached yet, is not seen: FALSE IS NOT "STILL THE SEAT'S".
func LeftSeat(detail TaskDetail, seat, turn string, since time.Time) (TaskLeft, bool) {
	task := detail.Task
	left := TaskLeft{Key: task.Key}
	var ended time.Time
	var made func(HistoryEntry) bool
	switch {
	case task.Removed != nil:
		left.Removed, left.By, ended = true, task.Removed.By, task.Removed.At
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
		if turn != "" && entry.TurnID == turn || entry.At.Before(since) {
			return TaskLeft{}, false
		}
		left.By = entry.Actor
		return left, true
	}
	if ended.IsZero() || ended.Before(since) {
		return TaskLeft{}, false
	}
	return left, true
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
