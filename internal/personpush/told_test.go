package personpush

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/worklet"
)

// company names the seats the cases speak of; dev-2 and dev share an opening.
func company(handle string) string {
	return map[string]string{"ana": "Ana", "eve": "Eve", "cy": "Cy", "bo": "Bo", "dev": "Developer",
		"dev-2": "Developer 2", "eng-lead": "Engineering lead"}[handle]
}

var noon = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

// decided holds every one of a domain's reasons to being told in some form or
// listed as never told, with why, and never both.
func decided[R ~string](t *testing.T, reasons []R, told map[R]bool, quiet map[R]string) {
	t.Helper()
	for _, reason := range reasons {
		why, listed := quiet[reason]
		switch {
		case told[reason] && listed:
			t.Errorf("%s is told, and listed as never told", reason)
		case !told[reason] && !listed:
			t.Errorf("nobody is told anything under %s, and nothing says why: word it, or list it with why", reason)
		case listed && strings.TrimSpace(why) == "":
			t.Errorf("%s is listed as never told, and nothing says why", reason)
		}
	}
	for _, reason := range slices.Sorted(maps.Keys(quiet)) {
		if !slices.Contains(reasons, reason) {
			t.Errorf("%s is listed as never told, and is no reason of its domain's", reason)
		}
	}
}

// EVERY REASON A DOMAIN TELLS A PERSON UNDER IS DECIDED: over every notice that
// could be written under one, some is told or the reason is listed as never
// told, with why. So a reason added later is decided here rather than missed.
//
// Mutation: drop a case of [Work], [Code] or [Artifact], or a line of a quiet
// list, and its reason is neither.
func TestEveryReasonIsToldOrSaidNotToBe(t *testing.T) {
	t.Parallel()
	t.Run("the tracker", func(t *testing.T) {
		t.Parallel()
		told := map[worklet.Reason]bool{}
		moves := []*worklet.NoticeMoves{nil, {Assignee: "ana"}, {StatusTo: worklet.StatusDone},
			{StatusFrom: worklet.StatusDone, StatusTo: worklet.StatusTodo}}
		for _, reason := range worklet.Reasons {
			for _, kind := range worklet.ChangeKinds {
				for _, moved := range moves {
					for _, status := range []worklet.Status{worklet.StatusTodo, worklet.StatusDone} {
						for _, addressed := range []bool{false, true} {
							n := worklet.InboxNotice{RecordID: "r", Reason: reason, Kind: kind, Addressed: addressed,
								Moved: moved, TaskNow: &worklet.NoticeTask{Title: "A task", Status: status,
									StatusGroup: status.Group(), Assignee: "ana"}}
							if _, ok := Work(company, "ana", n); ok {
								told[reason] = true
							}
						}
					}
				}
			}
		}
		decided(t, worklet.Reasons, told, quietWork)
	})
	t.Run("Gitlet", func(t *testing.T) {
		t.Parallel()
		told := map[gitlet.Reason]bool{}
		for _, reason := range gitlet.Reasons() {
			for _, state := range gitlet.ChangeStates() {
				if _, ok := Code(gitlet.InboxNotice{RecordID: "r", Reason: reason, Excerpt: "words",
					Change: &gitlet.NoticeChange{Title: "A change", State: state}}); ok {
					told[reason] = true
				}
			}
		}
		decided(t, gitlet.Reasons(), told, quietCode)
	})
	t.Run("the artifacts", func(t *testing.T) {
		t.Parallel()
		told := map[artifactsdomain.NotifyReason]bool{}
		for _, reason := range artifactsdomain.NotifyReasons {
			for _, kind := range []iam.ActorKind{iam.ActorAgent, iam.ActorHuman, iam.ActorOperator, iam.ActorSystem} {
				if _, ok := Artifact(company, artifactsdomain.InboxNotice{RecordID: "r", Reason: reason,
					Remark: "m", Excerpt: "words", Actor: "eve", ActorKind: kind}); ok {
					told[reason] = true
				}
			}
		}
		decided(t, artifactsdomain.NotifyReasons, told, quietArtifacts)
	})
}

