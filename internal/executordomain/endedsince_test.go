package executordomain_test

import (
	"database/sql"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/statelog"
)

// allTurns is what a turn is told of that sees every email of its agent's.
var allTurns = executordomain.HeadSight{Emails: allEmails}

// EVERY TURN OF THE SEAT THAT ENDED WHILE A RUN WAITED IS TOLD ONCE, WHOEVER ASKED:
// those of its conversation, those that read it as served and those on its work
// item, each once however many ways it is one of them, in the order they ended.
// Not one that ended before the run's turn began, one of another conversation and
// item, or another seat's; and each since the last brief is counted apart.
//
// Mutation: drop a way of the three, count a turn once per way, read past the
// position with >=, or leave whose words came with a turn off the row of one that
// kept no session, and a case goes red.
func TestEveryTurnOfTheSeatThatEndedMeanwhileIsTold(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "n1")
	ended := func(handle, conversation, item string, worked *executorkeep.WorkedFor, served ...string) string {
		t.Helper()
		turn := newTurnID()
		if _, err := n.writer.End(t.Context(), engineCall(), executordomain.NewEnd{Handle: handle, Turn: turn,
			ConversationKey: conversation, WorkItem: item, WorkedFor: worked, Served: served,
			Ending: executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted}}); err != nil {
			t.Fatalf("end: %v", err)
		}
		return turn
	}
	bob := &forBob
	before := ended("ana", "chat:a", "", nil)
	after := n.session("ana", before).EndedAtPosition.Packed()
	inConversation := ended("ana", "chat:a", "", bob)
	served := ended("ana", "chat:b", "", nil, "chat:a")
	briefed := n.session("ana", served).EndedAtPosition.Packed()
	onItem := ended("ana", "chat:c", "worklet:t-1", nil)
	both := ended("ana", "chat:a", "worklet:t-1", bob)
	ended("ana", "chat:d", "worklet:t-2", nil)
	ended("ben", "chat:a", "worklet:t-1", nil)

	got, err := n.reader().EndedSince(t.Context(), executordomain.EndedSinceAsk{Handle: "ana", Seen: allTurns,
		ConversationKey: "chat:a", WorkItem: "worklet:t-1", After: after, Briefed: briefed},
		statelog.Freshness{Level: statelog.ReadStale})
	if err != nil {
		t.Fatal(err)
	}
	var turns []string
	for _, s := range got.Turns {
		turns = append(turns, s.Turn)
	}
	if want := []string{inConversation, served, onItem, both}; !slices.Equal(turns, want) {
		t.Errorf("told %v, want %v", turns, want)
	}
	if got.Total != 4 || got.Unbriefed != 2 {
		t.Errorf("counted %d, %d since the brief; want 4 and 2", got.Total, got.Unbriefed)
	}
	if w := got.Turns[0].WorkedFor; w == nil || *w != *bob || got.Turns[1].WorkedFor != nil ||
		got.Turns[2].WorkItem != "worklet:t-1" {
		t.Errorf("the turns say they worked for %+v and %+v, on %q", w, got.Turns[1].WorkedFor, got.Turns[2].WorkItem)
	}
}

// ONLY THE NEWEST ARE HANDED OVER, THE REST COUNTED, so a run that waited for days
// is told what it can read and how much more there is; and a run whose first
// launch read no conversation is told from the instant it began.
//
// Mutation: hand over the oldest, or count only what is handed over, and this goes
// red.
func TestOnlyTheNewestEndedTurnsAreHandedOver(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "n1")
	var turns []string
	for range executordomain.MaxEndedSince + 3 {
		turn := newTurnID()
		n.completed("ana", turn, "chat:a")
		turns = append(turns, turn)
	}
	first := n.session("ana", turns[0]).EndedAt
	got, err := n.reader().EndedSince(t.Context(), executordomain.EndedSinceAsk{Handle: "ana", Seen: allTurns,
		ConversationKey: "chat:a", At: first.Add(-1)}, statelog.Freshness{Level: statelog.ReadStale})
	if err != nil {
		t.Fatal(err)
	}
	if got.Total != len(turns) || got.Unbriefed != len(turns) || len(got.Turns) != executordomain.MaxEndedSince ||
		got.Turns[0].Turn != turns[3] || got.Turns[len(got.Turns)-1].Turn != turns[len(turns)-1] {
		t.Errorf("handed over %d of %d, want the newest %d of %d", len(got.Turns), got.Total,
			executordomain.MaxEndedSince, len(turns))
	}
}

