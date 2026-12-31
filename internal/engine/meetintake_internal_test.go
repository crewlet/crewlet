package engine

import (
	"cmp"
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/llmtest"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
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
    sandbox: {max_concurrent_runs: 2, concurrency: auto}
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

// ends finishes turn's run, as its collection does.
func (r *meetRig) ends(t *testing.T, turn string) {
	t.Helper()
	run, decided, err := r.rt.pending.DecideEnding(t.Context(), turn, sandbox.Decision{
		License: sandbox.License{WhileIn: sandbox.Active, Launch: sandbox.EveryLaunch}})
	if err != nil || !decided {
		t.Errorf("decide %s's ending: %v, %v", turn, decided, err)
		return
	}
	if _, finished, err := r.rt.pending.Finish(t.Context(), turn, run.Ending.ID); err != nil || !finished {
		t.Errorf("finish %s: %v, %v", turn, finished, err)
	}
}

// pause has a person pause handle's seat, on this node's copy.
func (r *meetRig) pause(t *testing.T, handle string) {
	t.Helper()
	seat, err := r.e.seatID(handle)
	if err != nil {
		t.Fatal(err)
	}
	r.e.applySeatPause(t.Context(), coord.SeatPauseUpdate{Seat: seat, Pause: &coord.SeatPause{Seat: seat, By: "jane",
		ByKind: iam.ActorHuman, At: time.Now()}})
}

// resume has them resume it.
func (r *meetRig) resume(t *testing.T, handle string) {
	t.Helper()
	seat, err := r.e.seatID(handle)
	if err != nil {
		t.Fatal(err)
	}
	r.e.applySeatPause(t.Context(), coord.SeatPauseUpdate{Seat: seat})
}

// sets publishes the company with handle's seat's concurrency set to.
func (r *meetRig) sets(handle string, to org.RunConcurrency) {
	r.publishes(handle, func(box *org.RoleSandbox) { box.Concurrency = to })
}

// publishes the company with handle's seat's sandbox block as with leaves it.
func (r *meetRig) publishes(handle string, with func(*org.RoleSandbox)) {
	c := *r.e.Company()
	chart := *c.Org
	chart.Roles = slices.Clone(chart.Roles)
	i := slices.Index(chart.Roles, c.Org.AgentSeatByHandle(handle))
	seat := *chart.Roles[i]
	box := *seat.Sandbox
	with(&box)
	seat.Sandbox = &box
	chart.Roles[i], c.Org = &seat, &chart
	r.e.epoch.current.Store(&c)
}

// answers is what lead's call of seats is answered, its meet not yet written, with
// each seat that is to start a turn claimed; the call meets nobody without needed.
func (r *meetRig) answers(t *testing.T, needed []string, seats ...string) map[string]meetSeatAnswer {
	t.Helper()
	in := meetCalling{Turn: "lead-turn", Summary: "the release plan", Message: "Can we ship on Friday?"}
	for _, seat := range seats {
		in.Seats = append(in.Seats, meetInvite{Seat: seat, Needed: slices.Contains(needed, seat)})
	}
	c, _, err := r.e.claimedCall(context.WithValue(t.Context(), byTheCall{}, true), uuid.New(), in)
	if err != nil {
		t.Fatalf("lead's call of %v: %v", seats, err)
	}
	return c.answers
}

// byTheCall marks the context of a call of [meetRig.answers].
type byTheCall struct{}

// onceAsked has meanwhile happen as the next call is read again, every seat it
// asked having answered.
func (r *meetRig) onceAsked(meanwhile func()) {
	r.e.sandbox.Store(&sandboxRuntime{pending: &readAgain{PendingStore: r.rt.pending, meanwhile: meanwhile},
		coordinator: r.rt.coordinator})
}

// readAgain is a run store that has meanwhile happen before the second read a call
// makes of its own run.
type readAgain struct {
	sandbox.PendingStore
	meanwhile func()
	reads     int
}

func (s *readAgain) Get(ctx context.Context, turn string) (sandbox.PendingRun, bool, error) {
	if ctx.Value(byTheCall{}) != nil && turn == "lead-turn" {
		if s.reads++; s.reads == 2 {
			s.meanwhile()
		}
	}
	return s.PendingStore.Get(ctx, turn)
}

// intakesAsked is each intake of a call put to model, in order, known by how its contract
// opens: read off the contract, or a test that wants none asked would pass once it is reworded.
func intakesAsked(model *llmtest.Script) []llm.Request {
	opening, _, _ := strings.Cut(prompts.Intake{Meet: &prompts.IntakeMeet{}}.Contract(), ".")
	return slices.DeleteFunc(model.Seen(), func(req llm.Request) bool {
		return !strings.HasPrefix(req.Messages[0].Content, opening+".")
	})
}

// A CALLED SEAT THAT DECIDES WHAT IT TAKES ON JOINS OR SAYS WHY NOT (ADR-0169).
// While it works, its own word answers the call: `now` has a slot claimed for it,
// and either way of staying out declines it for that reason, with none. A decision
// nobody makes joins while another run is within the seat's number, two where it names
// none, past which nobody can tell; and a seat with nothing working joins, asked
// nothing.
//
// Mutation: call a seat that decided to stay out, decline one within its number where
// the model decided nothing, call one past two that names none, or ask one with no run
// working, and this goes red.
func TestACalledSeatThatDecidesWhatItTakesOnJoinsOrSaysWhyNot(t *testing.T) {
	t.Parallel()
	failed := llmtest.Run{Err: errors.New("the harness failed")}
	model := &llmtest.Script{Runs: []llmtest.Run{intakeRun(intakeNow), intakeRun(intakeFinishFirst),
		intakeRun(intakeSaveUsage), failed, failed, failed}}
	r := newDecidingMeetRig(t, model)
	for i, c := range []struct {
		what string
		why  meet.Reason
	}{{"nothing working", ""}, {"now", ""}, {"finish first", meet.ReasonFinishingWork},
		{"save usage", meet.ReasonSavingUsage}, {"no decision", ""}, {"no decision beside two of four", ""},
		{"no decision beside two, held to no number", meet.ReasonUnavailable}} {
		switch i {
		case 1:
			r.works(t, "swe", "t1", "boss")
		case 5:
			r.works(t, "swe", "t2", "boss")
		case 6:
			r.publishes("swe", func(box *org.RoleSandbox) { box.MaxConcurrentRuns = nil })
		}
		got := r.answers(t, nil, "swe")["swe"]
		if n := len(intakesAsked(model)); n != i {
			t.Errorf("%s: the seat was asked %d times in all, want %d", c.what, n, i)
		}
		switch held := r.reserved("swe"); {
		case c.why != "" && (got != declined("swe", c.why) || held != 0):
			t.Errorf("%s: swe answered %+v holding %d slots, want declined %s and none", c.what, got, held, c.why)
		case c.why == "" && (got.State != meet.StateCalled || held != 1):
			t.Errorf("%s: swe answered %+v holding %d slots, want called with one", c.what, got, held)
		}
		r.rt.coordinator.ReleaseMeetClaim(got.Claim)
	}
}

// NO SLOT OF ANY CALLED SEAT IS HELD WHILE ONE DECIDES, whether it decides itself
// or not: a claim keeps a slot and a conversation from other work, and the call
// may not go on. So what comes meanwhile counts for every seat of it: dev,
// which decides nothing, is paused while swe decides, and is answered so.
//
// Mutation: claim any seat's slot before every decision is in, and this goes red.
func TestNoSlotIsHeldWhileACalledSeatDecides(t *testing.T) {
	t.Parallel()
	now := intakeRun(intakeNow)
	model := &llmtest.Script{Runs: []llmtest.Run{now}}
	r := newDecidingMeetRig(t, model)
	waitHeld(t, r.e, "dev")
	held := -1
	now.Responses[0].Writing = func() {
		held = r.reserved("swe") + r.reserved("dev")
		r.pause(t, "dev")
	}
	r.works(t, "swe", "t1", "boss")
	got := r.answers(t, nil, "swe", "dev")
	if held != 0 {
		t.Errorf("%d slots were held as swe decided, want none", held)
	}
	if got["swe"].State != meet.StateCalled || r.reserved("swe") != 1 {
		t.Errorf("swe answered %+v holding %d slots, want called with one", got["swe"], r.reserved("swe"))
	}
	if got["dev"] != declined("dev", meet.ReasonPaused) || r.reserved("dev") != 0 {
		t.Errorf("dev, paused as swe decided, answered %+v holding %d slots, want declined paused and none",
			got["dev"], r.reserved("dev"))
	}
}

// A CALL WHOSE RUN ENDED WHILE A SEAT DECIDED STARTS NOTHING: nobody is left to
// meet, so the call is refused as one from an ended run is, with no slot claimed
// and no meet written, whichever node holds the seat.
//
// Mutation: go on with the row read before the seats were asked, or answer a
// holder's call for a run that is ending, and this goes red.
func TestACallWhoseRunEndedWhileASeatDecidedStartsNothing(t *testing.T) {
	t.Parallel()
	now := intakeRun(intakeNow)
	model := &llmtest.Script{Runs: []llmtest.Run{now}}
	r := newDecidingMeetRig(t, model)
	now.Responses[0].Writing = func() {
		if _, decided, err := r.rt.pending.DecideEnding(t.Context(), "lead-turn", sandbox.Decision{
			License: sandbox.License{WhileIn: sandbox.Active, Launch: sandbox.EveryLaunch}}); err != nil || !decided {
			t.Errorf("decide lead-turn's ending: %v, %v", decided, err)
		}
	}
	r.works(t, "swe", "t1", "boss")
	got, err := r.e.callMeet(t.Context(), meetCalling{Turn: "lead-turn", Summary: "the release plan",
		Message: "Can we ship on Friday?", Seats: []meetInvite{{Seat: "swe"}, {Seat: "qa"}}})
	if err == nil || got.Meet != nil || len(intakesAsked(model)) != 1 {
		t.Errorf("the ended run's call was answered %+v, %v after %d questions, want it refused after one", got, err,
			len(intakesAsked(model)))
	}
	if answers, err := r.e.decideMeetClaim(t.Context(), meetClaimAsk{Meet: uuid.New(), CallerTurn: "lead-turn",
		Seats: []string{"swe"}}); err == nil {
		t.Errorf("a holder answered an ended run's call %+v, want it refused", answers)
	}
	if n := r.reserved("swe") + r.reserved("qa"); n != 0 {
		t.Errorf("an ended run's call holds %d slots", n)
	}
	if open, err := r.e.meets.OpenFor(t.Context(), "qa"); err != nil || len(open) != 0 {
		t.Errorf("qa takes part in %d meets (%v), want none written", len(open), err)
	}
}

// panicking is a model whose calls panic, counted.
type panicking struct {
	llm.Provider
	asked *atomic.Int32
}

func (p panicking) Complete(context.Context, llm.Request) (*llm.Completion, error) {
	p.asked.Add(1)
	panic("the harness's reader hit a defect")
}

// A DECISION THAT PANICS ENDS NOTHING ELSE: a node with no broker asks its seats on
// goroutines of the call's own, which no guard of its caller's covers, so a defect
// there would end the node. The seat decided nothing.
//
// Mutation: drop [atOnce]'s guard, and the test binary dies.
func TestADecisionThatPanicsEndsNothingElse(t *testing.T) {
	t.Parallel()
	var asked atomic.Int32
	r := newDecidingMeetRig(t, panicking{Provider: &llmtest.Script{}, asked: &asked})
	r.works(t, "swe", "t1", "boss")
	caller, err := r.e.callerRun(t.Context(), "lead-turn")
	if err != nil {
		t.Fatal(err)
	}
	got := r.e.askMeetHolders(t.Context(), caller, meetClaimAsk{Meet: uuid.New(), CallerTurn: "lead-turn",
		DecideSeconds: int(meetDecideBudget.Seconds())}, []meetAsked{{seats: []string{"swe"}}})
	if len(got) != 1 || len(got[0].Said) != 0 || asked.Load() != 1 {
		t.Errorf("a seat whose decision panicked was answered %+v after %d questions, want nothing said after one", got,
			asked.Load())
	}
}

// A SEAT THAT DOES NOT DECIDE GOES BY ITS ROOM ALONE, though the same call waits
// for one that does: it joins, and nothing is asked of it, by this node's call or
// by one from a node that still takes it to decide.
//
// Mutation: put a call to whichever seat it names, and this goes red.
func TestASeatThatDoesNotDecideJoinsOnItsRoomAlone(t *testing.T) {
	t.Parallel()
	model := &llmtest.Script{Runs: []llmtest.Run{intakeRun(intakeFinishFirst), intakeRun(intakeFinishFirst)}}
	r := newDecidingMeetRig(t, model)
	waitHeld(t, r.e, "dev")
	r.works(t, "swe", "t1", "boss")
	r.works(t, "dev", "t2", "boss")
	got := r.answers(t, nil, "swe", "dev")
	if got["swe"] != declined("swe", meet.ReasonFinishingWork) || got["dev"].State != meet.StateCalled ||
		len(intakesAsked(model)) != 1 {
		t.Errorf("the seats answered %+v after %d questions, want swe finishing its work, asked, and dev called, unasked",
			got, len(intakesAsked(model)))
	}
	out, err := r.e.decideMeetClaim(t.Context(), meetClaimAsk{Meet: uuid.New(), CallerTurn: "lead-turn",
		Seats: []string{"swe", "dev"}, DecideSeconds: int(meetDecideBudget.Seconds())})
	want := meetClaimReply{Said: []meetSaid{{Seat: "swe", Why: meet.ReasonFinishingWork,
		Beside: []string{"t1"}}}}
	if err != nil || !reflect.DeepEqual(out, want) || len(intakesAsked(model)) != 2 {
		t.Errorf("asked what they say, this node answered %+v, %v after %d questions, want swe alone, asked once more",
			out, err, len(intakesAsked(model)))
	}
}

// A QUESTION IS ANSWERED IN WHAT ITS CALLER STILL WAITS: its time runs from its
// arrival, which a wait for a free slot may have spent, and no model is then asked
// for a caller who has gone on.
//
// Mutation: count it from when the question is taken up, and a model is asked.
func TestAQuestionIsAnsweredInWhatItsCallerStillWaits(t *testing.T) {
	t.Parallel()
	model := &llmtest.Script{Runs: []llmtest.Run{intakeRun(intakeFinishFirst)}}
	r := newDecidingMeetRig(t, model)
	r.works(t, "swe", "t1", "boss")
	out, err := r.e.decideMeetClaim(queue.Arriving(t.Context(), time.Now().Add(-meetDecideBudget)),
		meetClaimAsk{Meet: uuid.New(), CallerTurn: "lead-turn", Seats: []string{"swe"},
			DecideSeconds: int(meetDecideBudget.Seconds())})
	if asked := len(intakesAsked(model)); err != nil || len(out.Said) != 0 || asked != 0 {
		t.Errorf("a question whose caller has gone on was answered %+v, %v after %d of the model, want nothing after none",
			out, err, asked)
	}
}

// A SEAT SOMETHING ELSE SETTLES IS NOT ASKED: a paused one stays out whatever it
// would decide, and one with a run on the caller's work joins in that run, which
// leaves it nothing new to take on.
//
// Mutation: ask every seat that decides, and its usage goes on an answer nobody
// reads.
func TestASeatSomethingElseSettlesIsNotAsked(t *testing.T) {
	t.Parallel()
	model := &llmtest.Script{Runs: []llmtest.Run{intakeRun(intakeFinishFirst), intakeRun(intakeFinishFirst)}}
	r := newDecidingMeetRig(t, model)
	r.works(t, "swe", "t1", "boss")
	r.works(t, "qa", "c1", "boss")
	r.pause(t, "swe")
	got := r.answers(t, nil, "swe", "qa")
	if got["swe"] != declined("swe", meet.ReasonPaused) || got["qa"].State != meet.StateJoined || got["qa"].TurnID != "c1" {
		t.Errorf("the seats answered %+v, want swe paused and qa joined in its run on the work", got)
	}
	if asked := len(intakesAsked(model)); asked != 0 {
		t.Errorf("seats already settled were asked %d times", asked)
	}
}

// A CALL IS PUT TO THE SEAT AS WHAT IT IS: who calls and whether they lead it,
// whom that run works for, never whoever handed it the work, and on what, whether
// it meets nobody without the seat, what the meet is for in the caller's fence,
// redacted as its record will hold it, and what the seat works on, with each run that
// may join by its name and one whose ending is decided by none.
//
// Mutation: weigh the call as new work, leave out any of them, name dev as whom the
// caller works for, or offer the call to a run that takes no more in, and this goes red.
func TestACallIsPutToTheSeatAsWhatItIs(t *testing.T) {
	t.Parallel()
	model := &llmtest.Script{Runs: []llmtest.Run{intakeRun(intakeFinishFirst), intakeRun(intakeFinishFirst)}}
	r := newDecidingMeetRig(t, model)
	r.works(t, "swe", "t1", "boss")
	r.works(t, "qa", "t2", "boss")
	r.works(t, "qa", "t3", "boss")
	if _, decided, err := r.rt.pending.DecideEnding(t.Context(), "t3", sandbox.Decision{License: sandbox.License{
		WhileIn: sandbox.Active, Launch: sandbox.EveryLaunch}}); err != nil || !decided {
		t.Fatalf("decide t3's ending: %v, %v", decided, err)
	}
	if _, err := r.rt.pending.BeginLaunch(t.Context(), sandbox.PendingRun{TurnID: "lead-item", AgentHandle: "lead",
		Role: "Lead", Harness: "claude-code", ConversationKey: "chatlet:c9", Requester: "dev",
		WorkingFor: forSeat("ceo"), CreatedAt: time.Now().UTC(),
		WorkItem: &types.WorkItem{Backend: types.WorkWorklet, ID: "7c1e", Key: "ENG-7"}}, sandbox.Fence{}); err != nil {
		t.Fatalf("BeginLaunch lead-item: %v", err)
	}
	secret := "ghp_" + strings.Repeat("a1B2", 9)
	if _, _, err := r.e.claimedCall(t.Context(), uuid.New(), meetCalling{Turn: "lead-item",
		Summary: " the release plan " + secret, Message: "Can we ship on Friday?",
		Seats: []meetInvite{{Seat: "swe", Needed: true}, {Seat: "qa"}}}); err != nil {
		t.Fatalf("lead's call: %v", err)
	}
	asked := intakesAsked(model)
	if len(asked) != 2 {
		t.Fatalf("the seats were asked %d times, want once each", len(asked))
	}
	for _, want := range [][]string{
		{"the work of t1", "lead, an agent who leads the seat, calls the seat to a meet. Its run works for ceo, on work " +
			"item ENG-7. It needs the seat: if the seat stays out, it meets nobody.",
			"It may hold 4 runs at once, and 1 of them works now."},
		{"the work of t2", "lead, an agent in the company, calls the seat to a meet. Its run works for ceo, on work item " +
			"ENG-7. If the seat stays out, it meets whoever else joins.", "\n- A run started ", "the work of t3"},
	} {
		i := slices.IndexFunc(asked, func(req llm.Request) bool {
			return strings.Contains(req.Messages[len(req.Messages)-1].Content, want[0])
		})
		if i < 0 {
			t.Errorf("no question says %q", want[0])
			continue
		}
		if contract := (prompts.Intake{Meet: &prompts.IntakeMeet{}, Runs: []prompts.IntakeRun{{
			Name: prompts.IntakeRunName(0)}}}).Contract(); asked[i].Messages[0].Content != contract {
			t.Errorf("the question on %q was not put under the contract of a meet's call its run may join:\n%s", want[0],
				asked[i].Messages[0].Content)
		}
		msg := asked[i].Messages[len(asked[i].Messages)-1].Content
		for _, want := range append(want, "- run_1, a run started ", "source=meet_message", "\nthe release plan ") {
			if !strings.Contains(msg, want) {
				t.Errorf("the question does not say %q:\n%s", want, msg)
			}
		}
		if strings.Contains(msg, secret) {
			t.Errorf("the question holds the title's secret:\n%s", msg)
		}
	}
}

// A CALL A SEAT SAYS A RUN OF ITS IS ON JOINS THAT RUN, as a run the engine finds on
// the caller's work does, named as the session the seat is met in where it is in another
// conversation, and none starts beside it. Where that run takes no message
// now, the seat is busy on the work. Where it has ended as the call is claimed, the
// seat, which never said a new one starts, stays out while another run it decided
// beside works, and goes by its room once none does; and a revision that left it no
// choice ends its word.
//
// Mutation: claim a slot for the call, join whichever run works, start a run beside the
// rest once the one it named has ended, or hold a seat set back to `fixed` to its word,
// and this goes red.
func TestACallASeatGivesToARunOfItsJoinsThatRun(t *testing.T) {
	t.Parallel()
	joined := meetSeatAnswer{Seat: "swe", State: meet.StateJoined, How: meet.HowRun, TurnID: "t2", Session: "t2"}
	called := meetSeatAnswer{Seat: "swe", State: meet.StateCalled}
	for name, tc := range map[string]struct {
		harness string
		since   func(*testing.T, *meetRig)
		want    meetSeatAnswer
		held    int
	}{
		"it works":            {want: joined},
		"it takes no message": {harness: "reads-no-notes", want: declined("swe", meet.ReasonBusyOnWork)},
		"it has ended, and another works": {since: func(t *testing.T, r *meetRig) { r.ends(t, "t2") },
			want: declined("swe", meet.ReasonUnavailable)},
		"both have ended": {since: func(t *testing.T, r *meetRig) { r.ends(t, "t2"); r.ends(t, "t1") },
			want: called, held: 1},
		"the seat no longer decides": {since: func(_ *testing.T, r *meetRig) { r.sets("swe", org.ConcurrencyFixed) },
			want: called, held: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			model := &llmtest.Script{Runs: []llmtest.Run{intakeRun("run_2")}}
			r := newDecidingMeetRig(t, model)
			r.works(t, "swe", "t1", "boss")
			if _, err := r.rt.pending.BeginLaunch(t.Context(), sandbox.PendingRun{TurnID: "t2", AgentHandle: "swe",
				Role: "swe", Harness: cmp.Or(tc.harness, "claude-code"), ConversationKey: "chatlet:t2", Requester: "boss",
				TaskDescription: "the work of t2", CreatedAt: time.Now().UTC().Add(time.Second)}, sandbox.Fence{}); err != nil {
				t.Fatalf("BeginLaunch t2: %v", err)
			}
			if tc.since != nil {
				r.onceAsked(func() { tc.since(t, r) })
			}
			got := r.answers(t, nil, "swe")["swe"]
			got.LaunchID, got.Claim, got.Epoch = "", uuid.Nil, 0
			if asked := len(intakesAsked(model)); got != tc.want || r.reserved("swe") != tc.held || asked != 1 {
				t.Errorf("swe answered %+v holding %d slots after %d questions, want %+v holding %d after one", got,
					r.reserved("swe"), asked, tc.want, tc.held)
			}
		})
	}

	r := newDecidingMeetRig(t, &llmtest.Script{Runs: []llmtest.Run{intakeRun("run_1")}})
	r.works(t, "swe", "t1", "boss")
	got := r.call(t, meetInvite{Seat: "swe", Needed: true})
	if got.Meet == nil {
		t.Fatalf("a call a run of the seat joins opened no meet: %+v", got.Seats)
	}
	if p := r.participant(t, got.Meet.ID, "swe"); p.State != meet.StateJoined || p.TurnID != "t1" {
		t.Errorf("swe takes part as %+v, want joined in the run it named", p)
	}
}