// tracked is a tracker notice reaching ana about her task ENG-42, from Eve.
func tracked(reason worklet.Reason, kind worklet.ChangeKind, edits ...func(*worklet.InboxNotice)) worklet.InboxNotice {
	n := worklet.InboxNotice{RecordID: "op-1", At: noon, Reason: reason, Kind: kind, Addressed: true,
		SubjectKey: "ENG-42", Task: "t-1", Actor: "eve", ActorKind: worklet.AuthorKind(iam.ActorAgent),
		TaskNow: &worklet.NoticeTask{Title: "Fix the login page", Status: worklet.StatusTodo,
			StatusGroup: worklet.GroupNotStarted, Assignee: "ana"}}
	for _, edit := range edits {
		edit(&n)
	}
	return n
}

func saying(words string) func(*worklet.InboxNotice) {
	return func(n *worklet.InboxNotice) { n.Excerpt = words }
}

func from(actor string, kind iam.ActorKind) func(*worklet.InboxNotice) {
	return func(n *worklet.InboxNotice) { n.Actor, n.ActorKind = actor, worklet.AuthorKind(kind) }
}

func moving(moved worklet.NoticeMoves) func(*worklet.InboxNotice) {
	return func(n *worklet.InboxNotice) { n.Moved = &moved }
}

// standing is the notice's task as it stands now.
func standing(status worklet.Status, assignee string) func(*worklet.InboxNotice) {
	return func(n *worklet.InboxNotice) {
		n.TaskNow.Status, n.TaskNow.StatusGroup, n.TaskNow.Assignee = status, status.Group(), assignee
	}
}

func unaddressed(n *worklet.InboxNotice) { n.Addressed = false }
func toReader(n *worklet.InboxNotice)    { n.ReplyToYou = true }

