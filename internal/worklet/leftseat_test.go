package worklet_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A TASK LEFT ITS SEAT WHERE SOMEBODY ELSE ENDED IT WHILE THE SEAT'S TURN WORKED ON
// IT, read off the task's own history as the tracker writes it. What the turn did
// itself, what was so before it began, a task the seat never held, and one it holds
// again are no such news.
//
// Mutations: leave out the turn, and a run is told its own hand-over as somebody's;
// leave out the instant, and one started on a finished task is told it just ended;
// judge the holder alone, and a run a mention started is told it lost a task it never
// had.
func TestATaskLeavesItsSeatByWhatOthersDidMeanwhile(t *testing.T) {
	t.Parallel()
	to := func(handle string) worklet.TaskPatch { return worklet.TaskPatch{Assignee: &handle} }
	set := func(status worklet.Status) worklet.TaskPatch { return worklet.TaskPatch{Status: &status} }
	type step struct {
		turn   string
		patch  worklet.TaskPatch
		kind   worklet.ChangeKind
		remove bool
	}
	handOver := func(turn, handle string) step {
		return step{turn: turn, patch: to(handle), kind: worklet.ChangeAssignee}
	}
	for name, c := range map[string]struct {
		holder string
		steps  []step
		late   bool
		want   *worklet.TaskLeft
	}{
		"still the seat's":       {holder: "swe"},
		"handed to somebody":     {holder: "swe", steps: []step{handOver("", "qa")}, want: &worklet.TaskLeft{Holder: "qa"}},
		"taken away":             {holder: "swe", steps: []step{handOver("", "")}, want: &worklet.TaskLeft{}},
		"handed on twice":        {holder: "swe", steps: []step{handOver("", "qa"), handOver("", "ops")}, want: &worklet.TaskLeft{Holder: "ops"}},
		"handed over and back":   {holder: "swe", steps: []step{handOver("", "qa"), handOver("", "swe")}},
		"handed on by the turn":  {holder: "swe", steps: []step{handOver("turn-1", "qa")}},
		"by the seat's other":    {holder: "swe", steps: []step{handOver("turn-2", "qa")}, want: &worklet.TaskLeft{Holder: "qa"}},
		"handed on before":       {holder: "swe", steps: []step{handOver("", "qa")}, late: true},
		"never the seat's":       {holder: "qa", steps: []step{handOver("", "ops")}},
		"cancelled":              {holder: "swe", steps: []step{{patch: set(worklet.StatusCancelled), kind: worklet.ChangeStatus}}, want: &worklet.TaskLeft{Status: worklet.StatusCancelled}},
		"finished by the turn":   {holder: "swe", steps: []step{{turn: "turn-1", patch: set(worklet.StatusDone), kind: worklet.ChangeStatus}}},
		"finished before":        {holder: "swe", steps: []step{{patch: set(worklet.StatusDone), kind: worklet.ChangeStatus}}, late: true},
		"somebody's, finished":   {holder: "qa", steps: []step{{patch: set(worklet.StatusDone), kind: worklet.ChangeStatus}}, want: &worklet.TaskLeft{Status: worklet.StatusDone}},
		"removed":                {holder: "swe", steps: []step{{remove: true}}, want: &worklet.TaskLeft{Removed: true}},
		"removed by the turn":    {holder: "swe", steps: []step{{turn: "turn-1", remove: true}}},
		"removed before":         {holder: "swe", steps: []step{{remove: true}}, late: true},
		"handed on, then closed": {holder: "swe", steps: []step{handOver("", "qa"), {patch: set(worklet.StatusDone), kind: worklet.ChangeStatus}}, want: &worklet.TaskLeft{Status: worklet.StatusDone}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRoundTrip(t)
			task := newTask("t-1")
			task.Assignee = c.holder
			if _, err := r.writer.CreateTask(t.Context(), "op-file", task, nil); err != nil {
				t.Fatal(err)
			}
			r.drain()
			for i, s := range c.steps {
				w, op := *r.writer, "op-"+string(rune('a'+i))
				w.TurnID = s.turn
				var err error
				if s.remove {
					_, err = w.RemoveTask(t.Context(), op, "t-1", "ENG", false, nil)
				} else {
					_, err = w.UpdateTask(t.Context(), op, "t-1", "ENG", worklet.NoIfMatch, s.patch, s.kind, nil)
				}
				if err != nil {
					t.Fatal(err)
				}
				r.drain()
			}
			detail, err := r.reader.Task(t.Context(), "t-1", worklet.DetailWants{History: true},
				statelog.Freshness{Level: statelog.ReadStale})
			if err != nil {
				t.Fatal(err)
			}
			began := detail.History[len(detail.History)-1].At
			if c.late {
				began = detail.History[0].At.Add(time.Second)
			}
			got, left := worklet.LeftSeat(detail, "swe", "turn-1", began)
			if left != (c.want != nil) {
				t.Fatalf("the task left its seat: %v as %+v, want %+v", left, got, c.want)
			}
			if c.want == nil {
				return
			}
			want := *c.want
			want.Key, want.By = detail.Task.Key, r.writer.Actor
			if got != want {
				t.Errorf("the task left as %+v, want %+v", got, want)
			}
		})
	}
}

// A SUBTASK REMOVED WITH ITS PARENT TELLS WHO HOLDS IT, AND NOBODY ELSE. Their work on it
// is over, and the parent's notice names another task; its reporter and its watchers
// hear of the one removal from that. One nobody holds, or finished already, tells
// nobody.
//
// Mutations: remove the descendant without a notice, and its holder works on; announce
// it as the parent is announced, and one removal is told to a reporter once a subtask.
func TestASubtaskRemovedWithItsParentTellsItsHolder(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		holder string
		status worklet.Status
		told   []string
	}{
		"held":     {"swe", worklet.StatusInProgress, []string{"swe"}},
		"unheld":   {"", worklet.StatusTodo, nil},
		"finished": {"swe", worklet.StatusDone, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRoundTrip(t)
			filedTask(t, r, "root")
			under, kid := "root", newTask("kid")
			kid.Parent, kid.Assignee, kid.Reporter, kid.Watchers = &under, c.holder, "pm", []string{"cy"}
			kid.Status, kid.StatusGroup = c.status, c.status.Group()
			if _, err := r.writer.CreateTask(t.Context(), "op-kid", kid, nil); err != nil {
				t.Fatal(err)
			}
			r.drain()
			if _, err := r.writer.RemoveTask(t.Context(), "op-remove", "root", "ENG", true, nil); err != nil {
				t.Fatal(err)
			}
			r.drain()
			if oneTask(t, r, "kid").Removed == nil {
				t.Fatal("the subtask was not removed with its parent")
			}
			var told []string
			if n := r.lastWake(); n != nil {
				told = handles(worklet.Candidates(n))
			}
			if len(told) != len(c.told) || len(told) == 1 && told[0] != c.told[0] {
				t.Errorf("the removal of a subtask tells %v, want %v", told, c.told)
			}
		})
	}
}
