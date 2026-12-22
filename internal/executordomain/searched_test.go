package executordomain_test

import (
	"slices"
	"strconv"
	"testing"

	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/statelog"
)

// ranOn runs one turn of handle's conversation on harness through n's writer:
// a capture of it read off the conversation's head, and, unless running, its
// end, which absorbs what that read handed out and names served as the other
// conversations it served. It returns the turn.
func (n *writeNode) ranOn(handle, conversation, harness string, running bool, served ...string) string {
	n.t.Helper()
	return n.ran(handle, conversation, harness, true, running, served...)
}

// ran is [writeNode.ranOn], its capture absorbing what its read of the head
// handed out only where absorbs: one that absorbs nothing leaves the rows
// before it their sessions.
func (n *writeNode) ran(handle, conversation, harness string, absorbs, running bool, served ...string) string {
	n.t.Helper()
	ctx := n.t.Context()
	turn := newTurnID()
	h, err := n.reader().Head(ctx, handle, conversation, statelog.Freshness{Level: statelog.ReadStale})
	if err != nil {
		n.t.Fatalf("read %s's head of %s: %v", handle, conversation, err)
	}
	c := newCaptureOf(handle, conversation, turn, 1, 1<<20, 64<<20)
	c.Harness, c.HarnessVersion = harness, "0.23.3"
	c.ReadThrough = h.Position
	if absorbs {
		c.Absorbs = h.Absorbs()
	}
	n.recorded(c)
	if running {
		return turn
	}
	if _, err = n.writer.End(ctx, engineCall(), executordomain.NewEnd{Handle: handle, Turn: turn,
		ConversationKey: conversation, Served: served,
		Ending: executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted}}); err != nil {
		n.t.Fatalf("end %s: %v", turn, err)
	}
	return turn
}

// searched is [executordomain.Reader.Searched]'s answer for a launch of
// conversation: the turns it hands, in its order, and what it cut.
func (n *writeNode) searched(handle, conversation, harness string) ([]string, executordomain.SearchedHeads) {
	n.t.Helper()
	return n.searchedWithin(handle, conversation, harness, executorkeep.SearchedEnds{})
}

// searchedWithin is [writeNode.searched] of the sessions ended holds.
func (n *writeNode) searchedWithin(handle, conversation, harness string,
	ended executorkeep.SearchedEnds) ([]string, executordomain.SearchedHeads) {
	n.t.Helper()
	got, err := n.reader().Searched(n.t.Context(), handle, conversation, harness, ended, executordomain.SearchedRead())
	if err != nil {
		n.t.Fatalf("searched: %v", err)
	}
	var turns []string
	for _, s := range got.Sessions {
		turns = append(turns, s.Turn)
	}
	return turns, got
}

// A HARNESS SEARCHES THE SEAT'S OTHER SESSIONS: the heads of its other
// conversations the harness kept, whoever each turn worked for, newest end
// first, each once, at most executorkeep.SearchedMaxSessions; never the
// launching conversation's (nor its served turn heading another), an older
// row, a head moved to another harness, a running turn, or another seat's.
// Past the bound the heads are named cut, and the conversations past those
// counted.
//
// Mutation: drop the statement's harness, ended or launching-conversation
// filter (the count past the cut moves), or the head's harness, launching
// conversation or once-each check; take an older row, order by the oldest
// end, or lift either bound, and a check goes red.
func TestAHarnessSearchesTheSeatsOtherSessions(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")

	n.ranOn("ana", "chat:claude", "claude-code", false)
	n.ranOn("ana", "chat:launching", "hermes", false)
	n.ranOn("ben", "chat:bens", "hermes", false)
	n.ranOn("ana", "chat:served", "hermes", false)
	n.ranOn("ana", "chat:y1", "hermes", false)
	n.ranOn("ana", "chat:y2", "hermes", false)
	n.ranOn("ana", "chat:long", "hermes", false)
	long := n.ranOn("ana", "chat:long", "hermes", false)
	// A HEAD MOVED TO ANOTHER HARNESS, the hermes row before it still naming
	// its session.
	n.ranOn("ana", "chat:moved", "hermes", false)
	n.ran("ana", "chat:moved", "claude-code", false, false)
	// A TURN OF THE LAUNCHING CONVERSATION HEADS chat:served, and ONE TURN
	// HEADS THREE: its own and the two it served.
	n.ranOn("ana", "chat:launching", "hermes", false, "chat:served")
	twice := n.ranOn("ana", "chat:x", "hermes", false, "chat:y1", "chat:y2")
	newest := n.ranOn("ana", "chat:newest", "hermes", false)
	n.ranOn("ana", "chat:running", "hermes", true)

	got, heads := n.searched("ana", "chat:launching", "hermes")
	if want := []string{newest, twice, long}; !slices.Equal(got, want) {
		t.Errorf("the launch searches %v, want the heads of the seat's other hermes conversations %v, "+
			"newest first, each once", got, want)
	}
	if len(heads.Cut) != 0 || heads.CutUnread != 0 {
		t.Errorf("a read within its bound cut %v and %d more", heads.Cut, heads.CutUnread)
	}

	// A HARNESS WITH A USE ONLY FOR SESSIONS THAT ENDED WITHIN A WINDOW is
	// handed those alone, each bound the window's own, however many newer ones
	// there are: past the read's bound of them, the older are still handed.
	// Mutation: apply either bound to nothing, or after the read's own.
	if len(got) != 3 {
		t.FailNow()
	}
	middle := heads.Sessions[1].EndedAt
	idle := executorkeep.SearchedEnds{Before: middle}
	if got, _ = n.searchedWithin("ana", "chat:launching", "hermes", idle); !slices.Equal(got, []string{twice, long}) {
		t.Errorf("of the sessions that ended by the second's end, the launch is handed %v, want %v", got,
			[]string{twice, long})
	}
	recent := executorkeep.SearchedEnds{After: middle}
	if got, _ = n.searchedWithin("ana", "chat:launching", "hermes", recent); !slices.Equal(got, []string{newest, twice}) {
		t.Errorf("of the sessions that ended from the second's end on, the launch is handed %v, want %v", got,
			[]string{newest, twice})
	}

	var more []string
	for i := range 2 * executorkeep.SearchedMaxSessions {
		more = append([]string{n.ranOn("ana", "chat:more-"+strconv.Itoa(i), "hermes", false)}, more...)
	}
	got, heads = n.searched("ana", "chat:launching", "hermes")
	if want := more[:executorkeep.SearchedMaxSessions]; !slices.Equal(got, want) {
		t.Errorf("the launch searches %v, want the %d newest %v", got, executorkeep.SearchedMaxSessions, want)
	}
	idled, idleHeads := n.searchedWithin("ana", "chat:launching", "hermes", idle)
	if !slices.Equal(idled, []string{twice, long}) || len(idleHeads.Cut) != 0 || idleHeads.CutUnread != 0 {
		t.Errorf("with %d newer sessions than it has a use for, a harness is handed %v, cut %v and %d more, want %v",
			len(more), idled, idleHeads.Cut, idleHeads.CutUnread, []string{twice, long})
	}
	if want := more[executorkeep.SearchedMaxSessions:]; !slices.Equal(heads.Cut, want) {
		t.Errorf("the read names %v cut, want the next %d %v", heads.Cut, executorkeep.SearchedMaxSessions, want)
	}
	// chat:newest, chat:x, chat:moved, chat:long, chat:y2, chat:y1 and
	// chat:served: the seat's ended hermes conversations past the named ones.
	if heads.CutUnread != 7 {
		t.Errorf("the read counts %d conversations past the cut, want 7", heads.CutUnread)
	}
}
