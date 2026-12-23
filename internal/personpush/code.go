package personpush

import (
	"cmp"

	"github.com/crewlet/crewlet/internal/gitlet"
)

// quietCode is every reason a change's notice is not told under, and why.
var quietCode = map[gitlet.Reason]string{
	gitlet.ReasonWatcher:      "a change they follow moved",
	gitlet.ReasonLeadFallback: "a copy for want of anybody nearer",
}

// Code is a Gitlet notice as its person is told it; false for one they are not
// told: an update ([quietCode]), and one the change has overtaken since.
func Code(n gitlet.InboxNotice) (Item, bool) {
	if n.Change == nil {
		return Item{}, false
	}
	// A CODE NOTICE NAMES NO AUTHOR, so its title is about the change.
	var (
		ref  = cmp.Or(n.ChangeRef, "a change")
		live = n.Change.State.Live()
		item = Item{Source: SourceCode, ID: n.RecordID, At: n.At, Text: n.Change.Title,
			Open: addressOf(changeAddress, n.RecordID)}
	)
	message := func(title string) (Item, bool) {
		item.Group, item.Title, item.Text = GroupMessages, title, cmp.Or(plain(n.Excerpt), n.Change.Title)
		return item, true
	}
	// A CHANGE MERGED OR CLOSED ASKS NOTHING MORE of whoever it waited on.
	needs := func(title string, still bool) (Item, bool) {
		item.Group, item.Title = GroupNeedsYou, title
		return item, still
	}
	switch n.Reason {
	case gitlet.ReasonMention:
		return message("You're mentioned on " + ref)
	case gitlet.ReasonFindingReplied:
		return message("Your finding on " + ref + " was answered")
	case gitlet.ReasonReviewSubmitted:
		return message(ref + " has a new review")
	case gitlet.ReasonThread:
		// ONLY A REPLY HAS WORDS: a thread resolved or reopened has none.
		if plain(n.Excerpt) == "" {
			return Item{}, false
		}
		return message("There is a reply on " + ref)
	case gitlet.ReasonReviewRequested:
		return needs(ref+" needs your review", live)
	case gitlet.ReasonReReview:
		return needs(ref+" is ready for you to review again", live)
	case gitlet.ReasonChangesRequested:
		return needs("Changes are asked of "+ref, live)
	case gitlet.ReasonChecksFailed:
		return needs("A check failed on "+ref, live)
	case gitlet.ReasonConflicted:
		return needs(ref+" conflicts with its target", live)
	case gitlet.ReasonDequeued:
		return needs(ref+" left the merge queue unmerged", live)
	case gitlet.ReasonReadyToMerge:
		return needs(ref+" is ready to merge", live)
	case gitlet.ReasonTargetBroken:
		// IT LANDED ALREADY, which is what broke the branch.
		return needs(ref+" broke the branch it merged into", true)
	case gitlet.ReasonMerged:
		item.Group, item.Title = GroupFinished, ref+" has merged"
		return item, true
	}
	return Item{}, false
}
