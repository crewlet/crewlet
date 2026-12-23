package engine

import (
	"context"
	"errors"
	"math"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/procgroup"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/worklet"
)

// roomRig is [besideRigCapped]'s engine on a node that keeps room for its boxes' runs:
// swe and ops run Claude Code in direct boxes, each of whose first runs takes needs,
// and swe's inbox takes a turn's room before it starts. run-1 has no box on the node,
// so it holds none.
type roomRig struct {
	*routerRig
	coordinator *sandbox.Coordinator
	budget      *sandbox.BoxBudget
	needs       sandbox.BoxRoom
	ran         func() [][]string
}

// newRoomRig is a [roomRig] with room for runs such runs at once, whose dispatcher each
// of with has set further.
func newRoomRig(t *testing.T, runs int64, with ...func(*routerRig, *Dispatcher)) *roomRig {
	t.Helper()
	return newRoomRigOn(t, runs, func(*routerRig, *sandbox.CoordinatorOptions) {}, with...)
}

// newRoomRigOn is [newRoomRig] whose coordinator set has set further.
func newRoomRigOn(t *testing.T, runs int64, set func(*routerRig, *sandbox.CoordinatorOptions),
	with ...func(*routerRig, *Dispatcher)) *roomRig {

	t.Helper()
	peak, _ := executor.ResidentPeakOn(executor.ClaudeCodeName, sandbox.Direct)
	needs := sandbox.BoxRoom{Memory: peak.Base(), CPU: firstRunCPU}
	room := sandbox.BoxRoom{Memory: runs * needs.Memory, CPU: runs * needs.CPU}
	rec, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	rig := &roomRig{budget: sandbox.NewBoxBudget(room, nil), needs: needs}
	rig.routerRig, rig.coordinator = besideRigCapped(t, 3, func(r *routerRig, opts *sandbox.CoordinatorOptions) {
		r.e.metrics = rec
		r.e.epoch.current.Store(roomCompany(t, opts.Manager, chainMember{key: "api", agent: executor.ClaudeCodeName,
			model: "claude-golden", runIn: config.PlacementDirect}))
		r.e.boxMemory.Store(&boxMemory{room: room})
		r.e.pauses.known, r.e.hold.known = true, true
		opts.BoxBudget, opts.SeatStart = rig.budget, r.e.seatStart
		set(r, opts)
	})
	// TAKEN AS THE ENGINE TAKES A SEAT ([Engine.prepareSeatSandbox]), before its mail is
	// delivered: only a seat of this node's stands in line for room.
	inbox, err := rig.q.Attachment(t.Context(), rig.subject, rig.group)
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.coordinator.RecoverSeat(t.Context(), "swe", routerClock, 1, inbox, nil); err != nil {
		t.Fatal(err)
	}
	rig.ran = subscribeBeside(t, rig.routerRig, append([]func(*routerRig, *Dispatcher){
		func(r *routerRig, d *Dispatcher) { d.Room = r.e.takeRoom }}, with...)...)
	return rig
}

// roomCompany is swe's and ops's company, both of whose `llm` is members, and lead, a
// person, on manager's cells.
func roomCompany(t *testing.T, manager *sandbox.Manager, members ...chainMember) *Company {
	t.Helper()
	c, swe := chainCompany(t, members...)
	c.Org.Roles = append(c.Org.Roles, &org.Role{Name: "Ops", LLM: swe.LLM}, &org.Role{Name: "Lead", Kind: org.KindHuman})
	c.catalogue = manager
	return c
}

// another is another agent's run of r's node, holding the room one takes until it is
// released.
func (r *roomRig) another(t *testing.T) *sandbox.BoxAdmission {
	t.Helper()
	held, err := r.budget.Admit(t.Context(), r.needs, nil, nil)
	if err != nil {
		t.Fatalf("the premise: another run has room: %v", err)
	}
	return held
}

