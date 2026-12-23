package personpush

import (
	"cmp"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/worklet"
)

// quietWork is every reason a tracker notice is not told under, and why.
var quietWork = map[worklet.Reason]string{
	worklet.ReasonAsked:          "the question itself is told, for as long as it is open",
	worklet.ReasonUnassigned:     "nothing is left for them to do on it",
	worklet.ReasonBlocking:       "the task was already theirs",
	worklet.ReasonRoutedTo:       "their team's list has it; flow tells them of one nobody moves",
	worklet.ReasonParentAssignee: "a change to a task under theirs",
	worklet.ReasonCollaborator:   "a change to a task they help on",
	worklet.ReasonWatcher:        "a change to a task they follow",
	worklet.ReasonUnwatched:      "they follow it no longer",
	worklet.ReasonPurged:         "nothing of it is left to open",
	worklet.ReasonLeadFallback:   "a copy for want of anybody nearer; flow tells them of one nobody moves",
}

// Ask is a question put to the person on a work item.
func Ask(names Names, ask worklet.AskRow) Item {
	question := ""
	if ask.Decision != nil {
		question = plain(ask.Decision.Question)
	}
	if question == "" {
		question = opening(ask.Body)
	}
	on := cmp.Or(ask.Key, "a work item")
	return Item{
		Source: SourceAsks, ID: ask.Comment, Group: GroupNeedsYou, At: ask.AskedAt,
		Title: by(names.who(ask.AskedBy, ""), "needs your answer on "+on, "Your answer is needed on "+on),
		Text:  cmp.Or(question, ask.Title),
		Open:  addressOf(askAddress, ask.Comment),
	}
}

// Work is a tracker notice as handle, the person it reached, is told it; false
// for one they are not told: an update ([quietWork]), and one the task has
// overtaken since.
func Work(names Names, handle string, n worklet.InboxNotice) (Item, bool) {
	// NOTHING OF A TASK DELETED OR IN THE TRASH, whatever was said of it.
	task := n.TaskNow
	if task == nil || task.Removed {
		return Item{}, false
	}
	var (
		key  = cmp.Or(n.SubjectKey, "a work item")
		who  = names.who(n.Actor, iam.ActorKind(n.ActorKind))
		said = plain(n.Excerpt)

		moved    = cmp.Or(n.Moved, &worklet.NoticeMoves{})
		finished = task.StatusGroup.Finished()
		theirs   = task.Assignee == handle
		item     = Item{Source: SourceWork, ID: n.RecordID, At: n.At, Text: task.Title,
			Open: addressOf(noticeAddress, n.RecordID)}
	)
	message := func(title string) (Item, bool) {
		item.Group, item.Title, item.Text = GroupMessages, title, cmp.Or(said, task.Title)
		return item, true
	}
	// WORK WAITS ONLY WHILE IT IS UNFINISHED, and what was put to them as its
	// assignee only while it is still theirs.
	needs := func(title string, still bool) (Item, bool) {
		item.Group, item.Title = GroupNeedsYou, title
		return item, still && !finished
	}
	// ENDED BY THIS CHANGE, and not taken up again since.
	ended := func() (Item, bool) {
		item.Group, item.Title = GroupFinished, key+" is "+endWords(task.Status)
		return item, finished && moved.StatusTo.Group().Finished()
	}
	reply := func() (Item, bool) { return message(by(who, "replied on "+key, "There is a reply on "+key)) }
	switch n.Reason {
	case worklet.ReasonMention:
		return message(by(who, "mentioned you on "+key, "You're mentioned on "+key))
	case worklet.ReasonAnswered:
		return message(by(who, "answered you on "+key, "Your question on "+key+" was answered"))
	case worklet.ReasonThread:
		return reply()
	case worklet.ReasonPrioritised:
		return needs(by(who, "put "+key+" at the top of your list", key+" is at the top of your list"), true)
	case worklet.ReasonChecklist:
		return needs(by(who, "gave you a checklist item on "+key, "You have a checklist item on "+key), true)
	case worklet.ReasonUnblocked:
		return needs(key+" can start: what it waited on is done", theirs)
	case worklet.ReasonFlow:
		item.Text = cmp.Or(names.named(said, task.Assignee), task.Title)
		return needs(key+" is not moving", true)
	case worklet.ReasonReporter:
		if n.ReplyToYou {
			return reply()
		}
		// THE END OF WHAT THEY ASKED FOR. Everything short of it is an
		// update, a person's comment included: it is the assignee's.
		return ended()
	case worklet.ReasonAssignee:
		switch {
		case n.ReplyToYou:
			return reply()
		case !n.Addressed:
			// Their task changed and nothing is asked of them.
		case n.Kind == worklet.ChangeComment:
			return message(by(who, "commented on "+key, "There is a comment on "+key))
		case n.Kind == worklet.ChangeLinkSettled:
			return needs("A change "+key+" waited on has merged or closed", theirs)
		case moved.Assignee == handle:
			return needs(by(who, "assigned you "+key, "You're assigned "+key), theirs)
		case moved.StatusTo.Group().Finished():
			return ended()
		default:
			return needs(by(who, "reopened "+key, key+" is open again"), theirs)
		}
	}
	return Item{}, false
}

// endWords is how a finished task ended, as a sentence says it.
func endWords(s worklet.Status) string {
	switch s {
	case worklet.StatusCancelled:
		return "cancelled"
	case worklet.StatusClosed:
		return "closed"
	}
	return "done"
}
