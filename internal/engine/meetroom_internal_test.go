package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// newRoomMeetRig is [newMeetRig]'s engine on a node that runs one turn at a time and has
// room for one run of a seat's, and the room that run needs, all of it.
func newRoomMeetRig(t *testing.T) (*meetRig, sandbox.BoxRoom) {
	t.Helper()
	peak, _ := executor.ResidentPeakOn(executor.ClaudeCodeName, sandbox.Direct)
	needs := sandbox.BoxRoom{Memory: peak.Base(), CPU: firstRunCPU}
	on := newDrainRig(t)
	on.b.Node.MaxConcurrent, on.room = 1, needs
	r := meetRigOn(t, on, meetCompanyDoc, func(*Engine) int { return 0 })
	withLaunchModels(t, r.e, harnessProvider(t, chainMember{key: "default", agent: executor.ClaudeCodeName,
		model: "claude-golden", runIn: config.PlacementDirect}))
	if got := r.e.turnNeeds(t.Context(), "swe"); got != (sandbox.RunRoom{Host: needs}) {
		t.Fatalf("the premise: a run of swe's needs %+v, want %+v, all the node has", got, needs)
	}
	return r, needs
}

// A MEET'S SEAT WITH NO ROOM FOR ITS RUN IS KEPT OUT FOR THAT, as it is asked, before a
// model of its own is, and as its place is claimed, never as one at its cap: more runs
// of its own would change nothing. A seat at its cap is told so first.
//
// Mutations, each red: ask for no room before the seat is asked; or answer
// [sandbox.ErrNoRoom] as any other error, and a caller is told the wrong thing.
func TestAMeetsSeatWithNoRoomForItsRunIsKeptOutForThat(t *testing.T) {
	t.Parallel()
	r, needs := newRoomMeetRig(t)
	caller, err := r.e.callerRun(t.Context(), "lead-turn")
	if err != nil {
		t.Fatal(err)
	}
	holder := r.e.meetHolder(uuid.New(), caller, nil)
	busy, err := r.rt.coordinator.BoxBudget().Admit(t.Context(), needs, nil, nil)
	if err != nil {
		t.Fatalf("the premise: another run has room: %v", err)
	}
	none := declined("swe", meet.ReasonNoRoom)
	if _, answer, settled := holder.standing(t.Context(), "swe", ""); !settled || answer != none {
		t.Errorf("on a full node swe stands as %+v, settled %v; want %+v", answer, settled, none)
	}
	work := topicOfCall(caller, holder.conversation)
	if answer := holder.claim(t.Context(), "swe", work); answer != none {
		t.Errorf("on a full node swe's claim is answered %+v, want %+v", answer, none)
	}
	busy.Release()
	if _, answer, settled := holder.standing(t.Context(), "swe", ""); settled {
		t.Errorf("once there is room swe stands as %+v, want it left to be asked", answer)
	}
	if answer := holder.claim(t.Context(), "swe", work); answer.State != meet.StateCalled {
		t.Errorf("once there is room swe's claim is answered %+v, want it called", answer)
	}
	for refused, want := range map[error]meet.Reason{
		sandbox.ErrNoRoom:           meet.ReasonNoRoom,
		sandbox.ErrSeatFull:         meet.ReasonAtCapacity,
		sandbox.ErrConversationBusy: meet.ReasonBusyOnWork,
		errors.New("no answer"):     meet.ReasonUnavailable,
	} {
		if got := claimRefusal(fmt.Errorf("sandbox: claiming: %w", refused)); got != want {
			t.Errorf("a claim refused with %v keeps the seat out for %q, want %q", refused, got, want)
		}
	}
}

