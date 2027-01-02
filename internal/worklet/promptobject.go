package worklet

import (
	"strings"

	"github.com/crewlet/crewlet/internal/notify"
)

// buildObjectPrompt frames a change to something that is NOT a task for the
// seat it reached. Its own frame, not a branch of the task prompt: none of
// that applies (openers saying "A task…", a **Task:** header, handling steps
// that own a work item's assignee and status), and a priority list has no
// assignee. Nor does it send the reader to `get_work_item` for the object:
// there is no task to point at, and inventing one costs the seat a round and
// a failed tool call. It names the tool that answers its own question.
func buildObjectPrompt(kind ObjectKind, n notify.Inbound, parties notify.Parties) string {
	var b strings.Builder
	switch kind {
	case KindPerson:
		promptPriorities(&b, n, parties)
	default:
		// Unreachable by construction: [ObjectKind.Routable] is the closed set
		// the parser gates on. A kind added there and not here gets an empty
		// prompt — a wake with nothing to say beats one naming the wrong noun.
		return ""
	}
	return b.String()
}

// promptPriorities: somebody else wrote this seat's own priority list. An
// addressed wake, the one non-task kind a seat must start or say why not: an
// instruction absorbed silently leaves its writer unable to tell it was seen.
// The delivery check enforces that it does not end in silence; this says how
// each answer is given, which only the tracker knows.
func promptPriorities(b *strings.Builder, n notify.Inbound, parties notify.Parties) {
	meta := n.Metadata
	who := promptSender(n, parties)
	b.WriteString(who + " set your priorities.")

	b.WriteString("\n\n**Your priorities:** changed by " + who)
	if body := strings.TrimSpace(n.Body); body != "" {
		b.WriteString("\n**What changed:** " + body)
	}
	if key := metaAddress(meta); key != "" {
		b.WriteString("\n**Top of your list:** " + key)
		if title := n.Quoted(meta[MetaTitle]); title != "" {
			b.WriteString(" — " + title)
		}
		promptCollision(b, meta)
	}
	b.WriteString("\n")

	if key := metaAddress(meta); key != "" {
		b.WriteString("\nRead **" + key + "** with `" + GetWorkItemTool + "`, and see the whole list with `" +
			MyWorkTool + "`.")
	} else {
		b.WriteString("\nSee the list with `" + MyWorkTool + "`.")
	}
	b.WriteString(" **Take up the first, or say why you can't:** move it to an active status with `" +
		UpdateWorkItemTool + "` so " + who + " can see it started, or comment on it with `" + CommentOnWorkTool +
		"`, mentioning " + who + ", saying why not and what you are doing instead. Don't reorder the list back.\n")
}
