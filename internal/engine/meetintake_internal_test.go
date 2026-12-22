package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/llmtest"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/signedask/signedasktest"
	"github.com/crewlet/crewlet/internal/tracing"
)

// decidingMeetDoc is [meetCompanyDoc] with swe, whom lead leads, and qa deciding
// what they take on, and dev, which does not.
const decidingMeetDoc = `
name: Nimbus
roles:
  - name: Lead
    handle: lead
    manages: [swe]
  - name: SWE
    handle: swe
    sandbox: {max_concurrent_runs: 4, concurrency: auto}
  - name: Dev
    handle: dev
  - name: QA
    handle: qa
    sandbox: {concurrency: auto}
`

// newDecidingMeetRig is [newMeetRig] of [decidingMeetDoc], its seats deciding on
// model.
func newDecidingMeetRig(t *testing.T, model llm.Provider) *meetRig {
	t.Helper()
	r := newMeetRigOf(t, decidingMeetDoc, func(*Engine) int { return 0 })
	withModels(t, r.e, model)
	return r
}

// works records turn as a working run of handle's seat, for requester.
func (r *meetRig) works(t *testing.T, handle, turn, requester string) {
	t.Helper()
	if _, err := r.rt.pending.BeginLaunch(t.Context(), sandbox.PendingRun{TurnID: turn, AgentHandle: handle,
		Role: handle, Harness: "claude-code", ConversationKey: "chatlet:" + turn, Requester: requester,
		TaskDescription: "the work of " + turn, CreatedAt: time.Now().UTC()}, sandbox.Fence{}); err != nil {
		t.Fatalf("BeginLaunch %s: %v", turn, err)
	}
}

// called is what this node, holding seats, answers lead's call of them, as the
// call itself asks it, its caller meeting nobody without needed.
func (r *meetRig) called(t *testing.T, needed []string, seats ...string) map[string]meetSeatAnswer {
	t.Helper()
	caller, err := r.e.callerRun(t.Context(), "lead-turn")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := r.e.askMeetHolder(t.Context(), caller, meetClaimAsk{Meet: uuid.New(), CallerTurn: "lead-turn",
		Summary: "the release plan", Needed: needed}, meetAsked{seats: seats})
	return got
}

// intakesAsked is each intake put to model, in order.
func intakesAsked(model *llmtest.Script) []llm.Request {
	return slices.DeleteFunc(model.Seen(), func(req llm.Request) bool {
		return !strings.HasPrefix(req.Messages[0].Content, "You decide for one seat")
	})
}