// A COLLEAGUE'S RUN THAT WAITS FOR A PERSON GOES ON IN A MEET ONLY WHERE ITS NODE HAS ROOM for
// the job that takes the meet's message, asked as the call is answered: joined with none, the
// meet would wait on a run that stands in line for as long as the node is full. No slot of its
// seat is held for it then.
//
// Mutation: join it on its seat's free slot alone.
func TestAPausedRunIsMetOnlyWhereItsNodeHasRoomForItsJob(t *testing.T) {
	t.Parallel()
	r, needs := newRoomMeetRig(t)
	waitHeld(t, r.e, "swe")
	r.atWork(t, sandbox.PendingRun{TurnID: "asks", AgentHandle: "swe", ConversationKey: "chatlet:c1"})
	r.waitsForPerson(t, "asks")
	r.recount(t, "swe")
	caller, err := r.e.callerRun(t.Context(), "lead-turn")
	if err != nil {
		t.Fatal(err)
	}
	busy, err := r.rt.coordinator.BoxBudget().Admit(t.Context(), needs, nil, nil)
	if err != nil {
		t.Fatalf("the premise: another run has room: %v", err)
	}
	none := declined("swe", meet.ReasonNoRoom)
	if got := r.answered(t, caller, meetInvite{Seat: "swe"}); got != none || r.reserved("swe") != 0 {
		t.Errorf("on a full node swe is answered %+v with %d slots held, want %+v with none", got, r.reserved("swe"), none)
	}
	busy.Release()
	if got := r.answered(t, caller, meetInvite{Seat: "swe"}); got.State != meet.StateJoined || got.TurnID != "asks" {
		t.Errorf("once there is room swe is answered %+v, want it joined in the run that asks", got)
	}
}

// A MEET'S START WAITS FOR ITS NODE'S TURN HOLDING NO ROOM, and asks for its own again
// once it has the turn: the turn it waits for may have a launch waiting for that very
// room, and neither would ever go on. With none left by then its seat leaves the meet
// for that, where its message would stand in line and the meet be told nothing; with
// some, its turn runs holding it.
//
// Mutations, each red: hold the room while it waits; run the turn without asking again;
// take it that there is none for any other reason to leave.
func TestAMeetsStartWaitsForItsNodesTurnHoldingNoRoom(t *testing.T) {
	t.Parallel()
	for name, comesBack := range map[string]bool{"the other turn's run keeps it": false, "it comes back": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, needs := newRoomMeetRig(t)
			c := r.rt.coordinator
			claim, err := c.ClaimMeet(t.Context(), sandbox.MeetAsk{Handle: "swe", Conversation: "chatlet:c1",
				Meet: uuid.New(), Needs: sandbox.RunRoom{Host: needs}})
			if err != nil {
				t.Fatal(err)
			}
			release, err := c.BindMeetClaim(claim, "run-1")
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			// ANOTHER AGENT'S TURN, the one the node runs, whose launch waits for room.
			_, over, err := r.e.node.AdmitTurn(t.Context(), "qa", "")
			if err != nil {
				t.Fatal(err)
			}
			defer over()
			waits, launched := make(chan struct{}), make(chan *sandbox.BoxAdmission, 1)
			go func() {
				room, _ := c.BoxBudget().Admit(t.Context(), needs, nil, func() { close(waits) })
				launched <- room
			}()
			<-waits
			var ran atomic.Pointer[sandbox.BoxRoom]
			r.e.backends.Queue.AddPublishListener(func(_ context.Context, _ string, ev *events.Event) {
				if start, ok := events.DataAs[*types.AgentTurnStarted](ev); ok && start.TurnID == "run-1" {
					ran.CompareAndSwap(nil, new(c.BoxBudget().Held()))
				}
			})
			m, run := r.started(t)
			ended := make(chan struct{})
			go func() {
				defer close(ended)
				run()
			}()
			var launch *sandbox.BoxAdmission
			eventually(t, "the other turn's launch to have the room the start had", func() bool {
				select {
				case launch = <-launched:
					return true
				default:
					return false
				}
			})
			defer launch.Release()
			if comesBack {
				launch.Release()
			}
			over()
			<-ended
			p, held := r.participant(t, m, "swe"), ran.Load()
			switch {
			case comesBack && (held == nil || *held != needs):
				t.Errorf("with its room back the start ran its turn holding %+v, leaving swe %s %q; want it run on %+v",
					held, p.State, p.Reason, needs)
			case !comesBack && (held != nil || p.State != meet.StateLeft || p.Reason != meet.ReasonNoRoom):
				t.Errorf("with its room gone the start's turn ran: %v, leaving swe %s %q; want left %q",
					held != nil, p.State, p.Reason, meet.ReasonNoRoom)
			}
		})
	}
}

