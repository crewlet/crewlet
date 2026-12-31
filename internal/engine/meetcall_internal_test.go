package engine

import (
	"context"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/coord/kv/kvtest"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/tracing"
)

// meetCompanyDoc is three agent seats on one node: lead calls, swe and qa are
// called, swe at a cap of two runs, so a seat decided again has room and only
// the record keeps a copy of its start from running.
const meetCompanyDoc = `
name: Nimbus
roles:
  - name: Lead
    handle: lead
  - name: SWE
    handle: swe
    sandbox: {max_concurrent_runs: 2}
  - name: QA
    handle: qa
`

// meetRig is one engine holding swe and qa, its coordinator the one a
// code-enabled company's boot builds, and lead's calling run on its store.
type meetRig struct {
	e  *Engine
	rt *sandboxRuntime
}

func newMeetRig(t *testing.T) *meetRig {
	t.Helper()
	return newMeetRigAt(t, func(*Engine) int { return 0 })
}

// newMeetRigAt is [newMeetRig] with lead's run at the delegation depth depth
// answers for the engine booted.
func newMeetRigAt(t *testing.T, depth func(*Engine) int) *meetRig {
	t.Helper()
	return newMeetRigOf(t, meetCompanyDoc, depth)
}

// newMeetRigOf is [newMeetRigAt] of the company doc, which has lead, swe and qa.
func newMeetRigOf(t *testing.T, doc string, depth func(*Engine) int) *meetRig {
	t.Helper()
	return meetRigOn(t, newDrainRig(t), doc, depth)
}

// meetRigOn is [newMeetRigOf] of the engine r boots.
func meetRigOn(t *testing.T, r *drainRig, doc string, depth func(*Engine) int) *meetRig {
	t.Helper()
	r.doc = doc
	// Every run reads notes, so a run on the work is one a meet joins.
	r.runner.TakesNotes = true
	e := r.start(t)
	waitHeld(t, e, "qa")
	eventually(t, "the pauses and the company's hold to be read", func() bool {
		_, pauses := e.pauseOfHandle("qa")
		_, hold := e.companyHeld()
		return pauses && hold
	})
	rt := e.sandbox.Load()
	run := sandbox.PendingRun{TurnID: "lead-turn", AgentHandle: "lead", Role: "Lead", Harness: "claude-code",
		ConversationKey: "chatlet:c1", DelegationDepth: depth(e), CreatedAt: time.Now().UTC()}
	if _, err := rt.pending.BeginLaunch(t.Context(), run, sandbox.Fence{}); err != nil {
		t.Fatalf("BeginLaunch lead-turn: %v", err)
	}
	return &meetRig{e: e, rt: rt}
}

// call is lead's call of seats, from its run lead-turn.
func (r *meetRig) call(t *testing.T, seats ...meetInvite) meetCalled {
	t.Helper()
	got, err := r.e.callMeet(t.Context(), meetCalling{Turn: "lead-turn", Summary: "the release plan",
		Message: "Can we ship on Friday?", AsksAnswer: true, Seats: seats})
	if err != nil {
		t.Fatalf("callMeet: %v", err)
	}
	return got
}

// reserved is how many of handle's slots are held by a claim.
func (r *meetRig) reserved(handle string) int { return r.rt.coordinator.SeatCount(handle).Reserved }

// participant is handle's place in meet id as the store holds it.
func (r *meetRig) participant(t *testing.T, id uuid.UUID, handle string) meet.Participant {
	t.Helper()
	m := askStore(t, "meet "+id.String(), func(ctx context.Context) (meet.Meet, error) {
		return r.e.meets.Get(ctx, id)
	})
	p, ok := m.Participant(handle)
	if !ok {
		t.Fatalf("%s is not in meet %s", handle, id)
	}
	return p
}

