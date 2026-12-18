package executordomain_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/statelog"
)

// ranOn runs one turn of handle's conversation on harness through n's writer:
// a capture of it read off the conversation's head, and its end, which absorbs
// what that read handed out. It returns the turn.
func (n *writeNode) ranOn(handle, conversation, harness string) string {
	n.t.Helper()
	ctx := n.t.Context()
	turn := newTurnID()
	h, err := n.reader().Head(ctx, handle, conversation, statelog.Freshness{Level: statelog.ReadStale})
	if err != nil {
		n.t.Fatalf("read %s's head of %s: %v", handle, conversation, err)
	}
	c := newCaptureOf(handle, conversation, turn, 1, 1<<20, 64<<20)
	c.Harness, c.HarnessVersion = harness, "0.23.3"
	c.ReadThrough, c.Absorbs = h.Position, h.Absorbs()
	n.recorded(c)
	n.completed(handle, turn, conversation)
	return turn
}

// searched is the turns [executordomain.Reader.Searched] answers for a launch
// of conversation, in its order.
func (n *writeNode) searched(handle, conversation, harness string) []string {
	n.t.Helper()
	got, err := n.reader().Searched(n.t.Context(), handle, conversation, harness,
		statelog.Freshness{Level: statelog.ReadStale})
	if err != nil {
		n.t.Fatalf("searched: %v", err)
	}
	var turns []string
	for _, s := range got {
		turns = append(turns, s.Turn)
	}
	return turns
}

// A HARNESS SEARCHES THE SEAT'S OTHER SESSIONS: the heads of the seat's other
// conversations the harness kept, whoever each turn worked for (the log keeps
// no requester to filter by), the newest end first, at most
// executorkeep.SearchedMaxSessions; never the launching conversation's, a
// conversation's older row, another harness's, or another seat's.
//
// Mutation: drop the harness filter, take a conversation's older row in place
// of its head, keep the launching conversation, order by the oldest end, or
// lift the bound, and a check goes red.
func TestAHarnessSearchesTheSeatsOtherSessions(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")

	n.ranOn("ana", "chat:claude", "claude-code")
	n.ranOn("ana", "chat:launching", "hermes")
	n.ranOn("ben", "chat:bens", "hermes")
	n.ranOn("ana", "chat:long", "hermes")
	long := n.ranOn("ana", "chat:long", "hermes")
	older := n.ranOn("ana", "chat:older", "hermes")

	got := n.searched("ana", "chat:launching", "hermes")
	if want := []string{older, long}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("the launch searches %v, want the heads of the seat's other hermes conversations %v, "+
			"newest first", got, want)
	}

	var newest []string
	for i := range executorkeep.SearchedMaxSessions {
		newest = append([]string{n.ranOn("ana", "chat:more-"+strconv.Itoa(i), "hermes")}, newest...)
	}
	if got := n.searched("ana", "chat:launching", "hermes"); strings.Join(got, ",") != strings.Join(newest, ",") {
		t.Errorf("the launch searches %v, want the %d newest %v", got, executorkeep.SearchedMaxSessions, newest)
	}
}