// A CALLED SEAT THAT DECIDES WHAT IT TAKES ON JOINS OR SAYS WHY NOT (ADR-0169).
// While it works, its own word answers the call: `now` claims its slot, and
// either way of staying out declines it for that reason and claims nothing. A
// decision nobody makes joins, and so does a seat with nothing working, which
// is asked nothing, as is every seat of a caller that waits for no decision. No
// slot is held while it decides.
//
// Mutation: claim the slot whatever the seat decides or before it has, decline
// it where the model decided nothing, or ask a seat with no run working, and
// this goes red.
func TestACalledSeatThatDecidesWhatItTakesOnJoinsOrSaysWhyNot(t *testing.T) {
	t.Parallel()
	model := &llmtest.Script{Runs: []llmtest.Run{intakeRun(intakeNow), intakeRun(intakeFinishFirst),
		intakeRun(intakeSaveUsage), {Err: errors.New("the harness failed")}, intakeRun(intakeFinishFirst)}}
	r := newDecidingMeetRig(t, model)
	held := 0
	model.Before = func(string) { held += r.reserved("swe") }
	answered := func(what string, got meetSeatAnswer, asked int, why meet.Reason) {
		t.Helper()
		if held != 0 {
			t.Errorf("%s: %d of swe's slots were held while it decided", what, held)
		}
		if n := len(intakesAsked(model)); n != asked {
			t.Errorf("%s: the seat was asked %d times in all, want %d", what, n, asked)
		}
		if why != "" {
			if got != declined("swe", why) || r.reserved("swe") != 0 {
				t.Errorf("%s: swe answered %+v holding %d slots, want declined %s and none", what, got,
					r.reserved("swe"), why)
			}
			return
		}
		if got.State != meet.StateCalled || r.reserved("swe") != 1 {
			t.Errorf("%s: swe answered %+v holding %d slots, want called with one", what, got, r.reserved("swe"))
		}
		r.rt.coordinator.ReleaseMeetClaim(got.Claim)
	}

	answered("nothing working", r.called(t, nil, "swe")["swe"], 0, "")
	r.works(t, "swe", "t1", "boss")
	answered("now", r.called(t, nil, "swe")["swe"], 1, "")
	answered("finish first", r.called(t, nil, "swe")["swe"], 2, meet.ReasonFinishingWork)
	answered("save usage", r.called(t, nil, "swe")["swe"], 3, meet.ReasonSavingUsage)
	answered("no decision", r.called(t, nil, "swe")["swe"], 4, "")

	// Another node's call, which reaches this one over the claim channel.
	q := meetClaimAsk{Meet: uuid.New(), CallerTurn: "lead-turn", Summary: "the release plan", Seats: []string{"swe"}}
	for _, c := range []struct {
		what    string
		seconds int
		asked   int
		why     meet.Reason
	}{{"a caller that waits for no decision", 0, 4, ""}, {"one that waits", 30, 5, meet.ReasonFinishingWork}} {
		q.DecideSeconds = c.seconds
		got, err := r.e.decideMeetClaim(t.Context(), q)
		if err != nil || len(got) != 1 {
			t.Fatalf("%s: decideMeetClaim = %+v, %v", c.what, got, err)
		}
		answered(c.what, got[0], c.asked, c.why)
	}
}

// A SEAT THAT DOES NOT DECIDE GOES BY ITS ROOM ALONE, though the same call waits
// for one that does: it joins, and nothing is asked of it.
//
// Mutation: ask every seat of a call that waits for a decision, and this goes
// red.
func TestASeatThatDoesNotDecideJoinsOnItsRoomAlone(t *testing.T) {
	t.Parallel()
	model := &llmtest.Script{Runs: []llmtest.Run{intakeRun(intakeFinishFirst), intakeRun(intakeFinishFirst)}}
	r := newDecidingMeetRig(t, model)
	waitHeld(t, r.e, "dev")
	r.works(t, "swe", "t1", "boss")
	r.works(t, "dev", "t2", "boss")
	got := r.called(t, nil, "swe", "dev")
	if got["swe"] != declined("swe", meet.ReasonFinishingWork) || got["dev"].State != meet.StateCalled ||
		len(intakesAsked(model)) != 1 {
		t.Errorf("the seats answered %+v after %d questions, want swe finishing its work, asked, and dev called, unasked",
			got, len(intakesAsked(model)))
	}
}

