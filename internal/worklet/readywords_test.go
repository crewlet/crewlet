package worklet_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// outsiderOne and outsiderTwo are two outsiders, each of an email thread of their own.
var (
	outsiderOne = types.OutsiderOf(uuid.MustParse("7d9f3b52-1111-4222-8333-444455556666"))
	outsiderTwo = types.OutsiderOf(uuid.MustParse("9a1c4e60-2222-4333-8444-555566667777"))
)

// withWordsOf is work for the seat whom, with an outsider's words in it.
func withWordsOf(whom string, outsider *types.WorkingFor) *types.WorkingFor {
	return types.WithWords(seatOf(whom), whom, outsider.Login)
}

// remark is a comment by author on item, as kind.
func (r *roundTrip) remark(w *worklet.Writer, op, id, author string, kind worklet.AuthorKind) {
	r.t.Helper()
	c := worklet.Comment{ID: "c-" + op, Task: id, Author: author, AuthorKind: kind, Body: "a remark", CreatedAt: r.at}
	r.move(w, op, id, worklet.TaskPatch{Comment: &c}, worklet.ChangeComment)
}

// AN ITEM SAYS WHOSE WORDS ARE ON IT (ADR-0109). ada, one of the company's people, filed it
// and gave it to swe, so swe's pickup of it works for ada. An agent at work for an outsider
// then writes on it: its title, its body, the reason it waits, a comment, anything but a mark.
// The pickup still works for ada, and says that an outsider's words are in it, whoever of the
// agents wrote them and whatever an agent, the engine or a token does with the item after, an
// assignment included. Once one of the company's people writes on it, it says so no more, but
// not for what she does to another item. What a turn writes that is no word says nothing, and
// neither does work of the company's own.
//
// Mutations, each red: carry nobody on a write that wakes nobody; let an agent's write clear
// the words; let a person's watching clear them, or one of the changes that come with another
// item's; count a hand-over in an outsider's turn as their words, or its reason as none; read
// off what a change says that it moved, and not off what was written, whether it put words.
func TestAPickupSaysWhoseWordsAreOnItsItem(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	r.at = wednesday
	r.applyWhileWriting()
	ada := r.writer.As("ada", worklet.AuthorHuman, worklet.Provenance{})
	swe := func(whom *types.WorkingFor) *worklet.Writer { return r.writing("swe", whom) }
	title, body, reason, nobody, me, pm := "send the figures", "the figures, as asked", "until the figures are out", "", "swe", "pm"
	soon, urgent := wednesday.Add(-time.Minute), worklet.PriorityUrgent
	words := map[string]worklet.TaskPatch{
		"title": {Title: &title}, "body": {Body: &body}, "wait": {StartAt: &soon, WaitReason: &reason},
	}
	want := map[string]*types.WorkingFor{}
	item := func(id string, whom *types.WorkingFor, writes ...func(id string)) {
		t.Helper()
		r.fileAs(ada, id, "swe")
		for _, write := range writes {
			write(id)
		}
		want[id] = whom
	}
	as := func(w *worklet.Writer, op string, patch worklet.TaskPatch, kind worklet.ChangeKind) func(string) {
		return func(id string) { t.Helper(); r.move(w, op+"-"+id, id, patch, kind) }
	}
	says := func(w *worklet.Writer, op, author string, kind worklet.AuthorKind) func(string) {
		return func(id string) { t.Helper(); r.remark(w, op+"-"+id, id, author, kind) }
	}
	outsiders := as(swe(outsiderOne), "op-title", words["title"], worklet.ChangeFields)

	for what, patch := range words {
		item("the-holders-"+what, withWordsOf("ada", outsiderOne),
			as(swe(outsiderOne), "op-own", patch, worklet.ChangeFields))
		item("anothers-"+what, withWordsOf("ada", outsiderOne),
			as(r.writing("pm", outsiderOne), "op-other", patch, worklet.ChangeFields))
		item("ours-"+what, seatOf("ada"), as(swe(seatOf("ada")), "op-ours", patch, worklet.ChangeFields))
	}
	item("a-comment", withWordsOf("ada", outsiderOne), says(swe(outsiderOne), "op-says", "swe", worklet.AuthorAgent))
	item("work-with-words", withWordsOf("ada", outsiderTwo),
		as(swe(withWordsOf("swe", outsiderTwo)), "op-with", words["title"], worklet.ChangeFields))
	item("the-newest-words", withWordsOf("ada", outsiderTwo), outsiders,
		as(swe(withWordsOf("ada", outsiderTwo)), "op-next", words["body"], worklet.ChangeFields))
	item("no-word", seatOf("ada"),
		as(swe(outsiderOne), "op-urgent", worklet.TaskPatch{Priority: &urgent}, worklet.ChangeFields))
	item("let-go-of", seatOf("ada"),
		as(swe(outsiderOne), "op-let-go", worklet.TaskPatch{Assignee: &nobody}, worklet.ChangeAssignee),
		as(ada, "op-back", worklet.TaskPatch{Assignee: &me}, worklet.ChangeAssignee))

	// WORDS ARE ANYTHING BUT A MARK, whatever moved with them, and whether or not the change says that they did: a
	// step's new name, what a check saw, a hand-over's reason, the note of a dependency.
	lists := []worklet.Checklist{{ID: "l", Name: "steps", Items: []worklet.ChecklistItem{{ID: "one", Name: "look"}}}}
	listed := as(ada, "op-listed", worklet.TaskPatch{Checklists: &lists}, worklet.ChangeChecklist)
	renamed := worklet.TaskPatch{Checklist: &worklet.ChecklistIntent{Op: worklet.ChecklistRenameItem, Item: "one", Name: "write to Tom"}}
	item("a-step-renamed", withWordsOf("ada", outsiderOne), listed,
		as(swe(outsiderOne), "op-step", renamed, worklet.ChangeChecklist))
	renamed.Priority = &urgent
	item("a-step-renamed-beside-a-mark", withWordsOf("ada", outsiderOne), listed,
		as(swe(outsiderOne), "op-step", renamed, worklet.ChangeFields))
	if _, err := r.writer.WriteFields(t.Context(), "op-fields", []worklet.FieldDef{{ID: "f-who", Slug: "customer", Name: "Customer",
		Type: worklet.FieldText}}); err != nil {
		t.Fatal(err)
	}
	r.drain()
	item("a-custom-field", withWordsOf("ada", outsiderOne), as(swe(outsiderOne), "op-custom", worklet.TaskPatch{
		Fields: &map[string]json.RawMessage{"customer": json.RawMessage(`"Tom, who waits"`)}}, worklet.ChangeFields))
	item("what-a-check-saw", withWordsOf("ada", outsiderOne), as(swe(outsiderOne), "op-saw", worklet.TaskPatch{Priority: &urgent,
		Verified: &worklet.Verification{Outcome: worklet.VerifiedPassed, Evidence: "Tom has it", By: "swe", At: r.at}}, worklet.ChangeFields))
	item("a-reason", withWordsOf("lin", outsiderOne), func(id string) {
		t.Helper()
		before := r.task(t, id).Task
		after := before
		after.Assignee = pm
		wake := worklet.Wake{Kind: worklet.ChangeAssignee, Before: before, After: after, Excerpt: "Tom waits for it"}
		if _, err := swe(outsiderOne).UpdateTask(t.Context(), "op-hand-"+id, id, "ENG", worklet.NoIfMatch,
			worklet.TaskPatch{Assignee: &pm}, worklet.ChangeAssignee, wake.Notify(nil)); err != nil {
			t.Fatal(err)
		}
		r.drain()
	}, as(r.writing("lin", nil), "op-lins", worklet.TaskPatch{Assignee: &me}, worklet.ChangeAssignee))
	r.fileAs(ada, "blocker", "")
	depends := func(w *worklet.Writer, op string, change worklet.DependencyChange) {
		t.Helper()
		change.Project = "ENG"
		if _, err := w.Depend(t.Context(), op, change, nil); err != nil {
			t.Fatal(err)
		}
		r.drain()
	}
	waits := func(w *worklet.Writer, op, note string) func(string) {
		return func(id string) {
			t.Helper()
			depends(w, op+"-"+id, worklet.DependencyChange{Task: id, WaitingOnAdd: []string{"blocker"}, Note: note})
			depends(ada, op+"-not-"+id, worklet.DependencyChange{Task: "blocker", BlockingRemove: []string{id}})
		}
	}
	item("a-dependencys-note", withWordsOf("ada", outsiderOne), waits(swe(outsiderOne), "op-note", "Tom says so"))
	estimate, points, due := 30, 3.0, wednesday.Add(48*time.Hour)
	item("marks", seatOf("ada"), as(swe(outsiderOne), "op-marks", worklet.TaskPatch{Priority: &urgent, EstimateMinutes: &estimate,
		Points: &points, DueAt: &due, Collaborators: &[]string{"pm"}}, worklet.ChangeFields))
	item("waited-for", seatOf("ada"), func(id string) {
		depends(swe(outsiderOne), "op-after-"+id, worklet.DependencyChange{Task: "blocker", WaitingOnAdd: []string{id}, Note: "Tom says so"})
	})

	// NOR HAS SHE WHO DID SOMETHING TO ANOTHER ITEM, which changed this one's place among them: what waits for it
	// and what it waits for, its parent, its project, and the trash that it was in.
	under := func(parent string) func(string) {
		return func(id string) {
			t.Helper()
			r.fileAs(ada, parent, "")
			as(ada, "op-under", worklet.TaskPatch{Parent: &parent}, worklet.ChangeReparented)(id)
		}
	}
	does := func(what string, _ worklet.WriteResult, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		r.drain()
	}
	item("made-to-be-waited-for", withWordsOf("ada", outsiderOne), outsiders, func(id string) {
		r.fileAs(ada, "waiting", "")
		depends(ada, "op-waits", worklet.DependencyChange{Task: "waiting", WaitingOnAdd: []string{id}})
	})
	item("made-to-wait-and-not", withWordsOf("ada", outsiderOne), outsiders, func(id string) {
		depends(ada, "op-blocks", worklet.DependencyChange{Task: "blocker", BlockingAdd: []string{id}})
		depends(ada, "op-blocks-not", worklet.DependencyChange{Task: "blocker", BlockingRemove: []string{id}})
	})
	item("in-the-trash-and-back", withWordsOf("ada", outsiderOne), under("trashed"), outsiders, func(string) {
		result, err := ada.RemoveTask(t.Context(), "op-trash", "trashed", "ENG", true, nil)
		does("remove the parent", result, err)
		result, err = ada.RestoreTask(t.Context(), "op-restore", "trashed", "ENG", false, nil)
		does("restore the parent", result, err)
	})
	item("its-parent-merged", withWordsOf("ada", outsiderOne), under("duplicate"), outsiders, func(string) {
		r.fileAs(ada, "into", "")
		result, err := ada.MergeDuplicates(t.Context(), "op-merge", "duplicate", "into", true, nil)
		does("merge the parent", result, err)
	})
	item("its-parent-moved", withWordsOf("ada", outsiderOne), under("moving"), outsiders, func(string) {
		seedProject(t, r, worklet.Project{Key: "OPS", Name: "Operations"})
		result, err := ada.MoveTaskToProject(t.Context(), statelog.NewOpID(wednesday, "move"), "moving", "OPS", nil)
		does("move the parent", result, err)
	})

	// NOBODY OF THE COMPANY HAS SEEN THEM: an agent's word, its assignment in a turn of its
	// own, the engine's word, a token's, and a person who only follows the item.
	item("an-agent-after", withWordsOf("ada", outsiderOne), outsiders,
		as(swe(seatOf("ada")), "op-mine", words["body"], worklet.ChangeFields))
	item("an-agent-assigned", withWordsOf("pm", outsiderOne), outsiders,
		as(swe(nil), "op-unassign", worklet.TaskPatch{Assignee: &nobody}, worklet.ChangeAssignee),
		as(r.writing("pm", nil), "op-assign", worklet.TaskPatch{Assignee: &me}, worklet.ChangeAssignee))
	item("the-engine-after", withWordsOf("ada", outsiderOne), outsiders,
		as(r.writer.As("node-a", worklet.AuthorSystem, worklet.Provenance{}), "op-engine", words["wait"],
			worklet.ChangeFields))
	item("a-token-after", withWordsOf("ada", outsiderOne), outsiders,
		says(r.writer.As("token:ci", worklet.AuthorOperator, worklet.Provenance{OperatorID: "token:ci"}),
			"op-token", "token:ci", worklet.AuthorOperator))
	item("a-person-follows", withWordsOf("ada", outsiderOne), outsiders,
		as(ada, "op-watch", worklet.TaskPatch{Watchers: &[]string{"ada"}}, worklet.ChangeWatchers))

	// ONE OF THE COMPANY'S PEOPLE HAS.
	item("a-persons-comment", seatOf("ada"), outsiders, says(ada, "op-ada", "ada", worklet.AuthorHuman))
	item("a-persons-edit", seatOf("ada"), outsiders,
		as(ada, "op-edit", worklet.TaskPatch{Priority: &urgent}, worklet.ChangeFields))
	item("words-after-a-person", withWordsOf("ada", outsiderTwo), outsiders,
		says(ada, "op-ada", "ada", worklet.AuthorHuman), says(swe(outsiderTwo), "op-again", "swe", worklet.AuthorAgent))

	got := map[string]*types.WorkingFor{}
	for page, more := 0, true; more; page++ {
		ready, err := r.reader.ReadyWork(t.Context(), worklet.ReadyWorkQuery{Handle: "swe",
			Level: statelog.ReadStale, Page: page}, wednesday)
		if err != nil {
			t.Fatalf("page %d of swe's ready work: %v", page, err)
		}
		for _, item := range ready.Items {
			got[item.ID] = item.For
		}
		more = ready.More
	}
	for id, whom := range want {
		if on, ready := got[id]; !ready || !reflect.DeepEqual(on, whom) {
			t.Errorf("%s: the pickup (ready %v) works for %+v, want %+v", id, ready, on, whom)
		}
	}
}

