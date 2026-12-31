package engine

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/signedask"
	"github.com/crewlet/crewlet/internal/signedask/signedasktest"
	"github.com/crewlet/crewlet/internal/worklet"
)

var meetClaimRing = recordseal.OneKey("k1", "the meet claim cases' fleet key material")

// meetClaimHolder is node-a's answerer as process owner runs it, counting the
// calls it decides: each seat claimed.
func meetClaimHolder(t *testing.T, owner string, decided *atomic.Int32) *meetClaims {
	t.Helper()
	c, err := newMeetClaims(meetClaimRing, owner,
		func(_ context.Context, q meetClaimAsk) (meetClaimReply, error) {
			decided.Add(1)
			var out meetClaimReply
			for _, seat := range q.Seats {
				out.Seats = append(out.Seats, meetSeatAnswer{Seat: seat, State: meet.StateCalled, Claim: uuid.New()})
			}
			return out, nil
		},
		func([]uuid.UUID) int { return 0 }, signedasktest.Uncounted)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// meetClaimOf is a call's claim of "swe" addressed to process owner, sealed.
func meetClaimOf(t *testing.T, c *meetClaims, owner string) (string, []byte) {
	t.Helper()
	q := meetClaimAsk{Version: meetClaimWireVersion, ID: signedask.NewID(),
		Deadline: time.Now().Add(meetClaimAskBudget), Owner: owner, Meet: uuid.New(), CallerTurn: "t1",
		Summary: "the release plan", Seats: []string{"swe"}}
	sealed, err := c.wire.SealRequest(q)
	if err != nil {
		t.Fatal(err)
	}
	return q.ID, sealed
}

// A MEET CLAIM REPLAYED AFTER ITS HOLDER RESTARTS CLAIMS NOTHING: the claim
// names the holder's incarnation, so the process after a restart answers
// nothing and decides nothing; the incarnation it names decides it once, and a
// copy replayed there is refused as taken.
//
// Mutation: admit a claim for any incarnation, and this goes red.
func TestAMeetClaimReplayedAfterItsHolderRestartsClaimsNothing(t *testing.T) {
	t.Parallel()
	var before, after atomic.Int32
	first, restarted := meetClaimHolder(t, "node-a:1", &before), meetClaimHolder(t, "node-a:2", &after)
	id, sealed := meetClaimOf(t, first, "node-a:1")

	if _, err := restarted.answer(t.Context(), sealed); !errors.Is(err, errMeetClaimNotAddressed) {
		t.Errorf("the restarted holder answered with %v, want nothing, the claim not addressed to it", err)
	}
	if after.Load() != 0 {
		t.Error("the restarted holder decided a claim addressed to its earlier incarnation")
	}
	raw, err := first.answer(t.Context(), sealed)
	if err != nil {
		t.Fatalf("the incarnation named did not answer: %v", err)
	}
	reply, why, err := first.wire.OpenReply(raw, id)
	if err != nil || why != "" || len(reply.Seats) != 1 || reply.Seats[0].State != meet.StateCalled {
		t.Fatalf("the incarnation named answered %+v (%v %s), want swe claimed", reply, err, why)
	}
	if _, err := first.answer(t.Context(), sealed); err == nil || before.Load() != 1 {
		t.Errorf("a copy replayed at the incarnation named was answered (%v) after %d decisions, want refused "+
			"after one", err, before.Load())
	}
}

// A HOLDER THAT CANNOT JUDGE A CALL SAYS SO AT ONCE: it answers with nothing said of
// the seats, which the caller reads as it reads silence, or the caller would sit out
// its whole wait, thirty seconds of a run's time where a seat was to decide.
//
// Mutation: hand the queue the error, which answers nothing, and this goes red.
func TestAHolderThatCannotJudgeACallSaysSoAtOnce(t *testing.T) {
	t.Parallel()
	c := meetClaimHolder(t, "node-a:1", new(atomic.Int32))
	c.decide = func(context.Context, meetClaimAsk) (meetClaimReply, error) {
		return meetClaimReply{Seats: []meetSeatAnswer{{Seat: "swe", State: meet.StateCalled}}},
			errors.New("the calling run could not be read")
	}
	id, sealed := meetClaimOf(t, c, "node-a:1")
	raw, err := c.answer(t.Context(), sealed)
	if err != nil {
		t.Fatalf("a holder that cannot judge the call answered with %v, want a reply", err)
	}
	reply, why, err := c.wire.OpenReply(raw, id)
	if err != nil || why != "" || reply.Owner != "node-a:1" || len(reply.Said) != 0 ||
		reply.of("swe") != declined("swe", meet.ReasonUnavailable) {
		t.Errorf("it answered %+v (%v %s), want nothing said of its seat", reply, err, why)
	}
}

// A CLAIM OUTLIVES THE CALLER'S WAIT FOR IT: every holder is asked at once and
// answered within the Ask's budget, and the meet's record and starts are
// written after, so a claim that lapsed inside the Ask would free a slot the
// caller was told of.
func TestAClaimOutlivesTheCallersWaitForIt(t *testing.T) {
	t.Parallel()
	if wait := (meetClaimAsk{}).budget(); sandbox.MeetClaimLife <= 2*wait {
		t.Errorf("a claim lives %s and the caller waits %s for it, then writes and starts: the claim must "+
			"outlive the wait several times over", sandbox.MeetClaimLife, wait)
	}
}

// A STARTED SEAT CONTINUES THE MEET'S CONVERSATION: the caller's where two
// seats can share it, else its Worklet task's, else the meet's own. Never a
// schedule's, which each seat it fans out to works alone, and never an event's
// own fallback.
func TestAStartedSeatContinuesTheCallersConversationElseItsTaskElseTheMeets(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	task := &types.WorkItem{Backend: types.WorkWorklet, ID: "7c1e", Key: "ENG-412"}
	thread, onTask := notify.Namespaced("chatlet", "R1"), worklet.ItemConversation("7c1e")
	daily := notify.ScheduleConversation(types.ScheduleScopeRole, "swe", "daily")
	for name, c := range map[string]struct {
		run  sandbox.PendingRun
		want string
	}{
		"a thread":                {sandbox.PendingRun{ConversationKey: thread, WorkItem: task}, thread},
		"a schedule, on a task":   {sandbox.PendingRun{ConversationKey: daily, WorkItem: task}, onTask},
		"no conversation, a task": {sandbox.PendingRun{WorkItem: task}, onTask},
		"an event's own, a task":  {sandbox.PendingRun{ConversationKey: notify.Fallback("e1"), WorkItem: task}, onTask},
		"another tracker's item": {sandbox.PendingRun{WorkItem: &types.WorkItem{Backend: "desk", ID: "10042"}},
			"meet:" + id.String()},
		"nothing": {sandbox.PendingRun{}, "meet:" + id.String()},
	} {
		if got := meetConversation(c.run, id); got != c.want {
			t.Errorf("%s: the meet's conversation is %q, want %q", name, got, c.want)
		}
	}
}

// A CALLED SEAT JOINS IN ITS RUN ON THE WORK WHOMEVER EACH RUN WORKS FOR, as a
// comment on that work joins the run (ADR-3065): for one person under more or fewer
// of their permissions, or for two people. The call's first message tells the run
// which.
//
// Mutation: keep out a run that works for the caller's requester under another pin
// ([meetHolder.joined]), or read who speaks without the seat a meet's message names
// ([wakeOrigin.outside]), and this goes red.
func TestACalledSeatJoinsInItsRunOnTheWorkWhomeverEachWorksFor(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	waitHeld(t, r.e, "swe")
	under := func(seat string, grants ...iam.Grant) *types.WorkingFor {
		return &types.WorkingFor{Kind: types.WorkingForSeat, Seat: seat, Grants: &grants}
	}
	few, more := under("boss", iam.GrantWorklet), under("boss", iam.GrantWorklet, iam.GrantDoclet)
	const apart = " wrote it for whom this turn works for, under other permissions than this run's."
	for i, tc := range []struct {
		name        string
		caller, run *types.WorkingFor
		says        string
	}{
		{"fewer permissions than the run's", few, more, apart},
		{"more permissions than the run's", more, few, apart},
		{"the run's permissions", few, few, " wrote it for whom this turn works for, under this run's permissions."},
		{"another requester", under("cto", iam.GrantWorklet), few, " wrote it for cto."},
		{"no app, for a stranger", &types.WorkingFor{Kind: types.WorkingForStranger}, few,
			"Lead (lead) wrote it for somebody outside the company."},
		{"no app, for a stranger, of a run for its caller", &types.WorkingFor{Kind: types.WorkingForStranger},
			forSeat("lead"), "Lead (lead) is whom this turn works for, but did not write it for themselves. " +
				"Lead (lead) wrote it for somebody outside the company."},
	} {
		n := strconv.Itoa(i)
		for seat, by := range map[string]*types.WorkingFor{"lead": tc.caller, "swe": tc.run} {
			run := sandbox.PendingRun{TurnID: seat + "-" + n, AgentHandle: seat, Role: seat, Harness: "claude-code",
				ConversationKey: "chatlet:p" + n, WorkingFor: by, CreatedAt: time.Now().UTC()}
			if _, err := r.rt.pending.BeginLaunch(t.Context(), run, sandbox.Fence{}); err != nil {
				t.Fatalf("%s: BeginLaunch %s: %v", tc.name, run.TurnID, err)
			}
		}
		got, err := r.e.callMeet(t.Context(), meetCalling{Turn: "lead-" + n, Summary: "the release plan",
			Message: "Can we ship on Friday?", AsksAnswer: true, Seats: []meetInvite{{Seat: "swe", Needed: true}}})
		if err != nil || got.Meet == nil {
			t.Errorf("a call under %s opened nothing: %+v, %v", tc.name, got.Seats, err)
			continue
		}
		if p := r.participant(t, got.Meet.ID, "swe"); p.State != meet.StateJoined || p.TurnID != "swe-"+n {
			t.Errorf("called under %s, swe takes part as %+v, want joined in its run on the work", tc.name, p)
			continue
		}
		first := meetWakeID(*got.Meet, 1, "swe")
		eventually(t, "the first message under "+tc.name, func() bool {
			return slices.Contains(r.wakesOn(t, "swe-"+n), first)
		})
		for _, w := range r.wakesOf(t, "swe-"+n) {
			if msg := prompts.WakeMessage(w, provenance.NewBoundary(), ""); w.ID == first && !strings.Contains(msg, tc.says) {
				t.Errorf("called under %s, the run is not told %q:\n%s", tc.name, tc.says, msg)
			}
		}
	}
}

// A CALL ASKS EACH SEAT AND RUN ONCE, AND NEVER ITS OWN: a seat or run named
// twice is asked once, needed if either naming needed it; a run of the
// caller's seat is asked beside the seats; the caller's own seat, the calling
// run, an empty name, nobody and more than the colleagues a meet holds are
// refused.
//
// Mutation: dedupe runs by seat alone, or let the calling run through, and
// this goes red.
func TestACallAsksEachSeatOnceAndNeverItsOwn(t *testing.T) {
	t.Parallel()
	caller := sandbox.PendingRun{AgentHandle: "lead", TurnID: "turn-1"}
	got, err := meetInvitesOf(caller, []meetInvite{{Seat: "swe"}, {Seat: " qa "}, {Seat: "swe", Needed: true},
		{Seat: "lead", Run: "turn-2"}, {Seat: "lead", Run: "turn-3"}, {Seat: "lead", Run: "turn-2", Needed: true}})
	if err != nil || len(got) != 4 || got[0] != (meetInvite{Seat: "swe", Needed: true}) ||
		got[1] != (meetInvite{Seat: "qa"}) || got[2] != (meetInvite{Seat: "lead", Run: "turn-2", Needed: true}) ||
		got[3] != (meetInvite{Seat: "lead", Run: "turn-3"}) {
		t.Errorf("the seats asked are %+v (%v), want swe needed, qa, lead/turn-2 needed and lead/turn-3, each "+
			"once", got, err)
	}
	many := make([]meetInvite, meet.MaxColleagues+1)
	for i := range many {
		many[i].Seat = "seat-" + string(rune('a'+i))
	}
	for name, seats := range map[string][]meetInvite{
		"its own seat":                  {{Seat: "swe"}, {Seat: "lead"}},
		"its own run":                   {{Seat: "swe"}, {Seat: "lead", Run: "turn-1"}},
		"a run named as another seat's": {{Seat: "swe", Run: "turn-2"}},
		"an empty one":                  {{Seat: " "}},
		"none":                          nil,
		"too many":                      many,
	} {
		if _, err := meetInvitesOf(caller, seats); err == nil {
			t.Errorf("%s: the call was taken, want refused", name)
		}
	}
}

// A CALL GOES ON ONLY WHERE NO NEEDED SEAT DECLINED AND SOMEBODY CAN JOIN: a
// declined optional seat leaves the rest to meet, a declined needed one stops
// the call, and a call every seat declined starts nothing.
func TestACallGoesOnOnlyWhereNoNeededSeatDeclinedAndSomebodyCanJoin(t *testing.T) {
	t.Parallel()
	invites := []meetInvite{{Seat: "swe", Needed: true}, {Seat: "qa"}}
	answer := func(swe, qa meet.State) map[string]meetSeatAnswer {
		return map[string]meetSeatAnswer{"swe": {Seat: "swe", State: swe}, "qa": {Seat: "qa", State: qa}}
	}
	for name, c := range map[string]struct {
		answers map[string]meetSeatAnswer
		want    bool
	}{
		"both can":                  {answer(meet.StateCalled, meet.StateJoined), true},
		"the optional one declined": {answer(meet.StateJoined, meet.StateDeclined), true},
		"the needed one declined":   {answer(meet.StateDeclined, meet.StateCalled), false},
		"both declined":             {answer(meet.StateDeclined, meet.StateDeclined), false},
	} {
		if got := meetProceeds(invites, c.answers); got != c.want {
			t.Errorf("%s: the call goes on %t, want %t", name, got, c.want)
		}
	}
	if !meetProceeds(invites, map[string]meetSeatAnswer{}) {
		t.Error("a call no guard declined did not go on to ask the holders")
	}
}