// routed is how many wakes r's engine counted as outcome by rule.
func (r *roomRig) routed(outcome routeOutcome, rule routeRule) (n uint64) {
	for _, s := range r.e.metrics.Read() {
		if s.Name == metrics.SeatWakesRouted && s.Attrs["outcome"] == string(outcome) && s.Attrs["rule"] == string(rule) {
			n += s.Total
		}
	}
	return n
}

// A MESSAGE WHOSE RUN HAS NO ROOM WAITS ON ITS AGENT'S INBOX, where a newer one of its
// conversation joins it, and one turn starts on both once there is some. Each writer
// is told why it waits, and each message is counted waiting by the rule `room`, once
// however often it asks. It takes no room of the node meanwhile, nor after a turn that
// launched nothing.
//
// Mutations, each red: start the turn though it was refused its room; set it aside
// under another key; tell nobody; count it at each ask; or keep the room of a turn that
// ended without a launch.
func TestAMessageWithNoRoomWaitsOnItsInboxAndStartsOnceThereIs(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRoomRig(t, 1)
		busy := r.another(t)
		first := r.post(t, "lead", "chat:C2", "what is the build status", 8)
		newer := r.post(t, "lead", "chat:C2", "on main, I mean", 9)
		both := []*events.Event{first, newer}
		// ASKED AGAIN WITH THE NODE STILL FULL, as mail is whose room went to a launch.
		if _, err := r.coordinator.HandBack(t.Context(), "swe", sandbox.RoomKey); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if ran := r.ran(); len(ran) != 0 {
			t.Fatalf("turns started on %v, with no room for their runs", ran)
		}
		for _, ev := range both {
			if told := toldOf(r.routerRig, ev); told != asideRoomLine {
				t.Errorf("a writer was told %q, want %q", told, asideRoomLine)
			}
		}
		if waited := r.routed(routeWaited, ruleRoom); waited != uint64(len(both)) {
			t.Errorf("%d wakes were counted waiting for room, want each of %d once", waited, len(both))
		}
		if held := r.budget.Held(); held != r.needs {
			t.Errorf("the node holds %+v with one run on it, want %+v: waiting mail holds nothing", held, r.needs)
		}

		busy.Release()
		synctest.Wait()
		if ran := r.ran(); len(ran) != 1 || !slices.Equal(ran[0], wakeIDsOf(both)) {
			t.Fatalf("with room again, turns started on %v, want one on both messages", ran)
		}
		if held := r.budget.Held(); held != (sandbox.BoxRoom{}) {
			t.Errorf("a turn that launched nothing left %+v held", held)
		}
	})
}

