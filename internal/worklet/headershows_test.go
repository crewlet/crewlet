package worklet_test

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/worklet"
)

// toBo is bo's copy of what n's record tells the seats it concerns.
func toBo(t *testing.T, n *worklet.Notify) notify.Inbound {
	t.Helper()
	routed, err := worklet.NewParser(worklet.ParserOptions{}).Parse(t.Context(),
		delivery(t, parseRecord(n)), registry(t, "ana", "bo", "cy", "di"))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	for _, r := range routed {
		if r.To.Handle == "bo" && !r.Held {
			return r.Inbound
		}
	}
	t.Fatalf("bo hears nothing of a %q change", n.Kind)
	return notify.Inbound{}
}

// shownByAnyTurn is what the wake made of in says of itself.
func shownByAnyTurn(in notify.Inbound) bool {
	return worklet.ShownByAnyTurn(&types.ExternalNotification{NotificationSource: in.Source, Metadata: in.Metadata})
}

// besideCy is a task cy holds and bo works on beside them.
func besideCy() worklet.Task {
	return worklet.Task{ID: "t-1", Key: "ENG-1", Project: "ENG", Title: "wire it", Status: worklet.StatusTodo,
		StatusGroup: worklet.StatusTodo.Group(), Assignee: "cy", Collaborators: []string{"bo"}}
}

// severity is a project's catalogue with the one custom field the moves below set.
var severity = map[string]worklet.FieldDef{"f-sev": {ID: "f-sev", Slug: "severity", Type: worklet.FieldText}}

// fieldMoves moves one field of a task each, by the name its delta takes: every
// one [worklet.TaskDeltas] writes ([deltaFields]).
func fieldMoves() map[string]func(*worklet.Task) {
	_, to := twoDifferentTasks()
	moves := map[string]func(*worklet.Task){
		"title": func(v *worklet.Task) { v.Title = to.Title },
		"status": func(v *worklet.Task) {
			v.Status, v.StatusGroup = worklet.StatusInReview, worklet.StatusInReview.Group()
		},
		"assignee":      func(v *worklet.Task) { v.Assignee = "di" },
		"project":       func(v *worklet.Task) { v.Project = to.Project },
		"priority":      func(v *worklet.Task) { v.Priority = to.Priority },
		"type":          func(v *worklet.Task) { v.Type = to.Type },
		"tags":          func(v *worklet.Task) { v.Tags = to.Tags },
		"due":           func(v *worklet.Task) { v.DueAt = to.DueAt },
		"due_all_day":   func(v *worklet.Task) { v.DueAllDay = true },
		"start":         func(v *worklet.Task) { v.StartAt = to.StartAt },
		"wait_reason":   func(v *worklet.Task) { v.WaitReason = "the vendor's answer" },
		"estimate":      func(v *worklet.Task) { v.EstimateMinutes = to.EstimateMinutes },
		"points":        func(v *worklet.Task) { v.Points = to.Points },
		"blocking":      func(v *worklet.Task) { v.Dependents = to.Dependents },
		"reporter":      func(v *worklet.Task) { v.Reporter = "di" },
		"watchers":      func(v *worklet.Task) { v.Watchers = []string{"di"} },
		"muted":         func(v *worklet.Task) { v.Muted = []string{"di"} },
		"collaborators": func(v *worklet.Task) { v.Collaborators = []string{"bo", "di"} },
		"parent":        func(v *worklet.Task) { v.Parent = to.Parent },
		"routing_unit":  func(v *worklet.Task) { v.RoutingUnit = to.RoutingUnit },
		"archived":      func(v *worklet.Task) { v.Archived = true },
		"removed_with":  func(v *worklet.Task) { v.Removed = to.Removed },
		"checklists":    func(v *worklet.Task) { v.Checklists = to.Checklists },
		"body":          func(v *worklet.Task) { v.Body = to.Body },
		"fields":        func(v *worklet.Task) { v.Fields = to.Fields },
	}
	for _, kind := range worklet.RelationKinds {
		moves[string(kind)] = func(v *worklet.Task) {
			v.Relations = []worklet.Relation{{Kind: kind, Other: "t-9"}}
		}
	}
	return moves
}