// A CALL STARTS NOTHING WHERE A NEEDED SEAT CANNOT JOIN: qa, paused and
// needed, declines, so swe's claim is given back and no meet is written,
// though swe could have joined.
//
// Mutations: open the meet whatever a needed seat answered, or keep the
// claims of a call that does not go on, and this goes red.
func TestACallStartsNothingWhereANeededSeatCannotJoin(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	qa, err := r.e.seatID("qa")
	if err != nil {
		t.Fatal(err)
	}
	pauseSeat(t, r.e.backends.Fleet, qa, false)
	eventually(t, "qa's pause to be seen", func() bool {
		paused, _ := r.e.pauseOfHandle("qa")
		return paused
	})

	got := r.call(t, meetInvite{Seat: "swe"}, meetInvite{Seat: "qa", Needed: true})
	if got.Meet != nil {
		t.Fatalf("a call whose needed seat declined opened meet %s", got.Meet.ID)
	}
	if len(got.Seats) != 2 || got.Seats[0].State != meet.StateCalled ||
		got.Seats[1] != declined("qa", meet.ReasonPaused) {
		t.Fatalf("the seats answered %+v, want swe claimed and qa declined paused", got.Seats)
	}
	if n := r.reserved("swe"); n != 0 {
		t.Errorf("swe still holds %d claimed slots after a call that did not go on", n)
	}
	if open, err := r.e.meets.OpenFor(t.Context(), "swe"); err != nil || len(open) != 0 {
		t.Errorf("swe takes part in %d meets (%v), want none written", len(open), err)
	}
}

// A CALL PAST THE DEPTH CAP ASKS NO HOLDER: the turns a meet starts are one
// hop past the caller's, held to the cap every turn is, so a caller at it has
// every seat declined `depth` and no slot claimed anywhere.
//
// Mutation: drop the depth guard, and this goes red.
func TestACallPastTheDepthCapAsksNoHolder(t *testing.T) {
	t.Parallel()
	r := newMeetRigAt(t, func(e *Engine) int { return e.Company().Config.TurnEngine.DelegationDepthLimit })

	got := r.call(t, meetInvite{Seat: "swe"}, meetInvite{Seat: "qa"})
	if got.Meet != nil {
		t.Fatalf("a call at the depth cap opened meet %s", got.Meet.ID)
	}
	for _, answer := range got.Seats {
		if answer.State != meet.StateDeclined || answer.Reason != meet.ReasonDepth {
			t.Errorf("%s answered %s %s, want declined depth", answer.Seat, answer.State, answer.Reason)
		}
	}
	if n := r.reserved("swe") + r.reserved("qa"); n != 0 {
		t.Errorf("a call at the depth cap claimed %d slots", n)
	}
}

// A CALL CUT ONCE ITS MEET IS WRITTEN STILL STARTS ITS SEATS: the record names swe
// called, its slot is held for it, and nobody else would start it or say that
// nothing did. The cut lands on the first of the meet's rows, and the feed holds
// the rest of them too.
//
// Mutation: go on under the call's own context, for the rows or for the starts,
// and this goes red.
func TestACallCutOnceItsMeetIsWrittenStillStartsItsSeats(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	ctx, cut := context.WithCancel(t.Context())
	defer cut()
	var said atomic.Bool
	r.e.backends.Queue.AddPublishListener(func(_ context.Context, _ string, ev *events.Event) {
		switch ev.Type {
		case (types.MeetCalled{}).EventType():
			cut()
		case (types.MeetMessageSent{}).EventType():
			said.Store(true)
		}
	})
	got, err := r.e.callMeet(ctx, meetCalling{Turn: "lead-turn", Summary: "the release plan",
		Message: "Can we ship on Friday?", Seats: []meetInvite{{Seat: "swe"}}})
	if err != nil || got.Meet == nil || ctx.Err() == nil || got.Seats[0].State != meet.StateCalled {
		t.Fatalf("the call, cut: %v, was answered %+v, %v; want swe called", ctx.Err(), got, err)
	}
	if !said.Load() {
		t.Error("the feed holds no row of the meet's first message")
	}
	eventually(t, "swe to be recorded joined", func() bool {
		return r.participant(t, got.Meet.ID, "swe").State == meet.StateJoined
	})
}