// A CALLED SEAT IS ANSWERED AS IT STANDS ONCE IT DECIDED, up to [meetDecideBudget]
// after it was asked: a pause or a hold on the company that came meanwhile keeps
// out one that joins, a run of its own that took up the work joins in place of a
// second one, and one that would finish its run first joins where that has
// stopped. It is asked once, and only a seat that is to start holds a slot.
//
// Mutation: claim on what was read before the seat was asked, and a turn starts
// on a paused seat; or keep a seat out that has nothing left to finish.
func TestACalledSeatIsAnsweredAsItStandsOnceItDecided(t *testing.T) {
	t.Parallel()
	ctx, now, first := t.Context(), intakeRun(intakeNow), intakeRun(intakeFinishFirst)
	var comes func()
	now.Responses[0].Writing = func() { comes() }
	first.Responses[0].Writing = func() { comes() }
	model := &llmtest.Script{Runs: []llmtest.Run{now, now, now, first}}
	r := newDecidingMeetRig(t, model)
	r.works(t, "swe", "t1", "boss")
	for i, tc := range []struct {
		what        string
		comes, ends func()
		want        meetSeatAnswer
		held        int
	}{
		{"a person's pause", func() { r.pause(t, "swe") }, func() { r.resume(t, "swe") },
			declined("swe", meet.ReasonPaused), 0},
		{"a hold on the company", func() { r.e.adoptCompanyHold(ctx, billingHold()) },
			func() { r.e.adoptCompanyHold(ctx, nil) }, declined("swe", meet.ReasonCompanyHeld), 0},
		{"a run of the seat on the caller's work", func() {
			if _, err := r.rt.pending.BeginLaunch(ctx, sandbox.PendingRun{TurnID: "t2", AgentHandle: "swe", Role: "swe",
				Harness: "claude-code", ConversationKey: "chatlet:c1", CreatedAt: time.Now().UTC()},
				sandbox.Fence{}); err != nil {
				t.Errorf("BeginLaunch t2: %v", err)
			}
		}, func() { r.ends(t, "t2") },
			meetSeatAnswer{Seat: "swe", State: meet.StateJoined, How: meet.HowRun, TurnID: "t2"}, 0},
		{"the end of the one run it would finish first", func() { r.ends(t, "t1") }, func() {},
			meetSeatAnswer{Seat: "swe", State: meet.StateCalled}, 1},
	} {
		comes = tc.comes
		got := r.answers(t, nil, "swe")["swe"]
		tc.ends()
		got.LaunchID, got.Claim, got.Epoch = "", uuid.Nil, 0
		if got != tc.want || r.reserved("swe") != tc.held {
			t.Errorf("%s: swe answered %+v holding %d slots, want %+v and %d", tc.what, got, r.reserved("swe"), tc.want,
				tc.held)
		}
		if asked := len(intakesAsked(model)); asked != i+1 {
			t.Errorf("%s: the seat was asked %d times in all, want %d", tc.what, asked, i+1)
		}
	}
}

