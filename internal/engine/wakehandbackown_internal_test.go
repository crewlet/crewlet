package engine

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// handBackRig is [besideRigCapped]'s engine at limit, boss leading swe's seat, which
// hears of what its runs read and hand back, as a node's does.
func handBackRig(t *testing.T, limit int,
	with ...func(*routerRig, *sandbox.CoordinatorOptions)) (*routerRig, *sandbox.Coordinator) {

	t.Helper()
	r, coordinator := besideRigCapped(t, limit, with...)
	chartRigFor(t, r)
	r.runs.telling(r.e.tookOver)
	return r, coordinator
}

// joinedByLead posts words of boss's in conversation, about none of the seat's runs,
// and has run-1, whose they are as the lead's, read them.
func joinedByLead(t *testing.T, r *routerRig, conversation, words string, seq uint64) *events.Event {
	t.Helper()
	ev := r.post(t, "boss", conversation, words, seq)
	if held := r.wakesOn(t, "run-1"); len(held) == 0 || held[len(held)-1].ID != ev.ID.String() {
		t.Fatalf("run-1 holds %d messages, want %q joined to it last", len(held), words)
	}
	readBy(t, r, "run-1")
	return ev
}

// runHandsBack has run-1 hand back each of evs, in one call.
func runHandsBack(t *testing.T, r *routerRig, evs ...*events.Event) {
	t.Helper()
	if err := r.runs.handBack(t.Context(), "run-1", r.job, wakeIDsOf(evs)); err != nil {
		t.Fatalf("handBack: %v", err)
	}
}

// isOver ends the run of each turn, whose record goes, and has the coordinator recount the
// seat once.
func isOver(t *testing.T, r *routerRig, coordinator *sandbox.Coordinator, turns ...string) {
	t.Helper()
	for _, turn := range turns {
		recordGoes(t, r, turn)
	}
	if err := coordinator.OnStarted(t.Context(), types.ExecutorLaunched{AgentHandle: "swe",
		TurnID: turns[len(turns)-1]}); err != nil {
		t.Fatalf("OnStarted: %v", err)
	}
}

// recordGoes ends the run of turn, whose record goes.
func recordGoes(t *testing.T, r *routerRig, turn string) {
	t.Helper()
	ctx := t.Context()
	run, decided, err := r.store.DecideEnding(ctx, turn, sandbox.Decision{License: sandbox.License{
		WhileIn: sandbox.Active, Launch: sandbox.EveryLaunch}})
	if err != nil || !decided {
		t.Fatalf("deciding %s's ending: %v, %v", turn, decided, err)
	}
	if _, finished, err := r.store.Finish(ctx, turn, run.Ending.ID); err != nil || !finished {
		t.Fatalf("finishing %s: %v, %v", turn, finished, err)
	}
}

// A MESSAGE HANDED BACK STARTS ITS OWN TURN AS SOON AS THE SEAT HAS ROOM, beside the run
// that gave it back; at the seat's cap it has the next free place, ahead of what came
// after it, though that run works on.
//
// Mutation: put it back on the inbox only as that run leaves.
func TestAMessageHandedBackRunsOnceTheSeatHasRoom(t *testing.T) {
	t.Parallel()
	t.Run("room below the cap", func(t *testing.T) {
		t.Parallel()
		r, _ := handBackRig(t, 2)
		ran := subscribeBeside(t, r)
		asked := joinedByLead(t, r, "chat:C2", "please review the other change", 7)
		startedOn(t, "with the message run-1's", ran)
		runHandsBack(t, r, asked)
		startedOn(t, "once run-1 handed it back", ran, asked)
	})
	t.Run("at the cap", func(t *testing.T) {
		t.Parallel()
		r, coordinator := handBackRig(t, 2)
		ran := subscribeBeside(t, r)
		asked := joinedByLead(t, r, "chat:C2", "please review the other change", 7)
		anotherRun(t, r, coordinator, "run-2", "ceo", "chat:C5")
		later := r.post(t, "ceo", "chat:C6", "what is the build status", 8)
		runHandsBack(t, r, asked)
		startedOn(t, "at the cap", ran)
		parks(t, r, coordinator, "run-2")
		startedOn(t, "once run-2 left", ran, asked, later)
	})
}

