package worklet_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/worklet"
)

const (
	// findsAnOwner is the lead's own block of a prompt, and staysOut the line for a
	// seat nobody waits on, which a seat woken to act must not read.
	findsAnOwner = "- **Delegate:** assign it to the right teammate"
	staysOut     = "stay silent unless"
)

// WHOEVER HELD A TASK LEFT WITH NOBODY IS WOKEN AS IF THEY HAD NEVER HELD IT. The
// notice that they lost it names them first, so it has to carry the turn that their
// other role on the task starts: its reporter's, a collaborator's, or the lead's, who
// is to find it an owner, whoever else on it has left the company since. And the turn
// is asked for what that role does, not told to stay out. Written through the writer;
// the notice rows, the parser and [worklet.Route] must agree.
//
// Mutation: never set [worklet.Snapshot.PrevAssigneeKeepsRoles], and the first three
// wake nobody or the wrong seat; set it for everybody, and older nodes wait at every
// such record; work it out without [worklet.Snapshot.ByOwner], and a lead is woken for
// work its collaborator keeps; let the notice cost the lead its place in the fallback's
// chain, and a lead whose reporter has left is not woken; write the lead's notice as the
// fallback's, and it is a copy of what nobody else was told.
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
		// woken is whom the change wakes; keeps whether the record leaves the
		// previous assignee its other roles, and told whether its notice row says it
		// was told without a turn, as the applier, which holds no roster, reads it.
		woken       []string
		keeps, told bool
		// says is what the previous assignee's prompt says, and never what it must not.
		says, never string
	}{
		{name: "its reporter held it", by: r.writer,
			task:  worklet.Task{ID: "t-reporter", Assignee: "dev", Reporter: "dev", Watchers: []string{"dev"}},
			woken: []string{"dev"}, keeps: true, says: "nobody holds it now. You filed it.", never: staysOut},
		{name: "a collaborator held it", by: r.writer,
			task:  worklet.Task{ID: "t-collaborator", Assignee: "dev", Reporter: "ana", Collaborators: []string{"dev"}},
			woken: []string{"dev"}, keeps: true, says: "You are still a collaborator on it."},
		{name: "the lead held it", by: r.writer,
			task:  worklet.Task{ID: "t-lead", Assignee: "pm", Reporter: "ana"},
			woken: []string{"pm"}, keeps: true, says: findsAnOwner, never: staysOut},
		{name: "the lead held it and its reporter has left the company", by: r.writer,
			task: worklet.Task{ID: "t-lead-gone", Assignee: "pm", Reporter: "gone"}, left: []string{"gone"},
			woken: []string{"pm"}, keeps: true, told: true, says: findsAnOwner, never: staysOut},
		{name: "the lead held it and its collaborator has left the company", by: r.writer,
			task: worklet.Task{ID: "t-lead-alone", Assignee: "pm", Reporter: "ana",
				Collaborators: []string{"gone"}}, left: []string{"gone"},
			woken: []string{"pm"}, keeps: true, told: true, says: findsAnOwner, never: staysOut},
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
			woken: []string{"pm"}, keeps: true},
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
		if got := rec.Notify.Snapshot.PrevAssigneeKeepsRoles; got != tc.keeps ||
			slices.Contains(rec.Needs, "Snapshot.PrevAssigneeKeepsRoles") != tc.keeps {
			t.Errorf("%s: recorded prev_assignee_keeps_roles=%v needing %q, want %v and the field named "+
				"with it, or an older node writes other notice rows", tc.name, got, rec.Needs, tc.keeps)
		}
		if got := r.toldWithoutWaking(rec, before.Assignee); got != tc.told {
			t.Errorf("%s: %s told without a turn is %v, want %v", tc.name, before.Assignee, got, tc.told)
		}
		if r.toldAsAFallback(rec, before.Assignee) {
			t.Errorf("%s: %s's notice is a fallback's copy, want it their own", tc.name, before.Assignee)
		}
		if tc.says != "" {
			prompt := r.wakePrompt(rec, staff, before.Assignee)
			if !strings.Contains(prompt, tc.says) || tc.never != "" && strings.Contains(prompt, tc.never) {
				t.Errorf("%s: %s is asked\n%s\nwant %q in it and never %q", tc.name, before.Assignee, prompt,
					tc.says, tc.never)
			}
		}
		for _, c := range worklet.Candidates(rec.Notify) {
			if c.Handle == before.Assignee && c.Reason != worklet.ReasonUnassigned {
				t.Errorf("%s: %s is told under %q, want %q whatever else they are on it",
					tc.name, c.Handle, c.Reason, worklet.ReasonUnassigned)
			}
		}
	}
}

// wakePrompt is the prompt the wake of rec gives handle, among a company of staff.
func (r *roundTrip) wakePrompt(rec worklet.MutationRecord, staff []string, handle string) string {
	r.t.Helper()
	parsed, err := worklet.NewParser(worklet.ParserOptions{}).Parse(r.t.Context(),
		delivery(r.t, rec), registry(r.t, staff...))
	if err != nil {
		r.t.Fatalf("parse %s: %v", rec.OpID, err)
	}
	for _, p := range parsed {
		if p.To.Handle == handle && !p.Held && !toldItWasTaken(p) {
			return worklet.Prompt{}.Build(p.Inbound, nil)
		}
	}
	r.t.Errorf("%s is not woken by %s", handle, rec.OpID)
	return ""
}