// WHAT A SEAT SAID IS JUDGED AS THE CALL IS CLAIMED, once every seat has answered.
// It keeps the seat out while one of the runs it decided beside still works, and no
// longer: with none left its room answers, whatever began since. One that was not
// asked stays out while it works at all. A revision that has left the seat no
// choice to make ends either.
//
// Mutation: go by what it said however long its runs have stopped, drop it as soon
// as one of them has, let a seat that was not asked join beside its work, or hold a
// seat set back to `fixed` to its word.
func TestWhatASeatSaidIsJudgedAsTheCallIsClaimed(t *testing.T) {
	t.Parallel()
	r := newDecidingMeetRig(t, &llmtest.Script{})
	claimed := func(what, seat string, out bool, beside ...string) {
		t.Helper()
		reply, err := r.e.decideMeetClaim(t.Context(), meetClaimAsk{Meet: uuid.New(), CallerTurn: "lead-turn",
			Seats: []string{seat}, Said: []meetSaid{{Seat: seat, Why: meet.ReasonSavingUsage, Beside: beside}}})
		if err != nil || len(reply.Seats) != 1 {
			t.Fatalf("%s: the holder answered %+v, %v, want %s's answer", what, reply, err, seat)
		}
		got, held := reply.Seats[0], r.reserved(seat)
		if out && (got != declined(seat, meet.ReasonSavingUsage) || held != 0) ||
			!out && (got.State != meet.StateCalled || held != 1) {
			t.Errorf("%s: %s answered %+v holding %d slots, want it kept out: %v", what, seat, got, held, out)
		}
		r.rt.coordinator.ReleaseMeetClaim(got.Claim)
	}
	r.works(t, "swe", "t1", "boss")
	r.works(t, "swe", "t2", "boss")
	r.works(t, "qa", "t3", "boss")
	claimed("both runs it was asked beside work", "swe", true, "t1", "t2")
	r.ends(t, "t1")
	claimed("one of them has stopped", "swe", true, "t1", "t2")
	r.works(t, "swe", "t4", "boss")
	r.ends(t, "t2")
	claimed("both have, and another began since", "swe", false, "t1", "t2")
	claimed("it was not asked, and works", "swe", true)
	r.ends(t, "t4")
	claimed("it was not asked, and has stopped", "swe", false)
	claimed("its run works", "qa", true, "t3")
	r.sets("qa", org.ConcurrencyFixed)
	claimed("its run works, and it no longer decides", "qa", false, "t3")
}