// A CALL IS PUT TO THE SEAT AS WHAT IT IS: who calls and whether they lead it,
// whom that run works for and on what, whether it meets nobody without the
// seat, what the meet is for in the caller's fence, and what the seat works on.
//
// Mutation: weigh the call as new work, or leave out any of them, and this goes
// red.
func TestACallIsPutToTheSeatAsWhatItIs(t *testing.T) {
	t.Parallel()
	model := &llmtest.Script{Runs: []llmtest.Run{intakeRun(intakeFinishFirst), intakeRun(intakeFinishFirst)}}
	r := newDecidingMeetRig(t, model)
	r.works(t, "swe", "t1", "boss")
	r.works(t, "qa", "t2", "boss")
	caller, err := r.e.callerRun(t.Context(), "lead-turn")
	if err != nil {
		t.Fatal(err)
	}
	caller.Requester, caller.WorkItem = "ceo", &types.WorkItem{Backend: types.WorkWorklet, ID: "7c1e", Key: "ENG-7"}
	q := meetClaimAsk{Meet: uuid.New(), CallerTurn: "lead-turn", Summary: "the release plan", Needed: []string{"swe"}}
	for _, seat := range []string{"swe", "qa"} {
		r.e.askMeetHolder(t.Context(), caller, q, meetAsked{seats: []string{seat}})
	}
	asked := intakesAsked(model)
	if len(asked) != 2 {
		t.Fatalf("the seats were asked %d times, want once each", len(asked))
	}
	for i, want := range [][]string{
		{"lead, an agent who leads the seat, calls the seat to a meet. Its run works for ceo, on work item ENG-7. " +
			"It needs the seat: if the seat stays out, it meets nobody.", "the work of t1",
			"It may hold 4 runs at once, and 1 of them works now."},
		{"lead, an agent in the company, calls the seat to a meet. Its run works for ceo, on work item ENG-7. " +
			"If the seat stays out, it meets whoever else joins.", "the work of t2"},
	} {
		if asked[i].Messages[0].Content != prompts.MeetIntakeSystem {
			t.Errorf("question %d was not put under the contract of a meet's call", i+1)
		}
		msg := asked[i].Messages[len(asked[i].Messages)-1].Content
		for _, want := range append(want, "source=meet_message", "\nthe release plan\n") {
			if !strings.Contains(msg, want) {
				t.Errorf("question %d does not say %q:\n%s", i+1, want, msg)
			}
		}
	}
}

// A CALLED SEAT THAT JOINS IS ANSWERED AS IT STANDS ONCE IT SAID SO, up to
// [meetDecideBudget] after the call reached it: a pause or a hold on the company
// that came meanwhile keeps it out, and a run of its own that took up the work
// joins in place of a second one. It is asked once, and no slot stays claimed.
//
// Mutation: claim on what was read before the seat was asked, and a turn starts
// on a paused seat.
func TestACalledSeatIsAnsweredAsItStandsOnceItDecided(t *testing.T) {
	t.Parallel()
	ctx, now := t.Context(), intakeRun(intakeNow)
	var comes func()
	now.Responses[0].Writing = func() { comes() }
	model := &llmtest.Script{Runs: []llmtest.Run{now, now, now}}
	r := newDecidingMeetRig(t, model)
	r.works(t, "swe", "t1", "boss")
	swe, err := r.e.seatID("swe")
	if err != nil {
		t.Fatal(err)
	}
	for i, tc := range []struct {
		what        string
		comes, ends func()
		want        meetSeatAnswer
	}{
		{"a person's pause", func() {
			r.e.applySeatPause(ctx, coord.SeatPauseUpdate{Seat: swe, Pause: &coord.SeatPause{Seat: swe, By: "jane",
				ByKind: iam.ActorHuman, At: time.Now()}})
		}, func() { r.e.applySeatPause(ctx, coord.SeatPauseUpdate{Seat: swe}) }, declined("swe", meet.ReasonPaused)},
		{"a hold on the company", func() { r.e.adoptCompanyHold(ctx, billingHold()) },
			func() { r.e.adoptCompanyHold(ctx, nil) }, declined("swe", meet.ReasonCompanyHeld)},
		{"a run of the seat on the caller's work", func() {
			if _, err := r.rt.pending.BeginLaunch(ctx, sandbox.PendingRun{TurnID: "t2", AgentHandle: "swe", Role: "swe",
				Harness: "claude-code", ConversationKey: "chatlet:c1", CreatedAt: time.Now().UTC()},
				sandbox.Fence{}); err != nil {
				t.Errorf("BeginLaunch t2: %v", err)
			}
		}, func() {}, meetSeatAnswer{Seat: "swe", State: meet.StateJoined, How: meet.HowRun, TurnID: "t2"}},
	} {
		comes = tc.comes
		got := r.called(t, nil, "swe")["swe"]
		tc.ends()
		got.LaunchID = ""
		if got != tc.want || r.reserved("swe") != 0 {
			t.Errorf("%s: swe answered %+v holding %d slots, want %+v and none", tc.what, got, r.reserved("swe"), tc.want)
		}
		if asked := len(intakesAsked(model)); asked != i+1 {
			t.Errorf("%s: the seat was asked %d times in all, want %d", tc.what, asked, i+1)
		}
	}
}

