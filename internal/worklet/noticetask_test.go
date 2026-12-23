package worklet_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/worklet"
)

// A NOTICE SAYS WHAT HAPPENED, AND ITS TASK WHERE IT STANDS NOW: four tasks are
// handed to bob, then one is renamed, one finished, one handed to cy and one put
// in the trash. Every notice still says he was given the task; its task says
// which of them still asks anything of him. Two notices of one task both carry
// it.
//
// Mutation: read the title off the change the notice was written for and the
// renamed task answers its old one; leave the task out of the page's read and
// none is there.
func TestANoticeSaysItsTaskAsItStands(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	keys := map[string]string{"t-named": "ENG-1", "t-done": "ENG-2", "t-cy": "ENG-3", "t-gone": "ENG-4"}
	for _, id := range []string{"t-named", "t-done", "t-cy", "t-gone"} {
		routeTo(t, r, id, keys[id], "bob")
	}
	title, cy := "Fix the login page", "cy"
	for op, change := range map[string]struct {
		id    string
		patch worklet.TaskPatch
		kind  worklet.ChangeKind
	}{
		"op-rename": {"t-named", worklet.TaskPatch{Title: &title}, worklet.ChangeFields},
		"op-hand":   {"t-cy", worklet.TaskPatch{Assignee: &cy}, worklet.ChangeAssignee},
	} {
		if _, err := r.writer.UpdateTask(t.Context(), op, change.id, "ENG", worklet.NoIfMatch,
			change.patch, change.kind, nil); err != nil {
			t.Fatalf("%s: %v", op, err)
		}
		r.drain()
	}
	moveTask(t, r, "t-done", worklet.StatusDone)
	if _, err := r.writer.RemoveTask(t.Context(), "op-remove", "t-gone", "ENG", false, nil); err != nil {
		t.Fatalf("remove t-gone: %v", err)
	}
	r.drain()
	comment := worklet.Comment{ID: "c-1", Author: "ana", AuthorKind: worklet.AuthorHuman,
		Body: "@bob have a look", Mentions: []string{"bob"}, CreatedAt: wednesday, UpdatedAt: wednesday}
	if _, err := r.writer.UpdateTask(t.Context(), "op-comment", "t-named", "ENG", worklet.NoIfMatch,
		worklet.TaskPatch{Comment: &comment}, worklet.ChangeComment, &worklet.Notify{
			Kind: worklet.ChangeComment, Mentions: []string{"bob"},
			Snapshot: worklet.Snapshot{Key: "ENG-1", Project: "ENG"}}); err != nil {
		t.Fatalf("mention bob: %v", err)
	}
	r.drain()

	want := map[string]worklet.NoticeTask{
		"t-named": {Title: title, Status: worklet.StatusTodo, StatusGroup: worklet.GroupNotStarted, Assignee: "bob"},
		"t-done": {Title: "work for bob", Status: worklet.StatusDone, StatusGroup: worklet.GroupDone,
			Assignee: "bob"},
		"t-cy": {Title: "work for bob", Status: worklet.StatusTodo, StatusGroup: worklet.GroupNotStarted,
			Assignee: "cy"},
		"t-gone": {Title: "work for bob", Status: worklet.StatusTodo, StatusGroup: worklet.GroupNotStarted,
			Assignee: "bob", Removed: true},
	}
	told := map[string]int{}
	for _, n := range r.inbox(worklet.InboxQuery{Handle: "bob"}).Notices {
		told[n.Task]++
		if n.TaskNow == nil {
			t.Errorf("the %s notice about %s says nothing of its task", n.Reason, n.Task)
			continue
		}
		if *n.TaskNow != want[n.Task] {
			t.Errorf("the %s notice about %s says its task is %+v, want %+v", n.Reason, n.Task,
				*n.TaskNow, want[n.Task])
		}
	}
	for id, notices := range map[string]int{"t-named": 2, "t-done": 1, "t-cy": 1, "t-gone": 1} {
		if told[id] != notices {
			t.Errorf("bob's inbox holds %d notices about %s, want %d", told[id], id, notices)
		}
	}
}

// A TASK DELETED FOR GOOD SAYS NOTHING: the one notice left of it, that it was
// deleted, reaches the project's lead with no task beside it, never a blank one.
func TestANoticeOfAPurgedTaskCarriesNoTask(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	filedTask(t, r, "t-1")
	r.writer.Leads = fixedLeads{project: "eng-lead"}
	operator := r.writer.As("ops-1", worklet.AuthorOperator, worklet.Provenance{})
	if _, err := operator.PurgeTask(t.Context(), "op-purge", "t-1", "ENG", "a duplicate"); err != nil {
		t.Fatalf("purge: %v", err)
	}
	r.drain()
	got := r.inbox(worklet.InboxQuery{Handle: "eng-lead"}).Notices
	if len(got) != 1 || got[0].Reason != worklet.ReasonPurged || got[0].Task != "t-1" {
		t.Fatalf("the lead's inbox holds %+v, want the one notice that t-1 was deleted", got)
	}
	if got[0].TaskNow != nil {
		t.Errorf("the deleted task still says %+v", *got[0].TaskNow)
	}
}