// A TURN HOLDS ITS RUN'S ROOM FROM BEFORE ITS SEAT IS ASKED WHETHER TO TAKE THE WORK ON
// UNTIL ITS LAUNCH TAKES IT, under the turn's own id; one that does not start, or
// launches nothing, gives it back. Mail another gate settles asks for none, so it never
// waits for room that it would not use.
//
// Mutations, each red: ask for room before the gates; after the intake; keep it where
// the seat lets the work wait; let go of it as the gates are passed again once the seat
// was asked; or bind it to no turn, whose launch then waits for the room its own turn
// holds.
func TestATurnHoldsItsRoomFromBeforeItsSeatIsAskedUntilItsLaunchTakesIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		settled, waits, was, launches bool
		asked, inTurn, after          int64
	}{
		"a conversation held":              {settled: true},
		"a seat that lets it wait":         {waits: true, asked: 1},
		"a turn that launches nothing":     {asked: 1, inTurn: 1},
		"a seat asked by a model":          {was: true, asked: 1, inTurn: 1},
		"a turn whose launch opens a box":  {launches: true, asked: 1, inTurn: 1, after: 1},
		"a conversation held on full node": {settled: true, after: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var r *roomRig
				var asked, inTurn sandbox.BoxRoom
				var launched error
				r = newRoomRig(t, 1, routesMeets, func(_ *routerRig, d *Dispatcher) {
					d.Held = func(context.Context, string, string, []*events.Event) bool { return tc.settled }
					d.Intake = func(context.Context, string, []*events.Event) besideAnswer {
						asked = r.budget.Held()
						if tc.waits {
							return besideAnswer{Key: sandbox.AnyRunKey, Rule: ruleIntakeFinishFirst}
						}
						return besideAnswer{Asked: tc.was}
					}
					d.Turn = func(ctx context.Context, req Request) (turn.Result, error) {
						inTurn = r.budget.Held()
						if tc.launches {
							launched = r.launch(ctx, req.RunID)
						}
						return turn.Result{Decision: phase.Done}, nil
					}
				})
				if tc.settled && tc.after > 0 {
					r.another(t)
				}
				ev := r.post(t, "lead", "chat:C2", "what is the build status", 8)
				synctest.Wait()
				if launched != nil {
					t.Fatalf("the turn's launch found no room though its turn was given it: %v", launched)
				}
				for what, got := range map[string]struct {
					held sandbox.BoxRoom
					want int64
				}{
					"as the seat was asked": {asked, tc.asked},
					"in the turn":           {inTurn, tc.inTurn},
					"after the dispatch":    {r.budget.Held(), tc.after},
				} {
					want := sandbox.BoxRoom{Memory: got.want * r.needs.Memory, CPU: got.want * r.needs.CPU}
					if got.held != want {
						t.Errorf("%s the node held %+v, want %+v", what, got.held, want)
					}
				}
				if told := toldOf(r.routerRig, ev); told == asideRoomLine {
					t.Error("the writer was told that their message waits for room")
				}
			})
		})
	}
}

// launch opens a box for turn, a run of swe's, as its executor's launch does.
func (r *roomRig) launch(ctx context.Context, turnID string) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	_, err := r.coordinator.Launch(ctx, r.coordinator.Manager(), sandbox.LaunchRequest{
		Turn: sandbox.TurnRef{TurnID: turnID, AgentID: sweAgent, AgentHandle: "swe", Role: "SWE",
			ConversationKey: "chat:C2"},
		Brief: "what is the build status", Task: "the build status",
		Spec:    sandbox.Spec{Harness: "claude-code", PauseTTLSec: 1800},
		BoxRoom: r.needs,
	})
	return err
}

// A TASK THAT ENDS WHILE ITS MAIL WAITS FOR ROOM STARTS A TURN ONLY ON SOMEBODY'S WORDS:
// an assignment is dropped once there is room, and a person's comment starts its turn,
// whose work began with the comment, before the end, so its first brief says so
// ([Engine.taskLeftFor]). The notice of the end starts none of its own.
//
// Mutations: judge mail before it waits alone, and the assignment starts a turn on a task
// that is over; drop every wake of a task that is over, and the words are lost.
func TestATaskThatEndsWhileItsMailWaitsForRoomStartsATurnOnWordsAlone(t *testing.T) {
	t.Parallel()
	open := itemTask("t-1", worklet.StatusInProgress)
	before := open
	before.Assignee = ""
	for name, c := range map[string]struct {
		notice *worklet.Notify
		starts bool
	}{
		"an assignment":    {notice: worklet.Wake{Kind: worklet.ChangeAssignee, Before: before, After: open}.Notify(nil)},
		"a person's words": {notice: personMention("t-1", "c-1"), starts: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var started []Request
				r := newRoomRig(t, 1, func(r *routerRig, d *Dispatcher) {
					d.StaleWakes = r.e.dropStaleWakes
					d.Turn = func(_ context.Context, req Request) (turn.Result, error) {
						started = append(started, req)
						return turn.Result{Decision: phase.Done}, nil
					}
				})
				r.e.wakeTasks = &staleTasks{tasks: map[string]worklet.Task{"t-1": open}}
				busy := r.another(t)
				ev := r.tracked(t, "op-1", "lead", c.notice, 40)
				synctest.Wait()
				if waited := r.routed(routeWaited, ruleRoom); waited != 1 || len(started) != 0 {
					t.Fatalf("the premise: %d wakes wait for room and %d turns started, want the one waiting", waited, len(started))
				}
				end, over := endedItem(endings["cancelled"])
				r.e.wakeTasks = over
				r.tracked(t, "op-2", "lead", end, 41)
				synctest.Wait()

				busy.Release()
				synctest.Wait()
				if !c.starts {
					if len(started) != 0 {
						t.Errorf("a turn started on %v, want none on a task that is over", wakeIDsOf(started[0].Events))
					}
					return
				}
				if len(started) != 1 || !slices.Equal(wakeIDsOf(started[0].Events), []string{ev.ID.String()}) {
					t.Fatalf("%d turns started, want one on the words alone", len(started))
				}
				if !started[0].WorkSince.Equal(ev.Timestamp) {
					t.Errorf("the turn's work began at %s, want when the words were written, %s", started[0].WorkSince, ev.Timestamp)
				}
			})
		})
	}
}