// AN ITEM THAT WAS FILED WITH AN OUTSIDER'S WORDS KEEPS THEM THROUGH EVERY HAND (ADR-0109). swe
// files one at work for an outsider: it is the outsider's, as whom it was filed for. Once lin,
// an agent and its lead, gives it out in a turn of her own it is hers, and still says whose
// words are on it. And an agent's own work with such words is its own: its pickup is neither
// somebody else's work nor the outsider's.
//
// Mutations, each red: read the words of the assignment's row alone; read an agent's own
// carrier as another's work, and its item, given by ada, is no longer hers.
func TestAnItemFiledWithAnOutsidersWordsKeepsThemThroughEveryHand(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	r.at = wednesday
	ada, me, nobody := r.writer.As("ada", worklet.AuthorHuman, worklet.Provenance{}), "swe", ""
	take, letGo := worklet.TaskPatch{Assignee: &me}, worklet.TaskPatch{Assignee: &nobody}
	own := r.writing("swe", withWordsOf("swe", outsiderOne))

	r.fileAs(r.writing("swe", outsiderOne), "as-filed", "swe")
	r.fileAs(r.writing("swe", outsiderOne), "given-out-by-an-agent", "")
	r.move(r.writing("lin", nil), "op-lin", "given-out-by-an-agent", take, worklet.ChangeAssignee)
	r.fileAs(own, "its-own", "swe")
	r.fileAs(ada, "taken-with-words", "swe")
	r.move(own, "op-let-go", "taken-with-words", letGo, worklet.ChangeAssignee)
	r.move(own, "op-take", "taken-with-words", take, worklet.ChangeAssignee)

	want := map[string]*types.WorkingFor{
		"as-filed": outsiderOne, "given-out-by-an-agent": withWordsOf("lin", outsiderOne),
		"its-own": withWordsOf("swe", outsiderOne), "taken-with-words": seatOf("ada"),
	}
	if got := r.readyFor("swe"); !reflect.DeepEqual(got, want) {
		t.Errorf("swe's pickups work for %+v, want %+v", got, want)
	}
}

