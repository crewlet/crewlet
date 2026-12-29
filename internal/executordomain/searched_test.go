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

// allEmails is the sight of a turn that sees every conversation of its agent's emails: what a read of its
// past is asked with where the emails are not what the case is about.
var allEmails = executorkeep.EmailSight{Scope: executorkeep.EmailsAll}

// searched is [executordomain.Reader.Searched]'s answer for a launch of
// conversation: the turns it hands, in its order, and what it cut.
func (n *writeNode) searched(handle, conversation, harness string) ([]string, executordomain.SearchedHeads) {
	n.t.Helper()
	return n.searchedWithin(handle, conversation, harness, executorkeep.SearchedKept{})
}

// searchedWithin is [writeNode.searched] of the sessions kept within kept.
func (n *writeNode) searchedWithin(handle, conversation, harness string,
	kept executorkeep.SearchedKept) ([]string, executordomain.SearchedHeads) {
	n.t.Helper()
	got, err := n.reader().Searched(n.t.Context(), handle, conversation, harness, kept, allEmails, executordomain.SearchedRead())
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
	idle := executorkeep.SearchedKept{Before: middle}
	if got, _ = n.searchedWithin("ana", "chat:launching", "hermes", idle); !slices.Equal(got, []string{twice, long}) {
		t.Errorf("of the sessions that ended by the second's end, the launch is handed %v, want %v", got,
			[]string{twice, long})
	}
	recent := executorkeep.SearchedKept{After: middle}
	if got, _ = n.searchedWithin("ana", "chat:launching", "hermes", recent); !slices.Equal(got, []string{newest}) {
		t.Errorf("of the sessions that ended after the second's end, the launch is handed %v, want %v", got,
			[]string{newest})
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

// A HARNESS THAT SEARCHES ONLY WHAT IS NEW IS HANDED ONLY THAT: a read after an
// instant answers, names cut and counts the conversations kept after it alone,
// one kept at that instant left out. A session is kept once its turn has ended:
// one captured by that instant and ended after it is answered, since no read
// before its end handed it to anybody.
//
// Mutation: drop the statement's instant (the counts move), or the head's; date
// either by the capture alone.
func TestAHarnessSearchesOnlyTheSessionsKeptAfterAnInstant(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	for i := range 3 {
		n.ranOn("ana", "chat:old-"+strconv.Itoa(i), "qwen-code", false)
	}
	_, heads := n.searched("ana", "chat:launching", "qwen-code")
	if len(heads.Sessions) != 3 {
		t.Fatalf("the seat has %d sessions, want 3", len(heads.Sessions))
	}
	last := heads.Sessions[0]
	if last.EndedAt.Equal(last.CapturedAt) {
		t.Fatalf("the log ends a turn at %v, its session captured at %v: want them apart", last.EndedAt, last.CapturedAt)
	}
	ended, err := n.reader().Searched(t.Context(), "ana", "chat:launching", "qwen-code",
		executorkeep.SearchedKept{After: last.CapturedAt}, allEmails,
		executordomain.SearchedRead())
	if err != nil || len(ended.Sessions) != 1 || ended.Sessions[0].Turn != last.Turn {
		t.Errorf("after the capture of a session whose turn ended since, the read answers %+v (%v), want that session",
			ended.Sessions, err)
	}
	after := last.EndedAt
	var kept []string
	for i := range 2*executorkeep.SearchedMaxSessions + 1 {
		kept = append([]string{n.ranOn("ana", "chat:new-"+strconv.Itoa(i), "qwen-code", false)}, kept...)
	}
	got, err := n.reader().Searched(t.Context(), "ana", "chat:launching", "qwen-code",
		executorkeep.SearchedKept{After: after}, allEmails, executordomain.SearchedRead())
	if err != nil {
		t.Fatal(err)
	}
	var turns []string
	for _, s := range got.Sessions {
		turns = append(turns, s.Turn)
	}
	if !slices.Equal(append(turns, got.Cut...), kept[:2*executorkeep.SearchedMaxSessions]) || got.CutUnread != 1 {
		t.Errorf("after %v the read answers %v, cuts %v and %d more; want the newer %v, newest first, and 1",
			after, turns, got.Cut, got.CutUnread, kept)
	}
	late := got.Sessions[0].EndedAt
	if got, err = n.reader().Searched(t.Context(), "ana", "chat:launching", "qwen-code",
		executorkeep.SearchedKept{After: late}, allEmails,
		executordomain.SearchedRead()); err != nil || len(got.Sessions) != 0 || got.CutUnread != 0 {
		t.Errorf("after the newest session the read answers %+v (%v), want none", got, err)
	}
}