// THE TRACKER'S NOTICES, SAID: who did what to which item, and what they said or
// what it is.
//
// Mutation: say a reply by the reason it was filed under, and the one to whoever
// holds the task is not told at all.
func TestHowATrackerNoticeIsSaid(t *testing.T) {
	t.Parallel()
	const title = "Fix the login page"
	given := moving(worklet.NoticeMoves{StatusTo: worklet.StatusTodo, Assignee: "ana"})
	taken := moving(worklet.NoticeMoves{StatusFrom: worklet.StatusDone, StatusTo: worklet.StatusTodo})
	endedAs := func(s worklet.Status) func(*worklet.InboxNotice) {
		return moving(worklet.NoticeMoves{StatusFrom: worklet.StatusInReview, StatusTo: s})
	}
	engine := from("engine", iam.ActorSystem)
	for _, tc := range []struct {
		name        string
		notice      worklet.InboxNotice
		group       Group
		title, text string
	}{
		{"a mention", tracked(worklet.ReasonMention, worklet.ChangeComment,
			saying("@ana can you **look** at [this](https://example.com)?")),
			GroupMessages, "Eve mentioned you on ENG-42", "@ana can you look at this?"},
		{"a mention with no words kept", tracked(worklet.ReasonMention, worklet.ChangeFields),
			GroupMessages, "Eve mentioned you on ENG-42", title},
		{"a mention by a machine", tracked(worklet.ReasonMention, worklet.ChangeComment, saying("done"),
			from("token:ci", iam.ActorOperator)),
			GroupMessages, "ci (API token) mentioned you on ENG-42", "done"},
		{"a mention nobody is recorded for", tracked(worklet.ReasonMention, worklet.ChangeComment, saying("done"),
			from("", "")),
			GroupMessages, "You're mentioned on ENG-42", "done"},
		{"a mention on work that ended", tracked(worklet.ReasonMention, worklet.ChangeComment, saying("thanks"),
			standing(worklet.StatusDone, "ana")),
			GroupMessages, "Eve mentioned you on ENG-42", "thanks"},
		{"an answer", tracked(worklet.ReasonAnswered, worklet.ChangeComment, saying("Ship it.")),
			GroupMessages, "Eve answered you on ENG-42", "Ship it."},
		{"a reply in a thread", tracked(worklet.ReasonThread, worklet.ChangeComment, saying("Fixed.")),
			GroupMessages, "Eve replied on ENG-42", "Fixed."},
		{"a reply to whoever holds the task", tracked(worklet.ReasonAssignee, worklet.ChangeComment, unaddressed,
			toReader, saying("Fixed.")),
			GroupMessages, "Eve replied on ENG-42", "Fixed."},
		{"a reply to whoever reported it", tracked(worklet.ReasonReporter, worklet.ChangeComment, toReader,
			saying("Fixed.")),
			GroupMessages, "Eve replied on ENG-42", "Fixed."},
		{"a person's comment on their task", tracked(worklet.ReasonAssignee, worklet.ChangeComment,
			from("cy", iam.ActorHuman), saying("Is this still needed?")),
			GroupMessages, "Cy commented on ENG-42", "Is this still needed?"},

		{"work filed for them", tracked(worklet.ReasonAssignee, worklet.ChangeCreated, given),
			GroupNeedsYou, "Eve assigned you ENG-42", title},
		{"work handed to them", tracked(worklet.ReasonAssignee, worklet.ChangeAssignee, given),
			GroupNeedsYou, "Eve assigned you ENG-42", title},
		{"work the engine gave them", tracked(worklet.ReasonAssignee, worklet.ChangeAssignee, given, engine),
			GroupNeedsYou, "You're assigned ENG-42", title},
		{"an item with no key", tracked(worklet.ReasonAssignee, worklet.ChangeAssignee, given,
			func(n *worklet.InboxNotice) { n.SubjectKey = "" }),
			GroupNeedsYou, "Eve assigned you a work item", title},
		{"their work reopened", tracked(worklet.ReasonAssignee, worklet.ChangeStatus, taken),
			GroupNeedsYou, "Eve reopened ENG-42", title},
		{"their work reopened by nobody", tracked(worklet.ReasonAssignee, worklet.ChangeStatus, taken, from("", "")),
			GroupNeedsYou, "ENG-42 is open again", title},
		{"a change it waited on settled", tracked(worklet.ReasonAssignee, worklet.ChangeLinkSettled),
			GroupNeedsYou, "A change ENG-42 waited on has merged or closed", title},
		{"work put first, whoever has it", tracked(worklet.ReasonPrioritised, worklet.ChangePrioritised,
			standing(worklet.StatusTodo, "cy")),
			GroupNeedsYou, "Eve put ENG-42 at the top of your list", title},
		{"a checklist item on another's task", tracked(worklet.ReasonChecklist, worklet.ChangeChecklist,
			standing(worklet.StatusTodo, "cy")),
			GroupNeedsYou, "Eve gave you a checklist item on ENG-42", title},
		{"what blocked their work ended", tracked(worklet.ReasonUnblocked, worklet.ChangeStatus),
			GroupNeedsYou, "ENG-42 can start: what it waited on is done", title},
		{"another's work nobody moves", tracked(worklet.ReasonFlow, worklet.ChangeFlow, engine,
			standing(worklet.StatusTodo, "dev"), saying("Its start passed and dev has not picked it up since.")),
			GroupNeedsYou, "ENG-42 is not moving", "Its start passed and Developer has not picked it up since."},

		{"their task done", tracked(worklet.ReasonAssignee, worklet.ChangeStatus, endedAs(worklet.StatusDone),
			standing(worklet.StatusDone, "ana")),
			GroupFinished, "ENG-42 is done", title},
		{"what they reported done", tracked(worklet.ReasonReporter, worklet.ChangeStatus,
			endedAs(worklet.StatusDone), standing(worklet.StatusDone, "dev")),
			GroupFinished, "ENG-42 is done", title},
		{"what they reported dropped", tracked(worklet.ReasonReporter, worklet.ChangeStatus,
			endedAs(worklet.StatusCancelled), standing(worklet.StatusCancelled, "dev")),
			GroupFinished, "ENG-42 is cancelled", title},
		{"what they reported closed", tracked(worklet.ReasonReporter, worklet.ChangeStatus,
			endedAs(worklet.StatusClosed), standing(worklet.StatusClosed, "dev")),
			GroupFinished, "ENG-42 is closed", title},
	} {
		got, told := Work(company, "ana", tc.notice)
		want := Item{Source: SourceWork, ID: "op-1", Group: tc.group, At: noon, Title: tc.title, Text: tc.text,
			Open: "#/inbox/notice/op-1"}
		if !told || got != want {
			t.Errorf("%s is said (told: %v)\n%+v, want\n%+v", tc.name, told, got, want)
		}
	}
}