// A LATER TURN STANDS FOR A CHANGE ONLY WHERE ITS OWN PROMPT SHOWS IT. For EVERY
// field a change can move, the wake says so exactly where moving it changes the
// prompt of the next comment on the task: such a wake may be dropped unread
// (ADR-0120), and any other would be lost. A field added later has no move here
// until somebody gives it one.
//
// Mutation: add a field to the header's list and not to the header, or call a
// change shown because it carries no words, and this goes red.
func TestAChangeIsShownByAnyTurnOnlyWhereTheHeaderHoldsIt(t *testing.T) {
	t.Parallel()
	moves := fieldMoves()
	names := make([]string, 0, len(moves))
	for name := range moves {
		names = append(names, name)
	}
	slices.Sort(names)
	if every := deltaFields(t); !slices.Equal(names, every) {
		t.Fatalf("the moves cover %v and a change can move %v", names, every)
	}
	next := func(task worklet.Task) string {
		return worklet.Prompt{}.Build(toBo(t, worklet.Wake{Kind: worklet.ChangeComment, Before: task, After: task,
			Comment: &worklet.Comment{ID: "c-1", Body: "ping", Author: "ana", AuthorKind: worklet.AuthorHuman},
		}.Notify(nil)), nil)
	}
	var shown []string
	for _, field := range names {
		before, after := besideCy(), besideCy()
		moves[field](&after)
		n := worklet.Wake{Kind: worklet.ChangeFields, Before: before, After: after}.Notify(nil)
		// As the write states it, the project's own fields named ([Notify.Fields]).
		n.Fields = worklet.TaskDeltas(before, after, severity)
		// Named, since a change to who watches the task tells its owners nothing.
		n.Mentions = []string{"bo"}
		if _, moved := n.Fields[field]; !moved || len(n.Fields) != 1 {
			t.Fatalf("the move of %q records %v, want that field alone", field, n.Fields)
		}
		holds := next(after) != next(before)
		if holds {
			shown = append(shown, field)
		}
		if got := shownByAnyTurn(toBo(t, n)); got != holds {
			t.Errorf("a move of %q says any later turn is shown it: %v, and it changes the next prompt: %v",
				field, got, holds)
		}
	}
	if want := []string{"assignee", "project", "status", "title"}; !slices.Equal(shown, want) {
		t.Errorf("the next prompt shows a move of %v, want %v", shown, want)
	}
}

// AND ONLY UNDER A KIND THAT SAYS NO MORE THAN ITS FIELDS. A status move filed as
// anything else says something its fields do not (a comment, a removal, a merged
// change), and so does one with words beside it, a checklist item touched, or a
// field the card had no room for. EVERY KIND IS ASKED: one added later is not
// shown until it is named.
//
// Mutation: ask the fields alone, and every other kind goes red.
func TestAKindThatSaysMoreThanItsFieldsIsShownByNoLaterTurn(t *testing.T) {
	t.Parallel()
	after := besideCy()
	after.Status, after.StatusGroup = worklet.StatusInReview, worklet.StatusInReview.Group()
	moved := func() *worklet.Notify {
		return worklet.Wake{Kind: worklet.ChangeStatus, Before: besideCy(), After: after}.Notify(nil)
	}
	plain := []worklet.ChangeKind{worklet.ChangeFields, worklet.ChangeStatus, worklet.ChangeAssignee, worklet.ChangeMoved}
	for _, kind := range worklet.ChangeKinds {
		n := moved()
		n.Kind = kind
		n.Mentions = []string{"bo"}
		if got, want := shownByAnyTurn(toBo(t, n)), slices.Contains(plain, kind); got != want {
			t.Errorf("a status move filed as %q is shown by any later turn: %v, want %v", kind, got, want)
		}
	}
	for what, more := range map[string]func(*worklet.Notify){
		"words beside it":                func(n *worklet.Notify) { n.Excerpt = "waiting on legal" },
		"a comment":                      func(n *worklet.Notify) { n.CommentID = "c-1" },
		"a field the card left off":      func(n *worklet.Notify) { n.FieldsOmitted = 1 },
		"a checklist item touched":       func(n *worklet.Notify) { n.Snapshot.ChecklistAssignees = []string{"bo"} },
		"no field that moved":            func(n *worklet.Notify) { n.Fields = nil },
		"a field this header never held": func(n *worklet.Notify) { n.Fields["added_later"] = worklet.Delta{To: "x"} },
	} {
		n := moved()
		more(n)
		if shownByAnyTurn(toBo(t, n)) {
			t.Errorf("a status move with %s is shown by any later turn", what)
		}
	}
	if shownByAnyTurn(notify.Inbound{Source: "gitlet", Metadata: map[string]string{worklet.MetaHeaderShows: "true"}}) {
		t.Error("another source's wake is taken for a task's")
	}
}
