package personpush

import (
	"slices"
	"strconv"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/words"
)

// Chat is a place in the engine's chat something waits on handle in, told as
// its newest message.
func Chat(names Names, handle string, w chatlet.WaitingMessage) Item {
	thread := w.RootID != ""
	item := Item{
		Source: SourceChat, ID: w.ChannelID, Group: GroupMessages, At: w.At,
		// EACH MESSAGE IS NEWS OF THE PLACE'S, so the mark is its instant:
		// one reworded keeps it, and one taken back lowers it.
		Mark:  w.At.UnixMicro(),
		Title: chatTitle(names, handle, w),
		Text:  plain(w.Excerpt),
		Open:  addressOf(roomAddress, w.ChannelID) + "?message=" + w.MessageID,
	}
	if thread {
		item.ID += "/" + w.RootID
		item.Open = addressOf(roomAddress, w.ChannelID) + "?message=" + w.RootID +
			"&pane=thread:" + w.ChannelID + ":" + w.RootID
	}
	return item
}

// chatTitle is who said a place's newest message and where, with how many wait
// there once it is more than the one.
func chatTitle(names Names, handle string, w chatlet.WaitingMessage) string {
	// THE ENGINE'S OWN LINE in a conversation, a thing it says of itself.
	who := names.who(w.Author, iam.ActorKind(w.AuthorKind))
	if who == "" {
		who = "Crewlet"
	}
	title := who
	if where := chatWhere(names, handle, w); where != "" {
		title += " " + where
	}
	if w.Count > 1 {
		count := strconv.Itoa(w.Count)
		if w.Capped {
			count += "+"
		}
		title += " (" + count + " new)"
	}
	return title
}

// chatWhere is a place as its title says it after who spoke, "" for a
// conversation between the two of them.
func chatWhere(names Names, handle string, w chatlet.WaitingMessage) string {
	did := ""
	if w.RootID != "" {
		did = "replied "
	}
	if !w.ChannelKind.Direct() {
		// A TEAM'S ROOM GOES BY ITS TEAM'S NAME, with no sign before it.
		if w.ChannelKind == chatlet.KindUnit {
			return did + "in " + w.ChannelName
		}
		return did + "in #" + w.ChannelName
	}
	others := slices.DeleteFunc(slices.Clone(w.Participants), func(p string) bool {
		return p == handle || p == w.Author
	})
	if len(others) == 0 {
		if did != "" {
			return "replied in a thread"
		}
		return ""
	}
	said := []words.Said{"you"}
	for _, other := range others {
		said = append(said, words.Said(names.who(other, "")))
	}
	return did + "to " + words.AndMore(said, 3)
}
