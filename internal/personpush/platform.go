package personpush

import (
	"strings"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/notice"
)

// Platform is a platform notice as an administrator is told it; false for one
// that asks nothing of them ([notice.ClassConversationHeld]: the engine holds
// the conversation and somebody writing on it lets it go), for an email budget
// ([notice.ClassEmailBudgetSpent]: a limit that somebody chose holds, nobody has
// to act for it, and strangers who write a lot would ring a phone every day) and
// for one this build has no words for, an alarm of a newer node's.
//
// UNDATED: a notice says since when its condition stands, and an administrator
// is told of one later (an alarm after [notice.AlarmAfter], a version's
// retirement from ninety days before it, whenever its product was turned on).
func Platform(n notice.Notice) (Item, bool) {
	if n.Class == notice.ClassConversationHeld || n.Class == notice.ClassEmailBudgetSpent {
		return Item{}, false
	}
	item := Item{Source: SourcePlatform, ID: n.Class + "/" + subjectID(n.Subject), Group: GroupNeedsYou,
		Title: n.Title, Text: n.Person}
	switch {
	case n.Class == string(advisor.ClassEngineAlarm) && n.Subject.Kind == advisor.SubjectAlarm:
		item.Open = condition("alarm-" + n.Alarm)
	case n.Class == string(advisor.ClassEngineAlarm):
		// ONE MODEL'S OR TOOL SERVER'S, which may have another alarm beside it.
		item.ID = n.Class + "/" + n.Alarm + "/" + n.Subject.Name
		item.Open = condition("alarm-" + n.Alarm + "-" + n.Subject.Name)
	case n.Finding != nil:
		// THE FINDING'S WORDS, which name what is wrong and the fix.
		item.Title, item.Text = n.Finding.Title, n.Finding.Fix
		item.Open = condition("setup-" + n.Finding.ID)
	case n.Alarm != "":
		item.Open = condition("alarm-" + n.Alarm)
	case n.Class == notice.ClassOAuthRedirectMoved:
		item.Open = condition("notice-" + n.Class)
	default:
		item.Open = condition("notice-" + strings.TrimSuffix(n.Class+"-"+n.Subject.Name, "-"))
	}
	return item, item.Title != ""
}

// subjectID is what a notice is about, by what does not change when it is
// renamed: a seat's and a schedule's name is only what a person calls it.
func subjectID(s advisor.Subject) string {
	if s.Seat == "" && s.Unit == "" {
		return s.Name
	}
	return strings.Join([]string{s.Unit, s.Seat, s.Schedule}, "/")
}

// condition is the Inbox's row of one condition, by the id the dashboard gives
// it (dashboard/src/lib/attention.ts).
func condition(id string) string { return addressOf(conditionAddress, id) }