// uncountedRuns is a run store that cannot say what the fleet's runs hold.
type uncountedRuns struct{ sandbox.PendingStore }

func (uncountedRuns) ListActive(context.Context) ([]sandbox.PendingRun, error) {
	return nil, errors.New("no answer")
}

// A TURN WHOSE ROOM COULD NOT BE ASKED FOR STARTS, and its launch waits for the room:
// what the node's runs hold is read from the store the first time, and a store that
// does not answer keeps no mail from its agent.
//
// Mutation: set the mail aside on any error, and it waits for a call nobody makes.
func TestATurnStartsWhereItsRoomCannotBeAskedFor(t *testing.T) {
	t.Parallel()
	r := newRoomRigOn(t, 1, func(_ *routerRig, opts *sandbox.CoordinatorOptions) {
		opts.Pending = uncountedRuns{opts.Pending}
	})
	ev := r.post(t, "lead", "chat:C2", "what is the build status", 8)
	if ran := r.ran(); len(ran) != 1 || !slices.Equal(ran[0], []string{ev.ID.String()}) {
		t.Fatalf("turns started on %v, want one on the message", ran)
	}
}

// MAIL THAT IS GONE, OR WAITS FOR SOMETHING ELSE, STANDS IN LINE FOR ROOM NO MORE: it
// would hold back the agents behind it for a run it will not start.
//
// Mutations: leave the line out of [Engine.deliveryGone]; or out of [Engine.setAside];
// or leave it for mail that waits for room still.
func TestMailThatIsGoneOrWaitsForSomethingElseLeavesTheLineForRoom(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		then  func(*testing.T, *roomRig, []*events.Event)
		waits int
	}{
		"gone": {then: func(t *testing.T, r *roomRig, evs []*events.Event) {
			r.e.deliveryGone(t.Context(), "swe", evs)
		}},
		"waiting on a run": {then: func(t *testing.T, r *roomRig, evs []*events.Event) {
			r.setAside(t, besideAnswer{Key: sandbox.RunKey("run-9"), Rule: ruleRun}, evs)
		}},
		"waiting for room still": {then: func(t *testing.T, r *roomRig, evs []*events.Event) {
			r.setAside(t, besideAnswer{Key: sandbox.RoomKey, Rule: ruleRoom, Again: true}, evs)
		}, waits: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRoomRig(t, 1)
				runLeaves(t, r.routerRig, r.coordinator)
				r.another(t)
				ev := r.post(t, "lead", "chat:C2", "what is the build status", 8)
				if waits := r.coordinator.RoomWaits(); waits.Agents != 1 || waits.Seat != "swe" {
					t.Fatalf("the premise: %+v wait for room, want swe with no run", waits)
				}
				tc.then(t, r, []*events.Event{ev})
				if waits := r.coordinator.RoomWaits(); waits.Agents != tc.waits {
					t.Errorf("%d agents wait for room, want %d", waits.Agents, tc.waits)
				}
			})
		})
	}
}

