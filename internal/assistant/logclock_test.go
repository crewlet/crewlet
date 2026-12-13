package assistant_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/evals"
	"github.com/crewlet/crewlet/internal/assistant/proposal"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// parkedOn parks a turn of the rig's person, in a conversation of its own, on
// one proposal of scope at path, approved where approved says, its expiry
// expires from now; it answers the turn.
func parkedOn(t *testing.T, f *assistanttest.Rig, scope wire.ProposalScope, path string,
	approved bool, expires time.Duration) uuid.UUID {

	t.Helper()
	ctx := t.Context()
	conversation, turn, id := uuid.New(), uuid.New(), uuid.New()
	w := assistant.Write{Owner: f.Person.ID, Key: uuid.NewString()}
	f.Store.Seed(f.Person.ID, conversation, "")
	if _, err := f.Store.OpenTurn(ctx, w, assistantdomain.NewTurn{Conversation: conversation,
		Turn: turn, Node: "node-a", Incarnation: "node-a:boot-1"}); err != nil {
		t.Fatal(err)
	}
	if err := f.Store.CreateProposal(ctx, w, assistantdomain.NewProposal{Turn: turn, Proposal: id,
		Tool: "browser_read", Scope: scope, Method: wire.BrowserMethod, Path: path,
		ExpiresAt: fleettime.StoredLapse(f.Clock.Now().Add(expires))}); err != nil {
		t.Fatal(err)
	}
	if approved {
		if err := f.Store.ApproveProposal(ctx, w, id); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Store.ParkTurn(ctx, w, turn, []byte(`[]`), 0); err != nil {
		t.Fatal(err)
	}
	return turn
}

// browserRead is a browser read's path.
const browserRead = wire.BrowserActionPath + string(wire.BrowserRead)

// THE REAPER READS THE ASSISTANT LOG'S CLOCK ONCE PER PASS, whatever the number
// of turns it nominates and closes: that one reading gives the store its
// browser cutoffs and every nominee's Lapsed (ADR-0210). Mutation: read the
// clock per nominee or per proposal and the count grows with the turns.
func TestTheReaperReadsTheLogsClockOncePerPass(t *testing.T) {
	t.Parallel()
	f := assistanttest.NewRig(t, evals.RigOptions{})
	turns := []uuid.UUID{
		parkedOn(t, f, wire.ScopeBrowser, browserRead, true, proposal.TTL),
		parkedOn(t, f, wire.ScopeBrowser, browserRead, true, proposal.TTL),
		parkedOn(t, f, wire.ScopeBrowser, browserRead, true, proposal.TTL),
	}
	f.Clock.Advance(proposal.BrowserClaimWindow + proposal.BrowserLapseGrace + time.Microsecond)
	before := f.Log.Reads()
	closed, err := f.Svc.ReapLapsed(t.Context())
	if err != nil || closed != len(turns) {
		t.Fatalf("the pass closed %d, %v; want %d", closed, err, len(turns))
	}
	if n := f.Log.Reads() - before; n != 1 {
		t.Errorf("one pass over %d nominees read the log's clock %d times, want once", len(turns), n)
	}
}

// AN UNREAD LOG CLOCK NOMINATES NO BROWSER CALL, and the reaper still closes a
// turn whose proposal expired on the fleet's time: the backstop for what the
// log stamped waits for a clock that reads, and nothing stands in for it
// (ADR-0210). Once the clock reads, the browser call's turn is closed too.
// Mutation: read an unread log as passed, or fall back to the node's clock,
// and the browser call's turn is closed while the log is unread.
func TestAnUnreadLogClockLeavesOnlyFleetExpiriesToTheReaper(t *testing.T) {
	t.Parallel()
	f := assistanttest.NewRig(t, evals.RigOptions{})
	browser := parkedOn(t, f, wire.ScopeBrowser, browserRead, true, proposal.TTL)
	server := parkedOn(t, f, wire.ScopeServer, "/operator/act/create_work_item", false, time.Minute)
	f.Clock.Advance(time.Hour)
	f.Log.Fail(errors.New("the stream leader is being elected"))
	if closed, err := f.Svc.ReapLapsed(t.Context()); err != nil || closed != 1 {
		t.Fatalf("on an unread log the pass closed %d, %v; want the expired proposal's turn alone", closed, err)
	}
	row, err := f.Store.Turn(t.Context(), f.Person.ID, server)
	if err != nil || row.State != wire.TurnExpired {
		t.Fatalf("the expired proposal's turn reads %s, %v; want expired", row.State, err)
	}
	if row, err = f.Store.Turn(t.Context(), f.Person.ID, browser); err != nil ||
		row.State != wire.TurnWaitingForApproval {
		t.Fatalf("on an unread log the browser call's turn reads %s, %v; want it still waiting", row.State, err)
	}
	f.Log.Fail(nil)
	if closed, err := f.Svc.ReapLapsed(t.Context()); err != nil || closed != 1 {
		t.Fatalf("once the log read the pass closed %d, %v; want the browser call's turn", closed, err)
	}
}

// A SERVICE ON NO LOG CLOCK IS REFUSED, naming Deps.LogClock: the windows that
// age what the assistant log stamped have no other clock. Mutation: drop it
// from New's required fields and it is not named.
func TestAServiceOnNoLogClockIsRefused(t *testing.T) {
	t.Parallel()
	if _, err := assistant.New(assistant.Deps{}); err == nil || !strings.Contains(err.Error(), "Deps.LogClock") {
		t.Errorf("a service with no log clock answered %v, want a refusal naming Deps.LogClock", err)
	}
}
