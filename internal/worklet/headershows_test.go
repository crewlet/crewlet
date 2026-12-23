package worklet_test

import (
	"slices"
	"strings"
	"testing"
	"time"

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

// A LATER TURN STANDS FOR A CHANGE ONLY WHERE ITS OWN PROMPT SHOWS IT. For each
// field a change can move, the wake says so exactly where the prompt of the next
// comment on the task holds the field's new value: such a wake may be dropped
// unread (ADR-0120), and any other would be lost.
//
// Mutation: add a field to the header's list and not to the header, or call a
// change shown because it carries no words, and this goes red.
func TestAChangeIsShownByAnyTurnOnlyWhereTheHeaderHoldsIt(t *testing.T) {
	t.Parallel()
	day := time.Date(2031, 5, 6, 0, 0, 0, 0, time.UTC)
	shown := 0
	for field, move := range map[string]func(*worklet.Task){
		"title": func(v *worklet.Task) { v.Title = "wire the second half" },
		"status": func(v *worklet.Task) {
			v.Status, v.StatusGroup = worklet.StatusInReview, worklet.StatusInReview.Group()
		},
		"assignee":      func(v *worklet.Task) { v.Assignee = "zoe-okafor" },
		"project":       func(v *worklet.Task) { v.Project = "OPS" },
		"priority":      func(v *worklet.Task) { v.Priority = worklet.PriorityUrgent },
		"type":          func(v *worklet.Task) { v.Type = "incident" },
		"tags":          func(v *worklet.Task) { v.Tags = []string{"billing"} },
		"due":           func(v *worklet.Task) { v.DueAt = &day },
		"start":         func(v *worklet.Task) { v.StartAt = &day },
		"collaborators": func(v *worklet.Task) { v.Collaborators = []string{"bo", "zoe-okafor"} },
		"routing_unit":  func(v *worklet.Task) { v.RoutingUnit = "platform" },
		"body":          func(v *worklet.Task) { v.Body = "the whole plan, rewritten" },
	} {
		before, after := besideCy(), besideCy()
		move(&after)
		delta, moved := worklet.TaskDeltas(before, after, nil)[field]
		if !moved {
			t.Fatalf("the move of %q records no delta of that name", field)
		}
		value := delta.To
		if value == "" {
			value = strings.Join(delta.Added, ", ")
		}
		later := toBo(t, worklet.Wake{Kind: worklet.ChangeComment, Before: after, After: after,
			Comment: &worklet.Comment{ID: "c-1", Body: "ping", Author: "ana", AuthorKind: worklet.AuthorHuman}}.Notify(nil))
		holds := strings.Contains(worklet.Prompt{}.Build(later, nil), value)
		if holds {
			shown++
		}
		if got := shownByAnyTurn(toBo(t, worklet.Wake{Kind: worklet.ChangeFields, Before: before,
			After: after}.Notify(nil))); got != holds {
			t.Errorf("a move of %q says any later turn is shown it: %v, and the next prompt holds %q: %v",
				field, got, value, holds)
		}
	}
	if shown != 4 {
		t.Errorf("the next prompt held %d of the moves, want the title, status, assignee and project", shown)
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
