package worklet_test

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/worklet"
)

// WHOEVER HELD A TASK LEFT WITH NOBODY IS WOKEN AS IF THEY HAD NEVER HELD IT. The
// notice that they lost it names them first, so it has to carry the turn that their
// other role on the task starts: its reporter's, a collaborator's, or the lead's, who
// is to find it an owner. Written through the writer; the notice rows, the parser and
// [worklet.Route] must agree.
//
// Mutation: never set [worklet.Snapshot.PrevAssigneeWoken], and the first three wake
// nobody or the wrong seat; set it for everybody, and the seats that are only told are
// woken and the lead is not; compute it without [worklet.Snapshot.ByOwner], and a lead
// is woken for work its collaborator keeps.
func TestWhoeverHeldATaskLeftWithNobodyIsWokenForWhatElseTheyAre(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	leads := projectLeads{"ENG": "pm"}
	r.ledBy(leads)
	r.applyWhileWriting()
	staff := []string{"pm", "dev", "ana", "bo"}
	dev := r.writer.As("dev", worklet.AuthorAgent,
		worklet.Provenance{WrittenFor: types.ForTurn(&types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ana"})})

	for _, tc := range []struct {
		name string
		by   *worklet.Writer
		task worklet.Task
		left []string
		// woken is whom the change wakes; holder whether the previous assignee is
		// recorded as one of them, and told whether it is told without a turn.
		woken        []string
		holder, told bool
	}{
		{name: "its reporter held it", by: r.writer,
			task:  worklet.Task{ID: "t-reporter", Assignee: "dev", Reporter: "dev", Watchers: []string{"dev"}},
			woken: []string{"dev"}, holder: true},
		{name: "a collaborator held it", by: r.writer,
			task:  worklet.Task{ID: "t-collaborator", Assignee: "dev", Reporter: "ana", Collaborators: []string{"dev"}},
			woken: []string{"dev"}, holder: true},
		{name: "the lead held it", by: r.writer,
			task:  worklet.Task{ID: "t-lead", Assignee: "pm", Reporter: "ana"},
			woken: []string{"pm"}, holder: true},
		{name: "a seat that is nothing else on it held it", by: r.writer,
			task:  worklet.Task{ID: "t-nothing", Assignee: "dev", Reporter: "ana"},
			woken: []string{"pm"}, told: true},
		{name: "a seat that only watches it held it", by: r.writer,
			task:  worklet.Task{ID: "t-watcher", Assignee: "dev", Reporter: "ana", Watchers: []string{"dev"}},
			woken: []string{"pm"}, told: true},
		{name: "its reporter held it and let it go", by: dev,
			task:  worklet.Task{ID: "t-own", Assignee: "dev", Reporter: "dev"},
			woken: []string{"pm"}},
		{name: "a collaborator took it from the lead and keeps it", by: dev,
			task: worklet.Task{ID: "t-kept", Assignee: "pm", Reporter: "dev", Collaborators: []string{"dev"}},
			told: true},
		{name: "its reporter held it and has left the company", by: r.writer,
			task: worklet.Task{ID: "t-gone", Assignee: "gone", Reporter: "gone"}, left: []string{"gone"},
			woken: []string{"pm"}, holder: true},
	} {
		before := newTask(tc.task.ID)
		before.Key, before.Assignee, before.Reporter = "", tc.task.Assignee, tc.task.Reporter
		before.Watchers, before.Collaborators = tc.task.Watchers, tc.task.Collaborators
		if _, err := r.writer.CreateTask(t.Context(), "op-"+before.ID, before,
			worklet.Wake{Kind: worklet.ChangeCreated, After: before}.Notify(leads)); err != nil {
			t.Fatalf("%s: file it: %v", tc.name, err)
		}
		r.drain()
		before = r.task(t, before.ID).Task
		after := before
		after.Assignee = ""
		from := r.end()
		if _, err := tc.by.UpdateTask(t.Context(), "op-left-"+before.ID, before.ID, before.Project,
			worklet.NoIfMatch, worklet.TaskPatch{Assignee: new(string)}, worklet.ChangeAssignee,
			worklet.Wake{Kind: worklet.ChangeAssignee, Before: before, After: after}.Notify(leads)); err != nil {
			t.Fatalf("%s: leave it with nobody: %v", tc.name, err)
		}
		r.drain()
		rec := r.noticed(from)

		r.hears(tc.name, rec, staff, tc.left, tc.woken...)
		if got := rec.Notify.Snapshot.PrevAssigneeWoken; got != tc.holder ||
			slices.Contains(rec.Needs, "Snapshot.PrevAssigneeWoken") != tc.holder {
			t.Errorf("%s: recorded prev_assignee_woken=%v needing %q, want %v and the field named "+
				"with it, or an older node writes other notice rows", tc.name, got, rec.Needs, tc.holder)
		}
		if got := r.toldWithoutWaking(rec, before.Assignee); got != tc.told {
			t.Errorf("%s: %s told without a turn is %v, want %v", tc.name, before.Assignee, got, tc.told)
		}
		for _, c := range worklet.Candidates(rec.Notify) {
			if c.Handle == before.Assignee && c.Reason != worklet.ReasonUnassigned {
				t.Errorf("%s: %s is told under %q, want %q whatever else they are on it",
					tc.name, c.Handle, c.Reason, worklet.ReasonUnassigned)
			}
		}
	}
}