// A WORKING SEAT THAT WAS NOT ASKED NEVER JOINS UNASKED. It had no run, it did not
// decide then, or something else answered for it: its run on the caller's work
// joins, its cap or a pause keeps it out. Where that is over as the call is
// claimed, the seat stays out while it works at all, or it would take the meet on
// beside its work with no say in it; and its caller is told no reason that has ended.
//
// Mutation: go by its room, and it is called; or answer by what kept it out as the
// others were asked, and a seat the caller needs stops the meet for nothing.
func TestAWorkingSeatThatWasNotAskedNeverJoinsUnasked(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		stands func(*testing.T, *meetRig) (ends func())
		joins  bool
	}{
		"it had no run, and has none": {joins: true, stands: func(t *testing.T, r *meetRig) func() {
			r.ends(t, "t2")
			return func() {}
		}},
		"it had no run, and began one": {stands: func(t *testing.T, r *meetRig) func() {
			r.ends(t, "t2")
			return func() { r.works(t, "qa", "t3", "boss") }
		}},
		"its run on the work": {stands: func(t *testing.T, r *meetRig) func() {
			r.works(t, "qa", "c1", "boss")
			return func() { r.ends(t, "c1") }
		}},
		"its run on the work, and its other run with it": {joins: true, stands: func(t *testing.T, r *meetRig) func() {
			r.works(t, "qa", "c1", "boss")
			return func() { r.ends(t, "c1"); r.ends(t, "t2") }
		}},
		"a person's pause": {stands: func(t *testing.T, r *meetRig) func() {
			r.pause(t, "qa")
			return func() { r.resume(t, "qa") }
		}},
		"its cap": {stands: func(t *testing.T, r *meetRig) func() {
			var claims []uuid.UUID
			for !r.rt.coordinator.SeatCount("qa").Full() {
				claim, err := r.rt.coordinator.ClaimMeet(t.Context(),
					sandbox.MeetAsk{Handle: "qa", Conversation: "meet:" + uuid.NewString(), Meet: uuid.New()})
				if err != nil {
					t.Fatalf("the premise: qa's slots could not be filled: %v", err)
				}
				claims = append(claims, claim)
			}
			return func() { r.e.releaseMeetClaims(claims) }
		}},
		"`fixed`": {stands: func(_ *testing.T, r *meetRig) func() {
			r.sets("qa", org.ConcurrencyFixed)
			return func() { r.sets("qa", org.ConcurrencyAuto) }
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			model := &llmtest.Script{Runs: []llmtest.Run{intakeRun(intakeNow), intakeRun(intakeNow)}}
			r := newDecidingMeetRig(t, model)
			r.works(t, "swe", "t1", "boss")
			r.works(t, "qa", "t2", "boss")
			r.onceAsked(tc.stands(t, r))
			got := r.answers(t, nil, "swe", "qa")
			if held := r.reserved("qa"); !tc.joins && (got["qa"] != declined("qa", meet.ReasonUnavailable) || held != 0) ||
				tc.joins && (got["qa"].State != meet.StateCalled || held != 1) {
				t.Errorf("qa answered %+v holding %d slots, want it called with one: %v, else unavailable with none",
					got["qa"], held, tc.joins)
			}
			if asked := len(intakesAsked(model)); got["swe"].State != meet.StateCalled || asked != 1 {
				t.Errorf("swe answered %+v after %d questions, want called, the one seat asked", got["swe"], asked)
			}
		})
	}
}