// forBob is whom a turn worked for that came with an outsider's words.
var forBob = executorkeep.WorkedFor{Kind: executorkeep.WorkedForSeat, Name: "bob", WordsOf: string(bobsThread)}

// launched runs a turn of ana's for bob as a launch does: it reads its conversation's head,
// keeps a session naming the turns that read handed out, and ends, so its end takes
// their rows. Its landing names it.
func (n *writeNode) launched(conversation, item string, served ...string) string {
	n.t.Helper()
	turn := newTurnID()
	h, err := n.reader().Head(n.t.Context(), "ana", conversation, statelog.Freshness{Level: statelog.ReadStale})
	if err != nil {
		n.t.Fatalf("read the head of %s: %v", conversation, err)
	}
	c := newCaptureOf("ana", conversation, turn, 1, 1<<20, 64<<20)
	c.ReadThrough, c.Absorbs = h.Position, h.Absorbs()
	n.recorded(c)
	if _, err = n.writer.End(n.t.Context(), engineCall(), executordomain.NewEnd{Handle: "ana", Turn: turn,
		ConversationKey: conversation, Ask: "asked " + turn, WorkItem: item, Served: served,
		WorkedFor: &forBob,
		Ending: executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted, Delivered: true,
			CompletedWork: "landed " + turn}}); err != nil {
		n.t.Fatalf("end %s: %v", turn, err)
	}
	return turn
}

// toldSince is the turns ask is told of, in their order.
func (n *writeNode) toldSince(ask executordomain.EndedSinceAsk) []executordomain.Session {
	n.t.Helper()
	got, err := n.reader().EndedSince(n.t.Context(), ask, statelog.Freshness{Level: statelog.ReadStale})
	if err != nil {
		n.t.Fatal(err)
	}
	if got.Total != len(got.Turns) {
		n.t.Errorf("counted %d turns and handed over %d", got.Total, len(got.Turns))
	}
	return got.Turns
}

// turnsOf is sessions' turn ids.
func turnsOf(sessions []executordomain.Session) []string {
	out := make([]string, 0, len(sessions))
	for _, s := range sessions {
		out = append(out, s.Turn)
	}
	return out
}