// setAside has r's engine set evs of swe's aside under at.
func (r *roomRig) setAside(t *testing.T, at besideAnswer, evs []*events.Event) {
	t.Helper()
	if err := r.e.setAside(t.Context(), "swe", at, evs); err != nil {
		t.Fatal(err)
	}
}

// A TURN ASKS FOR WHAT ITS AGENT'S NEXT RUN WILL NEED, WHERE ITS BOX WILL BE MADE: on the
// node's machine the most its last runs used, or what its harness takes where that is
// more, on the model a launch would take now; in a namespace a pod, sized by what they
// used; and nothing where no run of it can start. What was read of its last runs stands
// while the store does not answer, for its launch too.
//
// Mutations, each red: ask on the first model whatever it sits out; for the machine's
// room for a pod, or for none; for a pod with no word of what the last ones used; for the
// harness's figure alone; or forget what was read once the store is away.
func TestATurnAsksForWhatItsAgentsNextRunWillNeed(t *testing.T) {
	t.Parallel()
	const mib = int64(1) << 20
	peak, _ := executor.ResidentPeakOn(executor.ClaudeCodeName, sandbox.Direct)
	host := func(memory, cpu int64) sandbox.RunRoom {
		return sandbox.RunRoom{Host: sandbox.BoxRoom{Memory: memory, CPU: cpu}}
	}
	first := host(peak.Base(), firstRunCPU)
	here := chainMember{key: "api", agent: executor.ClaudeCodeName, model: "claude-golden", runIn: config.PlacementDirect}
	away := chainMember{key: "far", agent: executor.ClaudeCodeName, model: "claude-golden", runIn: config.PlacementKubernetes}
	spent := chainMember{key: "plan", agent: executor.ClaudeCodeName, model: "claude-golden",
		runIn: config.PlacementKubernetes, spent: true}
	used := coord.BoxUse{MemoryMiB: 1500, CPUAverageMillicores: 1200}
	for name, tc := range map[string]struct {
		seat    string
		members []chainMember
		used    coord.BoxUse
		away    bool
		noRoom  bool
		want    sandbox.RunRoom
	}{
		"an agent's first run": {seat: "swe", members: []chainMember{here}, want: first},
		"what its last runs used": {seat: "swe", members: []chainMember{here}, used: used,
			want: host(1500*mib, 1200)},
		"a store that went away since": {seat: "swe", members: []chainMember{here}, used: used, away: true,
			want: host(1500*mib, 1200)},
		"the model that can take it now": {seat: "swe", members: []chainMember{spent, here}, want: first},
		"every model at its limit": {seat: "swe", members: []chainMember{{key: "plan", agent: executor.ClaudeCodeName,
			model: "claude-golden", runIn: config.PlacementDirect, spent: true}}, want: first},
		"a first box that is a pod": {seat: "swe", members: []chainMember{away}, want: sandbox.RunRoom{Pod: true}},
		"a pod, of what its last boxes used": {seat: "swe", members: []chainMember{away}, used: used,
			want: sandbox.RunRoom{Pod: true, Used: used}},
		"a pod, on a node keeping no room": {seat: "swe", members: []chainMember{away}, noRoom: true,
			want: sandbox.RunRoom{Pod: true}},
		"a harness that runs in none":  {seat: "swe", members: []chainMember{{key: "my", agent: "custom", model: "m"}}},
		"a node keeping no room":       {seat: "swe", members: []chainMember{here}, noRoom: true},
		"a seat the company lost":      {seat: "gone", members: []chainMember{here}},
		"another agent of the company": {seat: "ops", members: []chainMember{here}, want: first},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet := coordmem.NewFleet()
			_, manager := artifactBoxManager(t)
			e := &Engine{backends: &Backends{Fleet: fleet}}
			e.epoch.current.Store(roomCompany(t, manager, tc.members...))
			if !tc.noRoom {
				e.boxMemory.Store(&boxMemory{room: sandbox.BoxRoom{Memory: 4096 * mib, CPU: 4000}})
			}
			if tc.used != (coord.BoxUse{}) {
				uses := coord.SeatBoxUse{Seat: seatOf("swe"), Boxes: []coord.BoxUse{tc.used}}
				uses.Boxes[0].At = time.Now()
				if err := fleet.PutSeatBoxUse(t.Context(), uses); err != nil {
					t.Fatal(err)
				}
			}
			if tc.away {
				if read := e.turnNeeds(t.Context(), tc.seat); read != tc.want {
					t.Fatalf("the premise: a turn asked for %+v while the store answered, want %+v", read, tc.want)
				}
				e.backends.Fleet = unreadUses{fleet}
			}
			if got := e.turnNeeds(t.Context(), tc.seat); got != tc.want {
				t.Errorf("a turn asks for %+v, want %+v", got, tc.want)
			}
		})
	}
}