// A NAMED RUN THAT ENDS WHILE A SEAT DECIDES IS DECLINED, AND REFUSES NOTHING. It was
// there as the call was made, so the caller is told it ended and the call goes by
// it as by any seat that cannot join: the others meet, unless the caller needs it.
//
// Mutation: refuse the call, as one naming no live run of its seat is, and what the
// seat decided is spent on nothing.
func TestANamedRunThatEndsWhileASeatDecidesIsDeclined(t *testing.T) {
	t.Parallel()
	for what, needed := range map[string]bool{"needed": true, "not needed": false} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			now := intakeRun(intakeNow)
			model := &llmtest.Script{Runs: []llmtest.Run{now}}
			r := newDecidingMeetRig(t, model)
			r.works(t, "swe", "t1", "boss")
			r.launchLead(t, "lead-2", "chatlet:c2")
			now.Responses[0].Writing = func() { r.ends(t, "lead-2") }
			got := r.call(t, meetInvite{Seat: "lead", Run: "lead-2", Needed: needed}, meetInvite{Seat: "swe"})
			if len(got.Seats) != 2 || got.Seats[0] != declined("lead/lead-2", meet.ReasonEnded) ||
				got.Seats[1].State != meet.StateCalled || len(intakesAsked(model)) != 1 {
				t.Fatalf("the call was answered %+v after %d questions, want its run ended and swe called, asked once",
					got.Seats, len(intakesAsked(model)))
			}
			if opened := got.Meet != nil; opened == needed {
				t.Errorf("a meet opened: %v, want one only where the caller does not need the ended run", opened)
			}
			if held := r.reserved("swe"); needed && held != 0 {
				t.Errorf("a call that opened no meet left swe holding %d slots", held)
			}
		})
	}
}