// A NOTICE SAYS WHAT ITS CHANGE MOVED, whatever kind the change was filed
// under: a task filed for bob came to him and one handed over came to him, a
// task finished and taken up again says both ends, one write that did both says
// both, and an edit that moved neither says nothing.
//
// Mutation: read the moved status off the notice's kind, and the write that
// also handed the task over says nothing of whom it went to.
func TestANoticeSaysWhatItsChangeMoved(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	routeTo(t, r, "t-1", "ENG-1", "bob")
	title, bob, cy := "Fix the login page", "bob", "cy"
	todo, done, doing := worklet.StatusTodo, worklet.StatusDone, worklet.StatusInProgress
	for _, change := range []struct {
		op    string
		patch worklet.TaskPatch
		kind  worklet.ChangeKind
	}{
		{"rename", worklet.TaskPatch{Title: &title}, worklet.ChangeFields},
		{"finish", worklet.TaskPatch{Status: &done}, worklet.ChangeStatus},
		{"reopen", worklet.TaskPatch{Status: &todo}, worklet.ChangeStatus},
		{"away", worklet.TaskPatch{Assignee: &cy}, worklet.ChangeAssignee},
		{"start-back", worklet.TaskPatch{Assignee: &bob, Status: &doing}, worklet.ChangeStatus},
	} {
		// The snapshot names bob whatever the change did, so each reaches his
		// inbox and says what it moved.
		if _, err := r.writer.UpdateTask(t.Context(), change.op, "t-1", "ENG", worklet.NoIfMatch,
			change.patch, change.kind, &worklet.Notify{Kind: change.kind, Mentions: []string{"bob"},
				Snapshot: worklet.Snapshot{Key: "ENG-1", Project: "ENG"}}); err != nil {
			t.Fatalf("%s: %v", change.op, err)
		}
		r.drain()
	}
	// Newest first.
	want := []*worklet.NoticeMoves{
		{StatusFrom: todo, StatusTo: doing, Assignee: "bob"},
		{Assignee: "cy"},
		{StatusFrom: done, StatusTo: todo},
		{StatusFrom: todo, StatusTo: done},
		nil,
		{StatusTo: todo, Assignee: "bob"},
	}
	got := r.inbox(worklet.InboxQuery{Handle: "bob"}).Notices
	if len(got) != len(want) {
		t.Fatalf("bob's inbox holds %d notices, want %d: %+v", len(got), len(want), got)
	}
	for i, n := range got {
		switch moved := n.Moved; {
		case moved == nil && want[i] == nil:
		case moved == nil || want[i] == nil || *moved != *want[i]:
			t.Errorf("the %s notice %d says it moved %+v, want %+v", n.Kind, i, moved, want[i])
		}
	}
}

// A REPLY WHERE ITS READER WROTE IS SAID TO THEM, whichever reason it reaches
// them under: bob holds the task, so everything said on it reaches him as its
// assignee, and only what replies in a thread he had written in by then is a
// reply to him.
//
// Mutation: drop the bound on when he wrote there, and the reply that came
// before his own remark is one to him too.
func TestANoticeSaysAReplyWhereItsReaderWrote(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	routeTo(t, r, "t-1", "ENG-1", "bob")
	at := wednesday
	say := func(id, author, replyTo string) {
		t.Helper()
		at = at.Add(time.Minute)
		comment := worklet.Comment{ID: id, Author: author, AuthorKind: worklet.AuthorAgent, Body: "what " + id + " says",
			CreatedAt: at, UpdatedAt: at}
		if replyTo != "" {
			comment.ReplyTo = &replyTo
		}
		if _, err := r.writer.UpdateTask(t.Context(), "op-"+id, "t-1", "ENG", worklet.NoIfMatch,
			worklet.TaskPatch{Comment: &comment}, worklet.ChangeComment, &worklet.Notify{
				Kind: worklet.ChangeComment, CommentID: id, Mentions: []string{"bob"},
				Snapshot: worklet.Snapshot{Key: "ENG-1", Project: "ENG"}}); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		r.drain()
	}
	say("his", "bob", "")
	say("answers-him", "eve", "his")
	say("answers-that", "cy", "answers-him")
	say("elsewhere", "eve", "")
	say("before-him", "cy", "elsewhere")
	say("he-joins", "bob", "elsewhere")
	say("after-him", "cy", "elsewhere")

	want := map[string]bool{"answers-him": true, "answers-that": true, "after-him": true}
	told := map[string]bool{}
	for _, n := range r.inbox(worklet.InboxQuery{Handle: "bob"}).Notices {
		if n.CommentID == "" {
			continue
		}
		told[n.CommentID] = true
		if n.ReplyToYou != want[n.CommentID] {
			t.Errorf("the notice of %q says it replies to bob: %v, want %v", n.CommentID, n.ReplyToYou,
				want[n.CommentID])
		}
	}
	for _, id := range []string{"answers-him", "answers-that", "elsewhere", "before-him", "after-him"} {
		if !told[id] {
			t.Errorf("no notice of %q reached bob, so what it says of him was never read", id)
		}
	}
}