// A MESSAGE A RUN HANDED BACK JOINS NONE OF THE UNRELATED RUNS AFTER IT, one after
// another, each the only run its seat has: it is a turn of its own beside any of them.
//
// Mutation: match a lead's message to the seat's only run whatever a run said of it.
func TestAHandedBackMessageJoinsNoUnrelatedRunAfterIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, coordinator := handBackRig(t, 3)
	asked := r.post(t, "boss", "chat:C2", "please review the other change", 7)
	evs := []*events.Event{asked}
	if at, err := r.e.beside(ctx, "swe", evs); err != nil || at.Run != "run-1" {
		t.Fatalf("beside run-1 the lead's message waits on %+v (%v), want on run-1", at, err)
	}
	readBy(t, r, "run-1")
	runHandsBack(t, r, asked)
	last := "run-1"
	for _, next := range []string{"run-2", "run-3", "run-4"} {
		isOver(t, r, coordinator, last)
		anotherRun(t, r, coordinator, next, "ceo", "chat:"+next)
		if at, err := r.e.beside(ctx, "swe", evs); err != nil || at.Key != "" {
			t.Errorf("beside %s the message waits on %+v (%v), want a turn of its own", next, at, err)
		}
		if held := r.heldBy(t, next); held != 0 {
			t.Errorf("%s was handed %d messages, want none", next, held)
		}
		last = next
	}
}

// WHAT A RUN GAVE BACK IS NO LONGER ITS LEAD'S WORD TO WHICHEVER RUN THERE IS, handed back
// or left unanswered as the run ended, for the dispatcher and the held inbox's router
// alike. One about a run's work joins that run all the same, as one no run gave back does.
//
// Mutations: read either mark alone; drop the rule for a run's own conversation too.
func TestAGivenBackMessageJoinsOnlyTheRunItIsAbout(t *testing.T) {
	t.Parallel()
	lost, err := json.Marshal([]steer.EarlierRun{{Turn: "run-0", Outcome: executorkeep.OutcomeLost}})
	if err != nil {
		t.Fatal(err)
	}
	marks := map[string]func(id string) (key, detail string){
		"handed back":     func(id string) (string, string) { return handedBackKey(id), "run-0" },
		"left unanswered": func(id string) (string, string) { return givenBackKey(id, ""), string(lost) },
		"no run had it":   nil,
	}
	reads := map[string]func(*testing.T, *routerRig, *events.Event){
		"the dispatcher": func(t *testing.T, r *routerRig, ev *events.Event) {
			at, err := r.e.beside(t.Context(), "swe", []*events.Event{ev})
			if waits := at.Run == "run-1"; err != nil || waits != (r.heldBy(t, "run-1") == 1) {
				t.Errorf("the message waits on %+v (%v), and run-1 holds %d", at, err, r.heldBy(t, "run-1"))
			}
		},
		"the router": func(t *testing.T, r *routerRig, _ *events.Event) {
			r.e.routeSeat(t.Context(), "swe", r.subject, r.group, newSeatRoute())
		},
	}
	for marked, mark := range marks {
		for reader, read := range reads {
			for conversation, about := range map[string]bool{"chat:C1": true, "chat:C2": false} {
				t.Run(marked+", "+reader+", "+conversation, func(t *testing.T) {
					t.Parallel()
					r, _ := handBackRig(t, 2)
					ev := r.post(t, "boss", conversation, "please look at this", 7)
					if mark != nil {
						key, detail := mark(ev.ID.String())
						if err := r.ledger.Record(t.Context(), "swe", key, detail, time.Now().UTC()); err != nil {
							t.Fatal(err)
						}
					}
					read(t, r, ev)
					if joins, want := r.heldBy(t, "run-1") == 1, about || mark == nil; joins != want {
						t.Errorf("the message joined run-1: %v, want %v", joins, want)
					}
				})
			}
		}
	}
}