// A SEAT SLOW TO STOP COSTS NO OTHER ITS WORD, and the call no more than the time a
// seat has to decide. One cut off answers once its harness has let its home go,
// which no deadline cuts, so each is asked by itself, and this node's own as any
// other's.
//
// Mutation: ask a holder once for all its seats, ask this node's own beside the
// channel, or wait for an answer any longer, and this goes red.
func TestASeatSlowToStopCostsNoOtherItsWord(t *testing.T) {
	t.Parallel()
	company, err := NewCompany(parseCompany(t, decidingMeetDoc))
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		said := func(seat string) meetSaid {
			return meetSaid{Seat: seat, Why: meet.ReasonFinishingWork, Beside: []string{"t1"}}
		}
		claims, err := newMeetClaims(meetClaimRing, "node-a:1",
			func(_ context.Context, q meetClaimAsk) (out meetClaimReply, _ error) {
				for _, seat := range q.Seats {
					if seat == "swe" {
						time.Sleep(q.decides() + 11*time.Second)
					}
					out.Said = append(out.Said, said(seat))
				}
				return out, nil
			}, func([]uuid.UUID) int { return 0 }, signedasktest.Uncounted)
		if err != nil {
			t.Fatal(err)
		}
		q := startedQueue(t, memory.NewBroker())
		stop, err := q.Serve(t.Context(), topics.HeldIntake, queue.ConcurrentAnswers, claims.answer)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = stop(context.WithoutCancel(t.Context())) }()
		e := &Engine{id: "node-a", backends: &Backends{Queue: q}, meetClaims: claims}
		e.epoch.current.Store(company)
		asked, began := e.decidingSeats([]meetAsked{{seats: []string{"swe", "dev", "qa"}}}), time.Now()
		var got []meetSaid
		for _, reply := range e.askMeetHolders(t.Context(), sandbox.PendingRun{}, meetClaimAsk{Meet: uuid.New(),
			CallerTurn: "lead-turn", DecideSeconds: int(meetDecideBudget.Seconds())}, asked) {
			got = append(got, reply.Said...)
		}
		if want := []meetSaid{said("qa")}; !reflect.DeepEqual(got, want) {
			t.Errorf("beside a seat that would not stop the seats answered %+v, want qa's own word", got)
		}
		if waited := time.Since(began); waited != meetDecideBudget {
			t.Errorf("the call waited %v, want the %v a seat has to decide", waited, meetDecideBudget)
		}
	})
}