// A LATER MESSAGE OF A MEET TAKES ITS TURN'S ROOM AS IT IS DECIDED, OR ITS AGENT LEAVES:
// it never waits aside, where the meet would wait for an answer and be told nothing. So
// it is where the room cannot be asked for. The turn it starts holds that room and no
// more, and gives it back.
//
// Mutations, each red: start the turn on what was free as it was decided; have the
// dispatch ask for its room as for any other's; answer any failure as no room.
func TestALaterMessageOfAMeetTakesItsRoomAsItIsDecidedOrItsAgentLeaves(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		full, unread bool
		why          meet.Reason
	}{
		"with room":                       {},
		"with none":                       {full: true, why: meet.ReasonNoRoom},
		"room that could not be read for": {unread: true, why: meet.ReasonUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var r *roomRig
			var inTurn sandbox.BoxRoom
			r = newRoomRigOn(t, 1, func(r *routerRig, opts *sandbox.CoordinatorOptions) {
				r.e.meets = meet.NewStore(r.e.backends.Fleet)
				r.e.notify.registry = notify.NewRegistry(r.e.Company().Org)
				if tc.unread {
					opts.Pending = uncountedRuns{opts.Pending}
				}
			}, routesMeets, func(_ *routerRig, d *Dispatcher) {
				runs := d.Turn
				d.Turn = func(ctx context.Context, req Request) (turn.Result, error) {
					inTurn = r.budget.Held()
					return runs(ctx, req)
				}
			})
			m := r.inMeetOver(t)
			if tc.full {
				r.another(t)
			}
			before := r.budget.Held()
			said := r.tells(t, "swe", m.Message(2, "ops", "ops-turn", nil, "and the canary?", false, ""))
			ran, waits := r.ran(), r.coordinator.RoomWaits()
			now, err := r.e.meets.Get(t.Context(), m.ID)
			if err != nil {
				t.Fatal(err)
			}
			p, _ := now.Participant("swe")
			started := len(ran) == 1 && slices.Equal(ran[0], []string{said.ID.String()})
			switch {
			case tc.why == "" && (!started || inTurn != r.needs || p.State != meet.StateJoined):
				t.Errorf("turns started on %v, holding %+v, with swe %s %q; want one on the message, holding %+v",
					ran, inTurn, p.State, p.Reason, r.needs)
			case tc.why != "" && (len(ran) != 0 || p.State != meet.StateLeft || p.Reason != tc.why):
				t.Errorf("turns started on %v, with swe %s %q; want none, and swe left for %q", ran, p.State,
					p.Reason, tc.why)
			}
			if waits != (sandbox.RoomWaits{}) || !r.e.meetSettled(t.Context(), "swe", said) && tc.why != "" {
				t.Errorf("the message stands in line: %+v; want it settled and nobody waiting", waits)
			}
			if held := r.budget.Held(); held != before {
				t.Errorf("the node holds %+v once it was decided, want %+v as before", held, before)
			}
		})
	}
}

// inMeetOver is a meet of ops's with swe, which joined in a turn that is over, its
// conversation no run's.
func (r *roomRig) inMeetOver(t *testing.T) meet.Meet {
	t.Helper()
	m, _, err := meet.Open(uuid.New(), meet.Call{Caller: meet.Caller{Seat: "ops", TurnID: "ops-turn"},
		Summary: "the canary", Conversation: "chat:C9"}, []meet.Participant{{Seat: "swe", State: meet.StateCalled}}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if m, _, err = m.Join("swe", meet.HowStarted, "", "over", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := r.e.meets.Create(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	return m
}
