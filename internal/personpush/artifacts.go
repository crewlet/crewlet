package personpush

import (
	"cmp"

	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/iam"
)

// quietArtifacts is every reason a comment's notice is not told under, and why.
var quietArtifacts = map[artifactsdomain.NotifyReason]string{
	artifactsdomain.NotifyAssignee: "it is the artifact's owner's to answer",
}

// Artifact is a notice of a comment on an artifact as its person is told it;
// false for one they are not told: an update ([quietArtifacts]), and a comment
// taken back since.
func Artifact(names Names, n artifactsdomain.InboxNotice) (Item, bool) {
	said := plain(n.Excerpt)
	// A THREAD RESOLVED OR REOPENED SAYS NOTHING, and so does a comment
	// removed since.
	if n.Remark == "" || said == "" {
		return Item{}, false
	}
	on := cmp.Or(n.Title, "an artifact")
	who := names.who(n.Actor, n.ActorKind)
	item := Item{Source: SourceArtifacts, ID: n.RecordID, Group: GroupMessages, At: n.At, Text: said,
		Open: addressOf(artifactAddress, n.RecordID)}
	switch {
	case n.Reason == artifactsdomain.NotifyMention:
		item.Title = by(who, "mentioned you on "+on, "You're mentioned on "+on)
	case n.Reason == artifactsdomain.NotifyParticipant:
		item.Title = by(who, "replied on "+on, "There is a reply on "+on)
	case n.Reason == artifactsdomain.NotifyOwner && n.ActorKind != iam.ActorAgent:
		// AN AGENT THAT WANTS ITS OWNER NAMES THEM, as on a work item.
		item.Title = by(who, "commented on "+on, "There is a comment on "+on)
	default:
		return Item{}, false
	}
	return item, true
}