// A CALL THAT CANNOT START STILL ANSWERS FOR EVERY SEAT: told that one it needs
// cannot join, the caller goes by who else can, so the rest are asked too, and
// what they claimed is given back. A seat that decides is asked for its room
// alone once the call cannot start: a decision would be spent on nothing.
//
// Mutation: ask nobody once the call cannot start, and the rest are answered by no
// name; or put such a call to the seats that decide.
func TestACallThatCannotStartStillAnswersForEverySeat(t *testing.T) {
	t.Parallel()
	for what, tc := range map[string]struct {
		needed meetInvite
		why    meet.Reason
		other  string
		asked  int
	}{
		"a seat that stays out":          {meetInvite{Seat: "swe"}, meet.ReasonFinishingWork, "qa", 1},
		"a seat the caller may not call": {meetInvite{Seat: "nobody"}, meet.ReasonNotReachable, "swe", 0},
		"a run that takes no message":    {meetInvite{Seat: "lead", Run: "lead-2"}, meet.ReasonBusyOnWork, "swe", 0},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			model := &llmtest.Script{Runs: []llmtest.Run{intakeRun(intakeFinishFirst)}}
			r := newDecidingMeetRig(t, model)
			r.works(t, "swe", "t1", "boss")
			if _, err := r.rt.pending.BeginLaunch(t.Context(), sandbox.PendingRun{TurnID: "lead-2",
				AgentHandle: "lead", Role: "Lead", Harness: "reads-no-notes", ConversationKey: "chatlet:c2",
				CreatedAt: time.Now().UTC()}, sandbox.Fence{}); err != nil {
				t.Fatalf("BeginLaunch lead-2: %v", err)
			}
			tc.needed.Needed = true
			got := r.call(t, tc.needed, meetInvite{Seat: tc.other}, meetInvite{Seat: "dev"})
			if got.Meet != nil || len(got.Seats) != 3 || got.Seats[0] != declined(tc.needed.key(), tc.why) {
				t.Fatalf("the call opened %v, its seats answering %+v, want no meet and %s declined %s", got.Meet,
					got.Seats, tc.needed.key(), tc.why)
			}
			for i, seat := range []string{tc.other, "dev"} {
				if said := got.Seats[i+1]; said.Seat != seat || said.State != meet.StateCalled || r.reserved(seat) != 0 {
					t.Errorf("%s answered %+v holding %d slots, want room for a run and none held", seat, said,
						r.reserved(seat))
				}
			}
			if asked := len(intakesAsked(model)); asked != tc.asked {
				t.Errorf("the seats were asked for %d decisions, want %d", asked, tc.asked)
			}
		})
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
	got := r.answers(t, nil, "swe", "qa")
	for _, seat := range []string{"swe", "qa"} {
		if got[seat] != declined(seat, meet.ReasonFinishingWork) {
			t.Errorf("%s answered %+v, want its own decision", seat, got[seat])
		}
	}
}