// WORK THAT ASKS NOTHING ANY MORE, OR NEVER DID, RINGS NOBODY: done, handed on,
// taken up again or removed since, and what only informs.
//
// Mutation: read the task as the notice left it, and each "since" case is told.
func TestATrackerNoticeOvertakenSinceIsNotTold(t *testing.T) {
	t.Parallel()
	given := moving(worklet.NoticeMoves{Assignee: "ana"})
	taken := moving(worklet.NoticeMoves{StatusFrom: worklet.StatusDone, StatusTo: worklet.StatusTodo})
	ended := moving(worklet.NoticeMoves{StatusFrom: worklet.StatusTodo, StatusTo: worklet.StatusDone})
	done, handedOn := standing(worklet.StatusDone, "ana"), standing(worklet.StatusTodo, "cy")
	for name, n := range map[string]worklet.InboxNotice{
		"assigned, and done since":        tracked(worklet.ReasonAssignee, worklet.ChangeAssignee, given, done),
		"assigned, and handed on since":   tracked(worklet.ReasonAssignee, worklet.ChangeAssignee, given, handedOn),
		"reopened, and handed on since":   tracked(worklet.ReasonAssignee, worklet.ChangeStatus, taken, handedOn),
		"settled, and handed on since":    tracked(worklet.ReasonAssignee, worklet.ChangeLinkSettled, handedOn),
		"unblocked, and done since":       tracked(worklet.ReasonUnblocked, worklet.ChangeStatus, done),
		"unblocked, and handed on since":  tracked(worklet.ReasonUnblocked, worklet.ChangeStatus, handedOn),
		"put first, and done since":       tracked(worklet.ReasonPrioritised, worklet.ChangePrioritised, done),
		"a checklist item, and done":      tracked(worklet.ReasonChecklist, worklet.ChangeChecklist, done),
		"stalled, and done since":         tracked(worklet.ReasonFlow, worklet.ChangeFlow, done),
		"done, and taken up again since":  tracked(worklet.ReasonReporter, worklet.ChangeStatus, ended),
		"commented on, and done since":    tracked(worklet.ReasonReporter, worklet.ChangeComment, saying("ok"), done),
		"what they reported handed over":  tracked(worklet.ReasonReporter, worklet.ChangeAssignee, given, handedOn),
		"what they reported commented on": tracked(worklet.ReasonReporter, worklet.ChangeComment, saying("Started.")),
		"an agent's note on their task":   tracked(worklet.ReasonAssignee, worklet.ChangeComment, unaddressed),
		"their task edited":               tracked(worklet.ReasonAssignee, worklet.ChangeFields, unaddressed),
		"their task in the trash": tracked(worklet.ReasonMention, worklet.ChangeComment,
			func(n *worklet.InboxNotice) { n.TaskNow.Removed = true }),
		"a task deleted for good": tracked(worklet.ReasonMention, worklet.ChangeComment,
			func(n *worklet.InboxNotice) { n.TaskNow = nil }),
	} {
		if got, told := Work(company, "ana", n); told {
			t.Errorf("%s: told %q", name, got.Title)
		}
	}
}