// A MEET IS FOR WHOMEVER ITS CALLER'S RUN WORKS FOR (ADR-0109), on its record as on the start that wakes the
// colleague it calls: for a stranger where somebody the company doesn't know woke that run, and for the
// caller's own seat where nobody did. A person whose own message woke it comes with no permissions named, so
// as the company holds them once the colleague's turn starts, and one it was handed on for with theirs.
//
// Mutation: open a meet for the caller's seat, whoever woke its run, and the first is the seat's. Name who
// handed the run on, or leave out the permissions that came with it, and the last goes red.
func TestAMeetIsForWhomeverItsCallersRunWorksFor(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	var mu sync.Mutex
	started := map[uuid.UUID]*types.WorkingFor{}
	r.e.backends.Queue.AddPublishListener(func(_ context.Context, _ string, ev *events.Event) {
		if start, ok := events.DataAs[*types.MeetStart](ev); ok && start != nil {
			mu.Lock()
			defer mu.Unlock()
			started[start.MeetID] = start.Message.WorkingFor
		}
	})
	handedOn := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ceo", Grants: &[]iam.Grant{iam.GrantWorklet}}
	for turn, tc := range map[string]struct {
		run   sandbox.PendingRun
		calls string // a seat has room for two of the calls
		want  *types.WorkingFor
	}{
		"for-a-stranger": {sandbox.PendingRun{CeilingKind: authz.CeilingStranger}, "swe",
			&types.WorkingFor{Kind: types.WorkingForStranger}},
		"for-its-seat": {sandbox.PendingRun{CeilingKind: authz.CeilingNone}, "swe", asSeat("lead")},
		"for-a-person": {sandbox.PendingRun{Requester: "ceo", CeilingKind: authz.CeilingRequester}, "qa", forSeat("ceo")},
		"handed-on": {sandbox.PendingRun{Requester: "swe", WorkingFor: handedOn, CeilingKind: authz.CeilingRequester},
			"qa", handedOn},
	} {
		tc.run.TurnID, tc.run.AgentHandle, tc.run.ConversationKey = turn, "lead", "chatlet:"+turn
		r.atWork(t, tc.run)
		got, err := r.e.callMeet(t.Context(), meetCalling{Turn: turn, Summary: "the release plan",
			Message: "Can we ship on Friday?", AsksAnswer: true, Seats: []meetInvite{{Seat: tc.calls, Needed: true}}})
		if err != nil || got.Meet == nil {
			t.Fatalf("%s: the call opened nothing: %+v, %v", turn, got.Seats, err)
		}
		mu.Lock()
		start := started[got.Meet.ID]
		mu.Unlock()
		if !reflect.DeepEqual(got.Meet.WorkingFor, tc.want) || !reflect.DeepEqual(start, tc.want) {
			t.Errorf("%s: the meet is for %+v and starts %s for %+v, want %+v", turn, got.Meet.WorkingFor, tc.calls, start,
				tc.want)
		}
	}
}