// A HOLDER IS ASKED OF EACH SEAT THAT DECIDES, AND OF NO OTHER, APART FROM THE CALL:
// told how long it has, what the meet is for and whom the caller needs, where a
// claim, which waits for no model, never queues behind it. The call then says what
// was answered and none of that. The holder's own reason comes back as the seat's;
// one this build does not know, or a seat it says nothing of, is read as
// unavailable, since the record takes no other.
//
// Mutation: ask every seat, ask on the claims' registration, leave out what a seat
// said, or hand a newer build's reason on as it stands, and this goes red.
func TestAHolderIsAskedWhatItsSeatsSayApartFromTheCall(t *testing.T) {
	t.Parallel()
	r := newDecidingMeetRig(t, &llmtest.Script{})
	caller, err := r.e.callerRun(t.Context(), "lead-turn")
	if err != nil {
		t.Fatal(err)
	}
	type heard struct {
		on string
		q  meetClaimAsk
	}
	asks := make(chan heard, 2)
	said := []meetSaid{{Seat: "qa", Why: meet.ReasonSavingUsage, Run: "t2", Beside: []string{"t1", "t2"}}}
	for _, on := range []string{topics.HeldMeet, topics.HeldIntake} {
		peer := *r.e.meetClaims
		peer.owner, peer.taken = "node-b:1", peer.wire.Guard(signedasktest.Uncounted)
		peer.decide = func(_ context.Context, q meetClaimAsk) (meetClaimReply, error) {
			asks <- heard{on, q}
			return meetClaimReply{Said: said, Seats: []meetSeatAnswer{declined("swe", "a_newer_reason"),
				declined("qa", meet.ReasonSavingUsage)}}, nil
		}
		stop, err := r.e.backends.Queue.Serve(t.Context(), on, queue.ConcurrentAnswers, peer.answer)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = stop(context.WithoutCancel(t.Context())) })
	}
	peers := meetAsked{owner: "node-b:1", seats: []string{"swe", "dev", "qa"}}
	deciding := r.e.decidingSeats([]meetAsked{peers, {owner: "node-c:1", seats: []string{"dev"}}})
	if want := []meetAsked{{owner: "node-b:1", seats: []string{"swe"}}, {owner: "node-b:1",
		seats: []string{"qa"}}}; !reflect.DeepEqual(deciding, want) {
		t.Fatalf("the seats to ask are %+v, want node-b of swe and of qa", deciding)
	}
	id := uuid.New()
	for _, c := range []struct {
		on    string
		q     meetClaimAsk
		asked meetAsked
	}{
		{topics.HeldIntake, meetClaimAsk{Meet: id, CallerTurn: "lead-turn", Summary: "the release plan",
			Needed: []string{"swe"}, DecideSeconds: int(meetDecideBudget.Seconds())}, deciding[1]},
		{topics.HeldMeet, meetClaimAsk{Meet: id, CallerTurn: "lead-turn", Said: said}, peers},
	} {
		got := r.e.askMeetHolders(t.Context(), caller, c.q, []meetAsked{c.asked})
		if len(got) != 1 || !reflect.DeepEqual(got[0].Said, said) ||
			got[0].of("swe") != declined("swe", meet.ReasonUnavailable) ||
			got[0].of("qa") != declined("qa", meet.ReasonSavingUsage) ||
			got[0].of("dev") != declined("dev", meet.ReasonUnavailable) ||
			r.e.nodeHolding(c.asked) != "node-b" {
			t.Errorf("on %s %s answered %+v, want node-b's own word on the seats it was asked", c.on,
				r.e.nodeHolding(c.asked), got)
		}
		h, want := <-asks, c.q
		want.Version, want.ID, want.Deadline = h.q.Version, h.q.ID, h.q.Deadline
		want.Owner, want.Seats = "node-b:1", c.asked.seats
		if h.on != c.on || !reflect.DeepEqual(h.q, want) {
			t.Errorf("the holder heard %+v on %s, want %+v on %s", h.q, h.on, want, c.on)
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
	if v := r.e.meetRoom(t.Context(), m, meetSeat{handle: "swe", key: "swe", conversation: m.Conversation,
		c: r.e.conditionsFor(nil)("swe")}, &types.MeetMessage{}); v.act != meetStart {
		t.Errorf("a later message of the meet was decided %+v, want its turn started", v)
	}
	start := m.Start(uuid.New(), "swe", m.Message(1, "lead", "lead-turn", nil, "Can we ship on Friday?", false, ""))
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
	if got := r.answers(t, nil, "swe")["swe"]; got != declined("swe", meet.ReasonFinishingWork) ||
		len(intakesAsked(model)) != 0 {
		t.Errorf("past %d decisions swe answered %+v after %d questions, want finishing its work, unasked",
			maxIntakeAsks, got, len(intakesAsked(model)))
	}
	r.works(t, "swe", "t2", "boss")
	if got := r.answers(t, nil, "swe")["swe"]; got != declined("swe", meet.ReasonSavingUsage) ||
		len(intakesAsked(model)) != 1 {
		t.Errorf("once its runs changed swe answered %+v after %d questions, want its own word again", got,
			len(intakesAsked(model)))
	}
}