// EACH OF SEVERAL TURNS IN A ROW IS TOLD, though each one's end took the row of the
// one before it: with its words, its item, whom it worked for and whose words came
// with that, by the conversation it ran in, the item it was on where that chat went on to another,
// and the conversation it served; and a read of one taken names the turn that
// carries its conversation on. The conversation itself still reads its last alone.
//
// Mutation: keep nothing of a row an end takes, or of what it served; read either
// kept table by one way less; name no turn that carries it on; or leave whose words
// came with a turn off its row, or off what is kept of it: it goes red.
func TestEachOfSeveralTurnsInARowIsTold(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "n1")
	after := n.session("ana", n.launched("chat:a", "")).EndedAtPosition.Packed()
	first, second, third := n.launched("chat:a", "worklet:t-1", "chat:s"), n.launched("chat:a", "worklet:t-9"),
		n.launched("chat:a", "")
	n.launched("chat:s", "")
	last := n.launched("chat:s", "")
	fourth := n.launched("chat:a", "")

	told := n.toldSince(executordomain.EndedSinceAsk{Handle: "ana", Seen: allTurns, ConversationKey: "chat:a", After: after})
	if got, want := turnsOf(told), []string{first, second, third, fourth}; !slices.Equal(got, want) {
		t.Fatalf("the conversation's run is told %v, want each of %v", got, want)
	}
	if h := n.headOf("ana", "chat:a"); h.Session.Turn != fourth || len(h.Endings) != 0 {
		t.Errorf("the conversation reads %s and %d more endings, want its last turn alone", h.Session.Turn, len(h.Endings))
	}
	if s := told[0]; s.AskExcerpt != "asked "+first || s.Ending.CompletedWork != "landed "+first ||
		!s.Ending.Delivered || s.WorkItem != "worklet:t-1" || s.WorkedFor == nil || *s.WorkedFor != forBob ||
		s.EndedAt.IsZero() || s.HasObject() {
		t.Errorf("a turn whose row went is told as %+v", s)
	}
	if s := told[3]; s.WorkedFor == nil || *s.WorkedFor != forBob {
		t.Errorf("a turn whose row stands says that it worked for %+v, want %+v", s.WorkedFor, forBob)
	}
	if got := turnsOf(n.toldSince(executordomain.EndedSinceAsk{Handle: "ana", Seen: allTurns, ConversationKey: "chat:z",
		WorkItem: "worklet:t-1", After: after})); !slices.Equal(got, []string{first}) {
		t.Errorf("a run on the item is told %v, want %s", got, first)
	}
	if got := turnsOf(n.toldSince(executordomain.EndedSinceAsk{Handle: "ana", Seen: allTurns, ConversationKey: "chat:s",
		After: after})); len(got) != 3 || got[0] != first || got[2] != last {
		t.Errorf("a run of the conversation the turn served is told %v, want %s first and %s last", got, first, last)
	}
	_, err := n.reader().Session(t.Context(), "ana", second, statelog.Freshness{Level: statelog.ReadStale})
	var taken *executordomain.TakenError
	if !errors.As(err, &taken) || !errors.Is(err, executordomain.ErrNotFound) || taken.CarriedIn != fourth ||
		taken.Ending.CompletedWork != "landed "+second {
		t.Errorf("a read of a turn whose row went says %v (%+v), want it carried on in %s", err, taken, fourth)
	}
}

// WHAT IS KEPT OF A TAKEN TURN GOES WITH THE RETENTION AND WITH ITS SEAT, as its
// tombstone does, and a turn the retention took is told no more.
//
// Mutation: leave either kept table out of a turn's removal or a seat's, and it
// goes red.
func TestWhatIsKeptOfATakenTurnGoesWithTheRetentionAndItsSeat(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "n1")
	rows := func() (out [2]int) {
		t.Helper()
		if err := n.db.Read(t.Context(), func(tx *sql.Tx) error {
			return errors.Join(
				tx.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM executor_ended_turns`).Scan(&out[0]),
				tx.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM executor_ended_serves`).Scan(&out[1]))
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	fill := func() string {
		first := n.launched("chat:a", "", "chat:s")
		n.launched("chat:s", "")
		n.launched("chat:a", "")
		return first
	}
	first := fill()
	if got := rows(); got != [2]int{1, 1} {
		t.Fatalf("the premise: %v rows are kept, want one of each", got)
	}
	if _, err := n.writer.DeleteExpired(t.Context(), engineCall(), "ana", "chat:a", first, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("the retention's delete: %v", err)
	}
	if got := rows(); got != [2]int{} {
		t.Errorf("the retention leaves %v rows of the turn it took", got)
	}
	fill()
	if _, err := n.writer.DeleteSeat(t.Context(), engineCall(), "ana"); err != nil {
		t.Fatalf("the seat's removal: %v", err)
	}
	if got := rows(); got != [2]int{} {
		t.Errorf("the seat's removal leaves %v rows of its turns", got)
	}
}