// A START THAT COULD NOT BE PUBLISHED GIVES ITS CLAIM BACK: its seat is declined,
// on the record and in what the caller is told, and the slot is free at once
// rather than when the claim lapses. One whose start reached it, whatever the
// publish answered, keeps its place. Neither seat here is in the company by now,
// so neither has a topic to be started on.
//
// Mutation: keep the claim, tell the caller the seat is called, or decline one
// that joined, and this goes red.
func TestAStartThatCouldNotBePublishedGivesItsClaimBack(t *testing.T) {
	t.Parallel()
	ctx, id := t.Context(), uuid.New()
	r := newMeetRig(t)
	caller, err := r.e.callerRun(ctx, "lead-turn")
	if err != nil {
		t.Fatal(err)
	}
	claim, err := r.rt.coordinator.ClaimMeet(t.Context(), sandbox.MeetAsk{Handle: "swe", Conversation: "chatlet:c1", Meet: id})
	if err != nil {
		t.Fatal(err)
	}
	m, _, err := meet.Open(id, meetCallOf(caller, id, "the release plan"), []meet.Participant{
		{Seat: "gone", State: meet.StateCalled}, {Seat: "reached", State: meet.StateCalled}}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := r.e.meets.Create(ctx, m); err != nil {
		t.Fatal(err)
	}
	if _, joined, err := r.e.joinMeetSeat(ctx, id, "reached", meet.HowStarted, "", "run-2"); err != nil || !joined {
		t.Fatalf("joinMeetSeat = %v, %v", joined, err)
	}
	reached := meetSeatAnswer{Seat: "reached", State: meet.StateCalled, Claim: uuid.New()}
	c := standingCall{caller: caller, invites: []meetInvite{{Seat: "gone"}, {Seat: "reached"}},
		asked: []meetAsked{{seats: []string{"gone", "reached"}}}, answers: map[string]meetSeatAnswer{
			"gone": {Seat: "gone", State: meet.StateCalled, Claim: claim}, "reached": reached}}

	r.e.startMeetSeats(ctx, m, c, m.Message(1, "lead", "lead-turn", nil, "Ship it?", false, ""))
	if n := r.reserved("swe"); n != 0 {
		t.Errorf("a start nobody was told of still holds %d slots", n)
	}
	if got := c.called(&m).Seats; !slices.Equal(got, []meetSeatAnswer{declined("gone", meet.ReasonUnavailable), reached}) {
		t.Errorf("the caller is told %+v, want the seat nothing starts declined and the other as it was", got)
	}
	if p := r.participant(t, id, "gone"); p.State != meet.StateDeclined || p.Reason != meet.ReasonUnavailable {
		t.Errorf("the seat nothing starts is %s %s on the record, want declined unavailable", p.State, p.Reason)
	}
	if p := r.participant(t, id, "reached"); p.State != meet.StateJoined {
		t.Errorf("the seat its start reached is %s %s on the record, want still joined", p.State, p.Reason)
	}
}

// A STARTED SEAT JOINS ONCE, AND A COPY OF ITS START STARTS NOTHING: the call
// writes the meet with its first message numbered one and starts swe on its
// control topic; swe's holder records it joined in a started turn, and the
// start taken again, holding a claim it could bind (as a copy whose first claim
// is spent would claim afresh; on another conversation, the meet's being held
// by swe's started turn), finds swe no longer called, gives the claim back and
// leaves the record as it was.
//
// Mutation: take a start whatever the seat's state on the record, and this
// goes red.
func TestAStartedSeatJoinsOnceAndACopyOfItsStartStartsNothing(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	got := r.call(t, meetInvite{Seat: "swe", Needed: true})
	if got.Meet == nil {
		t.Fatalf("the call opened nothing: %+v", got.Seats)
	}
	m := *got.Meet
	if m.Seq != 1 || m.Used != 1 {
		t.Errorf("the meet opened at seq %d, used %d, want its first message numbered one", m.Seq, m.Used)
	}
	var joined meet.Participant
	eventually(t, "swe to be recorded joined", func() bool {
		joined = r.participant(t, m.ID, "swe")
		return joined.State == meet.StateJoined
	})
	if joined.How != meet.HowStarted || joined.TurnID == "" {
		t.Fatalf("swe joined %+v, want in a started turn", joined)
	}

	msg := m.Message(1, "lead", "lead-turn", []string{"swe"}, "Can we ship on Friday?", true, "")
	fresh, err := r.rt.coordinator.ClaimMeet(t.Context(), sandbox.MeetAsk{Handle: "swe", Conversation: "chatlet:c2", Meet: m.ID})
	if err != nil {
		t.Fatalf("swe has no slot for the copy's claim: %v", err)
	}
	start := m.Start(fresh, "swe", msg)
	ev := events.New(start, tracing.TraceOf(t.Context()))
	if res := r.e.takeMeetStart(t.Context(), r.rt, "swe", ev, start); res.Outcome != queue.Ack().Outcome {
		t.Errorf("a copy of the start was answered %+v, want acked", res)
	}
	if release, err := r.rt.coordinator.BindMeetClaim(fresh, "probe"); err == nil {
		release()
		t.Error("a copy of the start kept the claim it carried")
	}
	again := r.participant(t, m.ID, "swe")
	if again.State != joined.State || again.How != joined.How || again.TurnID != joined.TurnID ||
		again.LaunchID != joined.LaunchID || !again.At.Equal(joined.At) {
		t.Errorf("a copy of the start rewrote swe's place: %+v, was %+v", again, joined)
	}
}

// A START WHOSE CLAIM LAPSED DECIDES THE SEAT AGAIN: the claim it names is
// gone from its holder, so the seat is weighed as the call weighed it, and,
// free, claimed afresh and started rather than declined.
//
// Mutation: decline a start whose claim cannot be bound, and this goes red.
func TestAStartWhoseClaimLapsedDecidesTheSeatAgain(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	call := meet.Call{Caller: meet.Caller{Seat: "lead", TurnID: "lead-turn"}, Summary: "the release plan",
		Conversation: "chatlet:c1"}
	epoch, _ := r.e.node.Host().MayStart("swe")
	m, _, err := meet.Open(uuid.New(), call, []meet.Participant{{Seat: "swe", State: meet.StateCalled,
		ClaimedBy: &meet.Claim{Node: "n1", Epoch: epoch}}}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := r.e.meets.Create(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	msg := m.Message(1, "lead", "lead-turn", nil, "Can we ship on Friday?", false, "")
	start := m.Start(uuid.New(), "swe", msg)
	ev := events.New(start, tracing.TraceOf(t.Context()))
	r.e.takeMeetStart(t.Context(), r.rt, "swe", ev, start)
	if p := r.participant(t, m.ID, "swe"); p.State != meet.StateJoined || p.How != meet.HowStarted {
		t.Errorf("swe's lapsed start left it %s %s %s, want joined in a started turn", p.State, p.How, p.Reason)
	}
}

// A SEAT CLAIMED UNDER AN OLDER LEASE IS LOST TO ITS NEXT HOLDER: the claim was
// in the last holder's memory, so the seat is declined `lost` as this node
// takes it; one claimed under the lease this node holds stays called.
//
// Mutation: sweep every called seat, or none, and this goes red.
func TestASeatClaimedUnderAnOlderLeaseIsLostToItsNextHolder(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	epoch, _ := r.e.node.Host().MayStart("swe")
	open := func(claimed int64) uuid.UUID {
		call := meet.Call{Caller: meet.Caller{Seat: "lead", TurnID: "lead-turn"}, Summary: "the release plan"}
		m, _, err := meet.Open(uuid.New(), call, []meet.Participant{{Seat: "swe", State: meet.StateCalled,
			ClaimedBy: &meet.Claim{Node: "n0", Epoch: claimed}}}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if err := r.e.meets.Create(t.Context(), m); err != nil {
			t.Fatal(err)
		}
		return m.ID
	}
	older, current := open(epoch-1), open(epoch)

	r.e.sweepLostMeetStarts(t.Context(), "swe", epoch)
	if p := r.participant(t, older, "swe"); p.State != meet.StateDeclined || p.Reason != meet.ReasonLost {
		t.Errorf("swe claimed under the older lease is %s %s, want declined lost", p.State, p.Reason)
	}
	if p := r.participant(t, current, "swe"); p.State != meet.StateCalled {
		t.Errorf("swe claimed under this node's lease is %s %s, want still called", p.State, p.Reason)
	}

	// ALSO WHERE THE RECORD OF THE LEASES' NUMBERS WAS LOST between the two. Mutation: count on from it alone.
	first, next := kvtest.AcrossALoss(t)
	last := open(first)
	r.e.sweepLostMeetStarts(t.Context(), "swe", next)
	if p := r.participant(t, last, "swe"); p.State != meet.StateDeclined || p.Reason != meet.ReasonLost {
		t.Errorf("swe claimed at %d is %s %s for the holder at %d, want declined lost", first, p.State, p.Reason, next)
	}
}

// A STARTED TURN REFUSED ITS ADMISSION LEAVES THE MEET: swe is recorded joined
// in the turn its start runs, but a turn of swe already holds the meet's
// conversation, so the started turn is refused and swe leaves, saying why,
// rather than staying joined in a turn that never ran.
//
// Mutation: record the leave under the refusal's context, which is nil, and
// this goes red.
func TestAStartedTurnRefusedItsAdmissionLeavesTheMeet(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	_, release, err := r.e.node.AdmitTurn(t.Context(), "swe", "chatlet:c1")
	if err != nil {
		t.Fatalf("the premise: admit swe's turn on the meet's conversation: %v", err)
	}
	t.Cleanup(release)
	if p := r.runsStart(t); p.State != meet.StateLeft || p.Reason != meet.ReasonAtCapacity {
		t.Errorf("swe refused its turn is %s %s, want left at_capacity", p.State, p.Reason)
	}
}

// runsStart is swe's place in a meet of lead's once swe, called and recorded
// joined in the turn run-1, has had that turn run ([meetRig.started]).
func (r *meetRig) runsStart(t *testing.T) meet.Participant {
	t.Helper()
	id, run := r.started(t)
	run()
	return r.participant(t, id, "swe")
}

// started is a meet of lead's with swe, called and recorded joined in the turn run-1,
// and what runs that turn. qa is called too, so the meet is open whichever of the
// others leaves it first: a hold on the company takes lead out as well.
func (r *meetRig) started(t *testing.T) (uuid.UUID, func()) {
	t.Helper()
	return r.startedIn(t, "chatlet:c1")
}

// startedIn is [meetRig.started] of a meet in conversation.
func (r *meetRig) startedIn(t *testing.T, conversation string) (uuid.UUID, func()) {
	t.Helper()
	call := meet.Call{Caller: meet.Caller{Seat: "lead", TurnID: "lead-turn"}, Summary: "the release plan",
		Conversation: conversation}
	m, _, err := meet.Open(uuid.New(), call, []meet.Participant{{Seat: "swe", State: meet.StateCalled},
		{Seat: "qa", State: meet.StateCalled}}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := r.e.meets.Create(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	if _, joined, err := r.e.joinMeetSeat(t.Context(), m.ID, "swe", meet.HowStarted, "", "run-1"); err != nil ||
		!joined {
		t.Fatalf("joinMeetSeat = %v, %v", joined, err)
	}
	start := m.Start(uuid.New(), "swe", m.Message(1, "lead", "lead-turn", nil, "Ship it?", false, ""))
	return m.ID, func() {
		r.e.runMeetStart(t.Context(), "swe", m.ID, m.Conversation, "run-1",
			[]*events.Event{events.New(start, tracing.TraceOf(t.Context()))})
	}
}

// A START OF A SEAT HELD SINCE ITS CALL RUNS NO TURN: a pause or the company's
// hold that lands while the start is on its way finds the seat joined in no meet
// to take it out of, so the start's own turn reads both again before it runs, and
// the seat leaves for the one that holds it. Unheld, the turn runs.
//
// Mutation: run the turn on what the call read, and a turn starts on a paused
// seat.
func TestAStartOfASeatHeldSinceItsCallRunsNoTurn(t *testing.T) {
	t.Parallel()
	for what, tc := range map[string]struct {
		holds func(*testing.T, *meetRig)
		why   meet.Reason
	}{
		"held by nothing":  {holds: func(*testing.T, *meetRig) {}},
		"a person's pause": {func(t *testing.T, r *meetRig) { r.pause(t, "swe") }, meet.ReasonPaused},
		"a hold on the company": {func(t *testing.T, r *meetRig) {
			r.e.adoptCompanyHold(t.Context(), billingHold())
		}, meet.ReasonCompanyHeld},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			r := newMeetRig(t)
			var ran atomic.Bool
			r.e.backends.Queue.AddPublishListener(func(_ context.Context, _ string, ev *events.Event) {
				if start, ok := events.DataAs[*types.AgentTurnStarted](ev); ok && start.TurnID == "run-1" {
					ran.Store(true)
				}
			})
			tc.holds(t, r)
			p := r.runsStart(t)
			if held := tc.why != ""; ran.Load() == held || held && (p.State != meet.StateLeft || p.Reason != tc.why) {
				t.Errorf("swe's turn ran: %v, leaving it %s %q; want %v, for %q", ran.Load(), p.State, p.Reason,
					!held, tc.why)
			}
		})
	}
}