// ANOTHER AGENT'S TURN HOLDS NO ROOM FOR ONE THAT COULD NOT START, whatever keeps it: a
// person's pause, a hold on the company, a node that takes no work, a budget spent or
// models at their limit, and what this node has not read yet of the first two. What its
// run needs is told all the same, since its mail may wait in line meanwhile, by its last
// runs as this node last read them, with no store asked: every ask for room judges every
// seat.
//
// Mutations, each red: drop one of the holds; answer for a pause not read yet; tell
// nothing of a held one's run; or read the store.
func TestASeatThatCouldNotStartIsHeldWhateverKeepsIt(t *testing.T) {
	t.Parallel()
	swe := seatOf("swe")
	for name, tc := range map[string]struct {
		seat  string
		keeps func(*Engine)
		held  bool
	}{
		"nothing":               {seat: "swe", keeps: func(*Engine) {}},
		"another agent's pause": {seat: "ops", keeps: func(e *Engine) { e.pauses.pauses = map[uuid.UUID]coord.SeatPause{swe: {}} }},
		"a pause": {seat: "swe", held: true, keeps: func(e *Engine) {
			e.pauses.pauses = map[uuid.UUID]coord.SeatPause{swe: {}}
		}},
		"pauses not read yet":     {seat: "swe", held: true, keeps: func(e *Engine) { e.pauses.known = false }},
		"a hold on the company":   {seat: "swe", held: true, keeps: func(e *Engine) { e.hold.hold = billingHold() }},
		"a hold not read yet":     {seat: "swe", held: true, keeps: func(e *Engine) { e.hold.known = false }},
		"a node taking no work":   {seat: "swe", held: true, keeps: func(e *Engine) { e.notify.admits = func() bool { return false } }},
		"a seat the company lost": {seat: "gone", held: true, keeps: func(*Engine) {}},
		"a budget spent": {seat: "swe", held: true, keeps: func(e *Engine) {
			e.budgetParks.seats = map[uuid.UUID]*seatParking[budgetBasis]{swe: {}}
		}},
		"models at their limit": {seat: "swe", held: true, keeps: func(e *Engine) {
			e.providerParks.seats = map[uuid.UUID]*seatParking[providerBasis]{swe: {}}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, manager := artifactBoxManager(t)
			// NO BACKENDS: a read of the store is a nil dereference.
			e := &Engine{}
			e.epoch.current.Store(roomCompany(t, manager, chainMember{key: "api", agent: executor.ClaudeCodeName,
				model: "claude-golden", runIn: config.PlacementDirect}))
			e.boxMemory.Store(&boxMemory{room: sandbox.BoxRoom{Memory: 4 << 30, CPU: 4000}})
			e.pauses.known, e.hold.known = true, true
			for _, seat := range []string{"swe", "ops"} {
				e.runsUsed.keep(seat, coord.BoxUse{MemoryMiB: 1500, CPUAverageMillicores: 1200})
			}
			tc.keeps(e)
			want := sandbox.SeatStart{Held: tc.held}
			if tc.seat != "gone" {
				want.Needs.Host = sandbox.BoxRoom{Memory: 1500 << 20, CPU: 1200}
			}
			if got := e.seatStart(tc.seat); got != want {
				t.Errorf("the coordinator is told %+v, want %+v", got, want)
			}
		})
	}
}