// WHOSE WORDS A WAIT HAS STAYS WITH IT, whoever writes on the item after (ADR-0109): ada
// comments on the item, so the pickup is her work with nobody's words but its people's, and
// the reason that swe set in an outsider's turn is still no word of anybody of the company's.
// One that swe sets in ada's own turn is.
//
// Mutation: read it off the item's own words, and ada's comment makes the reason the
// company's.
func TestAWaitSetWithAnOutsidersWordsSaysSoForGood(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	r.at = wednesday
	ada := r.writer.As("ada", worklet.AuthorHuman, worklet.Provenance{})
	started, soon, reason := worklet.StatusInProgress, wednesday.Add(-time.Minute), "until the figures are out"
	for id, whom := range map[string]*types.WorkingFor{"theirs": outsiderOne, "ours": seatOf("ada")} {
		r.fileAs(ada, id, "swe")
		r.move(r.writing("swe", whom), "op-wait-"+id, id,
			worklet.TaskPatch{Status: &started, StartAt: &soon, WaitReason: &reason}, worklet.ChangeStatus)
		r.remark(ada, "op-ada-"+id, id, "ada", worklet.AuthorHuman)
	}
	seen := 0
	for _, item := range r.readyAt("swe", wednesday) {
		seen++
		if item.Why != types.PickupDue || item.WaitReason != reason || !reflect.DeepEqual(item.For, seatOf("ada")) {
			t.Errorf("%s is ready as %s for %+v with the reason %q, want due, for ada, with its reason", item.ID,
				item.Why, item.For, item.WaitReason)
		}
		if item.WaitFromOutside != (item.ID == "theirs") {
			t.Errorf("%s says that its wait is from outside: %v", item.ID, item.WaitFromOutside)
		}
	}
	if seen != 2 {
		t.Errorf("%d items are ready, want both", seen)
	}
}