// together answers nobody until want calls wait at once, or a call's context
// ends.
type together struct {
	llm.Provider
	want    int32
	waiting atomic.Int32
	all     chan struct{}
}

func (p *together) Complete(ctx context.Context, req llm.Request) (*llm.Completion, error) {
	if p.waiting.Add(1) == p.want {
		close(p.all)
	}
	select {
	case <-p.all:
		return p.Provider.Complete(ctx, req)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// CALLED SEATS DECIDE AT ONCE, so a call waits for the slowest of them and never
// for their sum: neither seat here is answered before the other is asked.
//
// Mutation: answer the seats one after another, and both join, their decisions
// cut off.
func TestCalledSeatsDecideAtOnce(t *testing.T) {
	t.Parallel()
	model := &together{want: 2, all: make(chan struct{}), Provider: &llmtest.Script{Runs: []llmtest.Run{
		intakeRun(intakeFinishFirst), intakeRun(intakeFinishFirst)}}}
	r := newDecidingMeetRig(t, model)
	r.works(t, "swe", "t1", "boss")
	r.works(t, "qa", "t2", "boss")
	got, err := r.e.decideMeetClaim(t.Context(), meetClaimAsk{Meet: uuid.New(), CallerTurn: "lead-turn",
		Summary: "the release plan", Seats: []string{"swe", "qa"}, DecideSeconds: int(meetDecideBudget.Seconds())})
	if err != nil {
		t.Fatal(err)
	}
	if want := []meetSeatAnswer{declined("swe", meet.ReasonFinishingWork),
		declined("qa", meet.ReasonFinishingWork)}; !slices.Equal(got, want) {
		t.Errorf("the seats answered %+v, want each its own decision", got)
	}
}

// A CALL WAITS FOR A DECISION ONLY WHERE A SEAT MAKES ONE, AND SAYS SO TO ITS
// HOLDER, with the seats the caller needs. The holder's own reason comes back
// as the seat's, and one this build does not know is read as unavailable, since
// the record takes no other.
//
// Mutation: ask every holder alike, or hand a newer build's reason on as it
// stands, and this goes red.
func TestACallTellsAHolderHowLongItWaitsForADecision(t *testing.T) {
	t.Parallel()
	r := newDecidingMeetRig(t, &llmtest.Script{})
	caller, err := r.e.callerRun(t.Context(), "lead-turn")
	if err != nil {
		t.Fatal(err)
	}
	heard := make(chan meetClaimAsk, 2)
	peer := *r.e.meetClaims
	peer.owner, peer.taken = "node-b:1", peer.wire.Guard(signedasktest.Uncounted)
	peer.decide = func(_ context.Context, q meetClaimAsk) ([]meetSeatAnswer, error) {
		heard <- q
		return []meetSeatAnswer{declined(q.Seats[0], "a_newer_reason"), declined("lead", meet.ReasonSavingUsage)}, nil
	}
	stop, err := r.e.backends.Queue.Serve(t.Context(), topics.HeldMeet, queue.ConcurrentAnswers, peer.answer)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stop(context.WithoutCancel(t.Context())) })

	q := meetClaimAsk{Meet: uuid.New(), CallerTurn: "lead-turn", Summary: "the release plan", Needed: []string{"swe"}}
	for _, c := range []struct {
		seats   []string
		seconds int
	}{{[]string{"swe", "lead"}, int(meetDecideBudget.Seconds())}, {[]string{"lead"}, 0}} {
		got, node := r.e.askMeetHolder(t.Context(), caller, q, meetAsked{owner: "node-b:1", seats: c.seats})
		if node != "node-b" || len(got) != len(c.seats) {
			t.Fatalf("%v: node %q answered %+v", c.seats, node, got)
		}
		if h := <-heard; h.DecideSeconds != c.seconds || !slices.Equal(h.Needed, q.Needed) ||
			!slices.Equal(h.Seats, c.seats) {
			t.Errorf("%v: the holder was asked %+v, want %d s for a decision and whom the caller needs", c.seats, h,
				c.seconds)
		}
		if first := got[c.seats[0]]; len(c.seats) == 2 && (first != declined("swe", meet.ReasonUnavailable) ||
			got["lead"] != declined("lead", meet.ReasonSavingUsage)) {
			t.Errorf("the seats are answered %+v, want the unknown reason unavailable and the known one kept", got)
		}
	}
}

