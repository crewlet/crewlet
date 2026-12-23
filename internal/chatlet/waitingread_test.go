package chatlet_test

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/chatlet"
)

// waitingMessages is what waits on bob, each place with its newest message.
func (h *readHarness) waitingMessages(marks chatlet.ReaderMarks) chatlet.WaitingMessages {
	h.t.Helper()
	out, err := h.reader().Waiting(h.t.Context(), "bob",
		chatlet.WaitingQuery{Marks: marks}, h.session())
	if err != nil {
		h.t.Fatalf("what waits on bob: %v", err)
	}
	return out
}

// newestOf writes the places as "room/thread=message", in the answer's order.
func newestOf(waits chatlet.WaitingMessages) []string {
	out := make([]string, 0, len(waits.Places))
	for _, p := range waits.Places {
		out = append(out, fmt.Sprintf("%s/%s=%s", p.ChannelID, p.RootID, p.MessageID))
	}
	return out
}

// EACH PLACE SAYS THE NEWEST MESSAGE THAT WAITS THERE, and the places and their
// counts are the badges' own: a newer post naming nobody, and the reader's own
// words, are never what a place says.
//
// Mutation: keep the newest message of the room rather than the newest that
// waits and #ops says bob's own note.
func TestEachWaitingPlaceSaysItsNewestMessage(t *testing.T) {
	t.Parallel()
	h, dm, marks := waitingWorld(t)
	got := h.waitingMessages(marks)
	want := []string{"ops/window=w-1", "ops/notes=n-2", "ops/started=s-3", "ops/=both", dm + "/=dm-1"}
	if !slices.Equal(newestOf(got), want) || got.Truncated {
		t.Fatalf("bob is told of %v (truncated %t), want %v", newestOf(got), got.Truncated, want)
	}
	counted := make([]chatlet.Waiting, 0, len(got.Places))
	for _, p := range got.Places {
		counted = append(counted, p.Waiting)
	}
	said, badges := places(counted), places(h.waitingRail(marks).Waiting)
	slices.Sort(said)
	slices.Sort(badges)
	if !slices.Equal(said, badges) {
		t.Errorf("the places count %v and the badges %v, want one count", said, badges)
	}

	direct, room := got.Places[4], got.Places[3]
	if direct.ChannelKind != chatlet.KindDM || direct.Excerpt != "can you check the deploy?" ||
		direct.Author != "jane" || direct.AuthorKind != chatlet.AuthorHuman ||
		!slices.Equal(direct.Participants, []string{"bob", "jane"}) {
		t.Errorf("the direct message reads %+v, want jane's words and who is in it", direct)
	}
	if room.ChannelName != "ops" || room.ChannelKind != chatlet.KindPublic ||
		room.Count != 2 || room.Participants != nil {
		t.Errorf("the room reads %+v, want #ops by its name with two waiting", room)
	}
}

// A MESSAGE WAITS FROM WHEN IT WAS SAID, OR FROM WHEN IT CAME TO NAME THE
// READER, which is what tells news from old: rewording a message moves neither,
// while a mention an edit adds is news to the person it names, however old the
// message is.
//
// Mutation: date a message by its last change and rewording one makes it news.
func TestRewordingAMessageIsNoNews(t *testing.T) {
	t.Parallel()
	h := newReadHarness(t)
	h.apply(readCreateRoom("ops", "ops", chatlet.KindPublic, "jane", "bob"))
	h.apply(waitPost("ops", "", "named", "jane", "@bob please look", false, "bob"))
	named := h.storedAt()
	h.apply(waitPost("ops", "", "plain", "jane", "release is on track", false))
	h.apply(readEdit("ops", "named", "op-reword", "@bob please have a look", "bob"))

	marks := chatlet.ReaderMarks{Known: true}
	got := h.waitingMessages(marks).Places
	if len(got) != 1 || got[0].MessageID != "named" || !got[0].At.Equal(named) ||
		got[0].Excerpt != "@bob please have a look" {
		t.Fatalf("after a rewording bob is told %+v, want the message as it reads now, "+
			"waiting since it was said (%s)", got, named)
	}

	h.apply(readEdit("ops", "plain", "op-name", "@bob release is on track", "bob"))
	added := h.storedAt()
	got = h.waitingMessages(marks).Places
	if len(got) != 1 || got[0].MessageID != "plain" || !got[0].At.Equal(added) || got[0].Count != 2 {
		t.Errorf("once an edit names him bob is told %+v, want that message, waiting "+
			"since the edit (%s)", got, added)
	}
}

// PAST THE BOUND THE ANSWER SAYS SO, and keeps the newest: a place left out is
// never taken for one with nothing waiting.
func TestWhatWaitsPastTheBoundIsSaid(t *testing.T) {
	t.Parallel()
	h := newReadHarness(t)
	h.apply(readCreateRoom("ops", "ops", chatlet.KindPublic, "jane", "bob"))
	marks := chatlet.ReaderMarks{Known: true}
	post := func(from, to int) {
		for i := from; i < to; i++ {
			root := fmt.Sprintf("t-%03d", i)
			h.apply(waitPost("ops", "", root, "jane", "a thread", false))
			h.apply(waitPost("ops", root, "r-"+root, "jane", "more", false))
			marks.Following = append(marks.Following, chatlet.ThreadRef{ChannelID: "ops", RootID: root})
		}
	}
	// ONE ROOM'S WINDOW holds half as many threads as the bound, each a root
	// and its reply, so the places are spread over rooms.
	half := chatlet.UnreadLimit / 2
	post(0, half)
	for r := range (chatlet.MaxWaitingPlaces - half) + 1 {
		id := fmt.Sprintf("room-%03d", r)
		h.apply(readCreateRoom(id, id, chatlet.KindPublic, "jane", "bob"))
		h.apply(waitPost(id, "", "n-"+id, "jane", "@bob", false, "bob"))
	}
	got := h.waitingMessages(marks)
	if len(got.Places) != chatlet.MaxWaitingPlaces || !got.Truncated {
		t.Fatalf("%d places are answered (truncated %t), want the newest %d and the cut said",
			len(got.Places), got.Truncated, chatlet.MaxWaitingPlaces)
	}
	newest := fmt.Sprintf("room-%03d", chatlet.MaxWaitingPlaces-half)
	if got.Places[0].ChannelID != newest || got.Places[len(got.Places)-1].RootID != "t-001" {
		t.Errorf("the answer runs from %s to thread %s, want from %s to t-001: the oldest "+
			"place is the one left out", got.Places[0].ChannelID,
			got.Places[len(got.Places)-1].RootID, newest)
	}
}

// WHAT WAITS IS REFUSED OVER A RECORD NOBODY COULD READ, never answered empty:
// nothing waiting and not knowing are two answers, and a caller that took one
// for the other would drop everything it had told somebody of.
func TestWhatWaitsIsRefusedOverAnUnreadRecord(t *testing.T) {
	t.Parallel()
	h, _, _ := waitingWorld(t)
	_, err := h.reader().Waiting(t.Context(), "bob", chatlet.WaitingQuery{}, h.session())
	if !errors.Is(err, chatlet.ErrInvalid) {
		t.Errorf("over an unread record what waits answered %v, want a refusal", err)
	}
}