// A LEDGER THAT DOES NOT ANSWER SAYS NEITHER: whether a run gave the message back is not
// known, so it joins no run and starts no turn, and is asked about again at the
// coordinator's next look.
//
// Mutations, each red: take an unread mark for none, and the message joins run-1 at once;
// have the look hand nothing back.
func TestAMessageWhoseGivingBackIsUnreadIsAskedAboutAgain(t *testing.T) {
	t.Parallel()
	ctx, alarms := t.Context(), &looks{}
	r, coordinator := handBackRig(t, 2, func(_ *routerRig, o *sandbox.CoordinatorOptions) { o.After = alarms.after })
	ran := subscribeBeside(t, r)
	ev := messageIn("boss", "chat:C2", "please look at this", 7, true)
	r.runs.claimingIn(keyUnread{r.ledger, handedBackKey(ev.ID.String())})
	if err := r.q.Publish(ctx, r.subject, ev); err != nil {
		t.Fatal(err)
	}
	r.e.routeSeat(ctx, "swe", r.subject, r.group, r.e.seatRoute("swe"))
	if held := r.heldBy(t, "run-1"); held != 0 || !coordinator.AwaitsRuns(ctx, "swe") {
		t.Fatalf("on an unread mark run-1 was handed %d messages, and the seat's mail waits for a look: %v; "+
			"want none, and that it does", held, coordinator.AwaitsRuns(ctx, "swe"))
	}
	startedOn(t, "on an unread mark", ran)
	r.runs.claimingIn(r.ledger)
	alarms.fire(t)
	if held := r.heldBy(t, "run-1"); held != 1 {
		t.Fatalf("once the ledger answers run-1 holds %d messages, want the lead's", held)
	}
	readByRun(t, r)
	runLeaves(t, r, coordinator)
	startedOn(t, "answered by run-1", ran)
}

// TWO MESSAGES HANDED BACK TOGETHER ARE TWO TURNS WHERE THEY ARE TWO PIECES OF WORK: the
// second does not join the run the first one's turn started, the only run there is by then.
//
// Mutation: match a lead's message to the seat's only run whatever a run said of it.
func TestTwoMessagesHandedBackTogetherAreTwoTurns(t *testing.T) {
	t.Parallel()
	r, coordinator := handBackRig(t, 2)
	begins := sync.OnceFunc(func() { anotherRun(t, r, coordinator, "run-own", "boss", "chat:C2") })
	ran := subscribeBeside(t, r, func(_ *routerRig, d *Dispatcher) {
		runs := d.Turn
		d.Turn = func(ctx context.Context, req Request) (turn.Result, error) {
			begins()
			return runs(ctx, req)
		}
	})
	first := joinedByLead(t, r, "chat:C2", "please review the other change", 7)
	second := joinedByLead(t, r, "chat:C3", "and update the handbook", 8)
	anotherRun(t, r, coordinator, "run-2", "ceo", "chat:C5")
	runHandsBack(t, r, first, second)
	startedOn(t, "at the cap", ran)
	isOver(t, r, coordinator, "run-1", "run-2")
	startedOn(t, "the second beside the first one's run alone", ran, first, second)
	if held := r.heldBy(t, "run-own"); held != 0 {
		t.Errorf("the first one's run was handed %d messages, want none", held)
	}
}

// A RUN HANDS ITS MESSAGES BACK ONE BY ONE: handing one back leaves the others it read
// where they wait, so that it may hand back the next.
//
// Mutation: put all that waits on the run back on the inbox, and the second one is dropped
// as joined there, its hand-back refused.
func TestARunHandsBackItsMessagesOneByOne(t *testing.T) {
	t.Parallel()
	r, _ := handBackRig(t, 4)
	ran := subscribeBeside(t, r)
	first := joinedByLead(t, r, "chat:C2", "please review the other change", 7)
	second := joinedByLead(t, r, "chat:C3", "and update the handbook", 8)
	runHandsBack(t, r, first)
	startedOn(t, "once run-1 handed the first back", ran, first)
	if by := r.marks(t, handedBackKey(second.ID.String())); len(by) != 0 {
		t.Fatalf("the ledger says of the second, which run-1 keeps, %v, want nothing", by)
	}
	runHandsBack(t, r, second)
	if got := ran(); len(got) != 2 || !slices.Equal(got[1], wakeIDsOf([]*events.Event{second})) {
		t.Errorf("turns ran on %v, want one on the second too", got)
	}
}
