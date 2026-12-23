package executordomain_test

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/statelog"
)

// EVERY TURN OF THE SEAT THAT ENDED WHILE A RUN WAITED IS TOLD ONCE, WHOEVER ASKED:
// those of its conversation, those that read it as served and those on its work
// item, each once however many ways it is one of them, in the order they ended.
// Not one that ended before the run's turn began, one of another conversation and
// item, another seat's, or the run it waited for; and each since the last brief is
// counted apart.
//
// Mutation: drop a way of the three, count a turn once per way, or read past the
// position with >=, and a case goes red.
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
	bob := &executorkeep.WorkedFor{Kind: executorkeep.WorkedForSeat, Name: "bob"}
	before := ended("ana", "chat:a", "", nil)
	after := n.session("ana", before).EndedAtPosition.Packed()
	inConversation := ended("ana", "chat:a", "", bob)
	served := ended("ana", "chat:b", "", nil, "chat:a")
	briefed := n.session("ana", served).EndedAtPosition.Packed()
	onItem := ended("ana", "chat:c", "worklet:t-1", nil)
	both := ended("ana", "chat:a", "worklet:t-1", bob)
	waited := ended("ana", "chat:a", "", nil)
	ended("ana", "chat:d", "worklet:t-2", nil)
	ended("ben", "chat:a", "worklet:t-1", nil)

	got, err := n.reader().EndedSince(t.Context(), executordomain.EndedSinceAsk{Handle: "ana",
		ConversationKey: "chat:a", WorkItem: "worklet:t-1", After: after, Briefed: briefed,
		Except: []string{waited}}, statelog.Freshness{Level: statelog.ReadStale})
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
	got, err := n.reader().EndedSince(t.Context(), executordomain.EndedSinceAsk{Handle: "ana",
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