// WHAT A WATCH SET IN AN OUTSIDER'S TURN WAKES HAS THEIR WORDS (ADR-0109, ADR-0162): the watch
// writes no change to the item, and the engine, which ends its wait, writes for nobody. What
// the watch looks at was chosen at the outsider's work all the same. One set in ada's turn, or
// in swe's own, wakes ada's work and says nothing of anybody.
//
// Mutations, each red: keep nobody on the watch's row; wake with the engine's own write.
func TestAWatchHandsOnWhoseWordsItWasSetWith(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	r.at = wednesday
	ada, started := r.writer.As("ada", worklet.AuthorHuman, worklet.Provenance{}), worklet.StatusInProgress
	want := map[string]*types.WorkingFor{"an-outsiders": withWordsOf("ada", outsiderOne),
		"with-words": withWordsOf("ada", outsiderTwo), "adas": seatOf("ada"), "its-own": seatOf("ada")}
	for id, whom := range map[string]*types.WorkingFor{"an-outsiders": outsiderOne,
		"with-words": withWordsOf("swe", outsiderTwo), "adas": seatOf("ada"), "its-own": nil} {
		r.fileAs(ada, id, "swe")
		r.move(ada, "op-start-"+id, id, worklet.TaskPatch{Status: &started}, worklet.ChangeStatus)
		def := watchDefinition(id)
		def.Watch, def.Seat = "w-"+id, "swe"
		if _, err := r.writing("swe", whom).RecordWatch(t.Context(), "op-watch-"+id, def); err != nil {
			t.Fatalf("watch %s: %v", id, err)
		}
		r.drain()
	}
	running, err := r.reader.ActiveWatches(t.Context(), "", 10, statelog.Freshness{Level: statelog.ReadStale})
	if err != nil || len(running) != len(want) {
		t.Fatalf("%d watches run (%v), want %d", len(running), err, len(want))
	}
	engine := r.writer.As("node-a", worklet.AuthorSystem, worklet.Provenance{})
	for _, watch := range running {
		if _, err := engine.WakeFromWatch(t.Context(), "op-wake-"+watch.ID, r.task(t, watch.Task).Task, watch,
			"Watch: it passed", wednesday.Add(-time.Minute)); err != nil {
			t.Fatalf("wake %s: %v", watch.Task, err)
		}
		r.drain()
	}
	got := map[string]*types.WorkingFor{}
	for _, item := range r.readyAt("swe", wednesday) {
		got[item.ID] = item.For
		if _, came := item.For.OutsidersWords(); item.WaitFromOutside != came || item.WaitReason != "Watch: it passed" {
			t.Errorf("%s is handed the reason %q, from outside %v, want what the watch saw, from outside %v", item.ID,
				item.WaitReason, item.WaitFromOutside, came)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("what the watches woke works for %+v, want %+v", got, want)
	}
}

// ONLY WHAT IS WRITTEN WITH AN OUTSIDER'S WORDS CARRIES SOMEBODY WHERE IT WAKES NOBODY: every
// other write of that kind stays as it was, so a node that does not read the field keeps none
// of them back (ADR-0109).
//
// Mutation: carry whom every agent's write is for, and ada's names her.
func TestAWriteThatWakesNobodyCarriesOnlyAnOutsidersWords(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	r.at = wednesday
	r.fileAs(r.writer.As("ada", worklet.AuthorHuman, worklet.Provenance{}), "item", "swe")
	for name, c := range map[string]struct{ whom, wants *types.WorkingFor }{
		"outsiders": {outsiderOne, outsiderOne},
		"own":       {withWordsOf("swe", outsiderOne), withWordsOf("swe", outsiderOne)},
		"adas":      {seatOf("ada"), nil},
		"nobodys":   {nil, nil},
	} {
		title := "the title for " + name
		r.move(r.writing("swe", c.whom), "op-"+name, "item", worklet.TaskPatch{Title: &title}, worklet.ChangeFields)
		record, err := worklet.Decode(r.lastRecord(t))
		if err != nil || !reflect.DeepEqual(record.WorkingFor, c.wants) {
			t.Errorf("a title written in work %s is recorded for %+v (%v), want %+v", name, record.WorkingFor, err, c.wants)
		}
	}
}

// A NOTICE SAYS WHOSE WORDS THE TITLE IN IT IS (ADR-0109), whoever makes the change that it tells of: an
// agent's at work that came with an outsider's words, until somebody gives the item another. So whoever hears
// of ada's remark on it, or of her handing it over, takes the title for something they read, and what she did
// for her order.
//
// Mutations, each red: say it of who makes this change; let any later write of a person's clear it; or leave
// it out of the notice.
func TestANoticeSaysWhoseWordsTheTitleInItIs(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	r.at = wednesday
	// says is what the newest record's notice says of its title, to each agent that hears it.
	says := func(what string, want bool) {
		t.Helper()
		r.drain()
		record, err := worklet.Decode(r.lastRecord(t))
		if err != nil {
			t.Fatalf("decode %s: %v", what, err)
		}
		routed, err := worklet.NewParser(worklet.ParserOptions{}).Parse(t.Context(), delivery(t, record), registry(t, "swe", "cto", "ada"))
		// A HELD ONE IS HANDED NO NOTICE ([notify.Routed.Held]), so it hears no title.
		routed = slices.DeleteFunc(routed, func(to notify.Routed) bool { return to.Held })
		if err != nil || len(routed) == 0 {
			t.Fatalf("%s reaches %d (%v), want the item's holder", what, len(routed), err)
		}
		for _, to := range routed {
			if to.SubjectFromOutside != want {
				t.Errorf("%s: %s hears that the title %q came with an outsider's words: %v, want %v", what, to.To.Handle, to.Subject,
					to.SubjectFromOutside, want)
			}
		}
	}
	// file and write change an item and wake whom that concerns, as the tools do.
	file := func(w *worklet.Writer, id string) {
		t.Helper()
		task := newTask(id)
		task.Key, task.Assignee = "ENG-"+id, "swe"
		wake := worklet.Wake{Kind: worklet.ChangeCreated, After: task}.Notify(nil)
		if _, err := w.CreateTask(t.Context(), "op-file-"+id, task, wake); err != nil {
			t.Fatalf("file %s: %v", id, err)
		}
	}
	write := func(w *worklet.Writer, op, id string, kind worklet.ChangeKind, patch worklet.TaskPatch) {
		t.Helper()
		before := r.task(t, id).Task
		wake := worklet.Wake{Kind: kind, Before: before, After: before}
		if patch.Title != nil {
			wake.After.Title = *patch.Title
		}
		if patch.Assignee != nil {
			wake.After.Assignee = *patch.Assignee
		}
		if wake.Comment = patch.Comment; wake.Comment != nil && wake.Comment.AuthorKind == worklet.AuthorAgent {
			asks := true
			wake.Asks, wake.Mentions, wake.MentionedAgents = &asks, []string{"cto"}, []string{"cto"}
		}
		if _, err := w.UpdateTask(t.Context(), op, id, "ENG", worklet.NoIfMatch, patch, kind, wake.Notify(nil)); err != nil {
			t.Fatalf("%s on %s: %v", op, id, err)
		}
	}
	titled := func(w *worklet.Writer, op, title string) {
		t.Helper()
		write(w, op, "i-1", worklet.ChangeFields, worklet.TaskPatch{Title: &title})
	}
	remarks := func(w *worklet.Writer, op, id, author string, kind worklet.AuthorKind) {
		t.Helper()
		write(w, op, id, worklet.ChangeComment, worklet.TaskPatch{Comment: &worklet.Comment{ID: "c-" + op, Task: id, Author: author,
			AuthorKind: kind, Body: "a remark", CreatedAt: r.at}})
	}
	ada := r.writer.As("ada", worklet.AuthorHuman, worklet.Provenance{})
	cto := "cto"
	file(ada, "i-1")
	says("ada's own item", false)
	titled(r.writing("cto", outsiderOne), "op-theirs", "send Tom the figures")
	says("cto's title at work for an outsider", true)
	remarks(ada, "op-remark", "i-1", "ada", worklet.AuthorHuman)
	says("ada's remark on it", true)
	write(ada, "op-hand", "i-1", worklet.ChangeAssignee, worklet.TaskPatch{Assignee: &cto})
	says("ada's handing it over", true)
	titled(ada, "op-hers", "the figures")
	says("ada's title", false)
	titled(r.writing("swe", seatOf("ada")), "op-ours", "the figures of may")
	says("swe's title at work for ada", false)
	remarks(r.writing("swe", outsiderTwo), "op-says", "i-1", "swe", worklet.AuthorAgent)
	says("swe's remark at work for an outsider", false)

	file(r.writing("cto", withWordsOf("cto", outsiderTwo)), "i-2")
	says("an item that cto files at work with an outsider's words", true)
	remarks(ada, "op-other", "i-2", "ada", worklet.AuthorHuman)
	says("ada's remark on that", true)
}