// A SEAT THAT SAID IT JOINS IS NOT ASKED AGAIN: a start whose claim lapsed on its
// way, and a later message no run of the seat was there to take, go by the
// seat's room alone, whatever it would decide now.
//
// Mutation: put the start or the later message to the seat, and it stays out of
// a meet its caller was told it joins.
func TestASeatThatSaidItJoinsIsNotAskedAgain(t *testing.T) {
	t.Parallel()
	model := &llmtest.Script{Runs: []llmtest.Run{intakeRun(intakeFinishFirst), intakeRun(intakeFinishFirst)}}
	r := newDecidingMeetRig(t, model)
	r.works(t, "swe", "t1", "boss")
	epoch, _ := r.e.node.Host().MayStart("swe")
	m, _, err := meet.Open(uuid.New(), meet.Call{Caller: meet.Caller{Seat: "lead", TurnID: "lead-turn"},
		Summary: "the release plan", Conversation: "chatlet:c1"}, []meet.Participant{{Seat: "swe",
		State: meet.StateCalled, ClaimedBy: &meet.Claim{Node: "n1", Epoch: epoch}}}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := r.e.meets.Create(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	if v := r.e.meetRoom(t.Context(), m, r.e.conditionsFor(nil)("swe"), "swe"); v.act != meetStart {
		t.Errorf("a later message of the meet was decided %+v, want its turn started", v)
	}
	start := m.Start(uuid.New(), "swe", m.Message(1, "lead", "lead-turn", nil, "Can we ship on Friday?", false, false))
	r.e.takeMeetStart(t.Context(), r.rt, "swe", events.New(start, tracing.TraceOf(t.Context())), start)
	if p := r.participant(t, m.ID, "swe"); p.How != meet.HowStarted {
		t.Errorf("swe's lapsed start left it %s %s %s, want joined in a started turn", p.State, p.How, p.Reason)
	}
	if asked := intakesAsked(model); len(asked) != 0 {
		t.Errorf("the seat was asked %d times about a meet it is in", len(asked))
	}
}

// A SEAT IS ASKED ABOUT CALLS AND NEW WORK ON ONE COUNT: past the most it is asked
// beside the same runs, a call is declined unasked, and a change of its runs
// starts the count again.
//
// Mutation: ask of every call, and a caller that calls in a loop spends the
// seat's usage on questions.
func TestACallPastTheMostASeatIsAskedIsDeclinedUnasked(t *testing.T) {
	t.Parallel()
	model := &llmtest.Script{Runs: []llmtest.Run{intakeRun(intakeSaveUsage)}}
	r := newDecidingMeetRig(t, model)
	r.works(t, "swe", "t1", "boss")
	for range maxIntakeAsks {
		if !r.e.intakes.asks("swe", []string{"t1"}) {
			t.Fatal("the premise: the seat's decisions ran out early")
		}
	}
	if got := r.called(t, nil, "swe")["swe"]; got != declined("swe", meet.ReasonFinishingWork) ||
		len(intakesAsked(model)) != 0 {
		t.Errorf("past %d decisions swe answered %+v after %d questions, want finishing its work, unasked",
			maxIntakeAsks, got, len(intakesAsked(model)))
	}
	r.works(t, "swe", "t2", "boss")
	if got := r.called(t, nil, "swe")["swe"]; got != declined("swe", meet.ReasonSavingUsage) ||
		len(intakesAsked(model)) != 1 {
		t.Errorf("once its runs changed swe answered %+v after %d questions, want its own word again", got,
			len(intakesAsked(model)))
	}
}