// WHAT ELSE USES THE MACHINE IS WHAT ITS READING LEAVES OVER: neither free for runs, nor
// used by a run at work as far as that run holds it. The memory the engine keeps for
// itself and has not taken is not free, since its runs were never given it. A figure
// nobody measured, or boxes that could not be listed, count against no turn. The room
// is 8 GiB and 8 cores beside the engine's 2 GiB, and box-1's run holds 2 GiB and a core.
//
// Mutations, each red: count the engine's untaken memory as free; let what it takes past
// that free some; take a figure not measured as none free; count what a run uses past
// what it holds as the run's; or take boxes not listed as using nothing.
func TestWhatElseUsesTheMachineIsWhatItsReadingLeavesOver(t *testing.T) {
	t.Parallel()
	const gib = int64(1) << 30
	mem := func(n int64) *int64 { return &n }
	cores := func(n float64) *float64 { return &n }
	runs := &machine.Together{Count: 1}
	engine := func(held int64) machine.Share { return machine.Share{Memory: mem(held)} }
	box := func(cpu float64, held int64) []machine.Box {
		return []machine.Box{{ID: "box-1", Share: machine.Share{Cores: cores(cpu), Memory: mem(held)}}}
	}
	for name, tc := range map[string]struct {
		reading machine.Reading
		others  sandbox.BoxRoom
	}{
		"nothing else": {reading: machine.Reading{Memory: &machine.Memory{Available: 8 * gib},
			CPU:     &machine.CPU{Cores: 8, Used: cores(0.5)},
			Crewlet: &machine.Crewlet{Engine: engine(gib), Runs: runs, Boxes: box(0.5, gib)}}},
		"memory the engine keeps and has not taken": {reading: machine.Reading{
			Memory:  &machine.Memory{Available: 7 * gib},
			Crewlet: &machine.Crewlet{Engine: engine(gib), Runs: runs, Boxes: box(0, gib)}},
			others: sandbox.BoxRoom{Memory: gib}},
		"an engine past what it keeps": {reading: machine.Reading{Memory: &machine.Memory{Available: 5 * gib},
			Crewlet: &machine.Crewlet{Engine: engine(4 * gib), Runs: runs, Boxes: box(0, gib)}},
			others: sandbox.BoxRoom{Memory: 2 * gib}},
		"another program's build": {reading: machine.Reading{CPU: &machine.CPU{Cores: 8, Used: cores(5)},
			Crewlet: &machine.Crewlet{Runs: runs, Boxes: box(1, gib)}}, others: sandbox.BoxRoom{CPU: 4000}},
		"a run using more than it holds": {reading: machine.Reading{CPU: &machine.CPU{Cores: 8, Used: cores(4)},
			Memory:  &machine.Memory{Available: 5 * gib},
			Crewlet: &machine.Crewlet{Runs: runs, Boxes: box(4, 3*gib)}},
			others: sandbox.BoxRoom{Memory: gib, CPU: 3000}},
		"boxes that could not be listed": {reading: machine.Reading{Memory: &machine.Memory{Available: 6 * gib},
			CPU: &machine.CPU{Cores: 8, Used: cores(1)}, Crewlet: &machine.Crewlet{}}},
		"a box not measured": {reading: machine.Reading{Memory: &machine.Memory{Available: 6 * gib},
			CPU: &machine.CPU{Cores: 8, Used: cores(1)}, Crewlet: &machine.Crewlet{Runs: runs,
				Boxes: []machine.Box{{ID: "box-1"}}}}},
		"a run whose box is gone": {reading: machine.Reading{Memory: &machine.Memory{Available: 6 * gib},
			CPU: &machine.CPU{Cores: 8, Used: cores(1)}, Crewlet: &machine.Crewlet{Runs: &machine.Together{}}},
			others: sandbox.BoxRoom{Memory: 2 * gib, CPU: 1000}},
		"a machine read of nothing": {reading: machine.Reading{}},
		"processors not measured yet": {reading: machine.Reading{Memory: &machine.Memory{Available: math.MaxInt64},
			CPU: &machine.CPU{Cores: 8}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			budget := sandbox.NewBoxBudget(sandbox.BoxRoom{Memory: 8 * gib, CPU: 8000}, nil)
			r, _ := besideRigCapped(t, 2, func(_ *routerRig, opts *sandbox.CoordinatorOptions) { opts.BoxBudget = budget })
			held, err := budget.Admit(t.Context(), sandbox.BoxRoom{Memory: 2 * gib, CPU: 1000}, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			held.Bind("box-1", "job-1")
			r.e.boxMemory.Store(&boxMemory{engine: 2 * gib, room: budget.Room()})
			r.e.tellRoom(tc.reading)
			if got := budget.Others(); got != tc.others {
				t.Errorf("%+v is counted as used by something else, want %+v", got, tc.others)
			}
		})
	}
}

// A NODE ASKS FOR EACH TURN'S ROOM, ITS COORDINATOR KNOWS WHAT EACH SEAT'S NEXT TURN
// WOULD NEED, AND EACH READING OF ITS MACHINE SAYS WHAT ELSE USES IT, as the engine
// wires them.
//
// Mutation: leave Room out of buildDispatcher, SeatStart out of coordinatorOptions, or
// the reading out of [Engine.readMachine], and this goes red.
func TestANodeAsksForItsTurnsRoom(t *testing.T) {
	t.Parallel()
	r := newRoomRig(t, 1)
	d := r.e.buildDispatcher(Options{Dispatch: &Dispatcher{NoteDeferred: func(string) {}}}, r.e.backends)
	if d.Room == nil {
		t.Fatal("a node's dispatcher asks for no turn's room")
	}
	claim, at := d.Room(t.Context(), "swe", []*events.Event{personsMessage("chat:C2")})
	if held := r.budget.Held(); claim == nil || at != (besideAnswer{}) || held != r.needs {
		t.Errorf("with room, a turn was answered %+v and the node holds %+v, want %+v", at, held, r.needs)
	}
	claim.Release()
	start := r.e.coordinatorOptions(r.store, nil).SeatStart
	if start == nil {
		t.Fatal("a node's coordinator is told nothing of its seats' next turns")
	}
	if got := start("ops"); got != (sandbox.SeatStart{Needs: sandbox.RunRoom{Host: r.needs}}) {
		t.Errorf("ops's next turn is told as %+v, want %+v", got, r.needs)
	}
	// AN ENGINE KEEPING MORE THAN ANY MACHINE HAS: whatever this one has free, none of it
	// is for runs.
	r.e.boxMemory.Store(&boxMemory{engine: math.MaxInt64 / 2, room: r.budget.Room()})
	r.e.readMachine(t.Context(), machine.NewMeter(func() []machine.Dir { return nil },
		func(context.Context) (machine.Counted, error) {
			return machine.Counted{Engine: &procgroup.Use{Memory: 1}}, nil
		}), "")
	if r.budget.Others() == (sandbox.BoxRoom{}) {
		t.Error("a reading of the machine told its room nothing")
	}
}

// A SEAT THIS NODE IS GIVING UP ISN'T CALLED FROM THE LINE. It starts no turn here, so
// its call would only lapse, with every seat behind it kept waiting for that long; and an
// agent with a run leaves no room for it.
//
// Mutation: have the line ask the node nothing of the seat.
func TestALeavingSeatIsNotCalledForItsWaitingMail(t *testing.T) {
	t.Parallel()
	e := leavingEngine(t)
	e.pauses.known, e.hold.known = true, true
	if e.seatStart("swe").Held {
		t.Fatal("the premise: nothing but room keeps a turn of swe's from starting")
	}
	giveUpAtWork(t, e, "swe")
	if !e.seatStart("swe").Held {
		t.Error("a seat this node is giving up is still called for the mail that waits for room")
	}
}
