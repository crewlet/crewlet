package engine

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
)

// The states a run is in as a message about its work arrives.
const (
	runWorks       = "working"
	runInReview    = "in review"
	runAsksPerson  = "waiting on a person"
	runAwaitsRun   = "waiting on a run"
	runWaitsInMeet = "waiting in a meet"
	runAwaitsCall  = "waiting on its own call"
	// A job that has asked to wait, before its run is parked.
	runAskedForRun  = "asked to wait on a run"
	collectedToRun  = "being collected to wait on a run"
	collectedToMeet = "being collected to wait in a meet"
	collectedToCall = "being collected to wait on its own call"
	runCarriedOn    = "carried on, the run it waited for gone"
)

var pairStates = []string{runWorks, runInReview, runAsksPerson, runAwaitsRun, runWaitsInMeet, runAwaitsCall,
	runAskedForRun, collectedToRun, collectedToMeet, collectedToCall, runCarriedOn}

// putIn puts turn, a working run of swe's, in state. A person's question is put
// to ceo, and the run it waits on is on.
func (r *routerRig) putIn(t *testing.T, turn, state, on string) {
	t.Helper()
	forRun := sandbox.Ask{Question: "waits for another run",
		Wait: &sandbox.RunWait{Turn: on, Seat: "swe", Reason: "it holds the branch"}}
	inMeet := sandbox.Ask{Question: sandbox.MeetWaitQuestion, Meet: &sandbox.MeetWait{Meet: uuid.New()}}
	onCall := sandbox.Ask{Call: &sandbox.CallWait{Tool: "run_tests", Seq: 1}}
	switch state {
	case runInReview:
		r.runs.store = runsUnder{PendingStore: r.runs.store, status: sandbox.StatusResumed, turn: turn}
	case runAsksPerson:
		r.park(t, turn, sandboxtest.Question("staging or production?", sandbox.AskToRequester), "ceo")
	case runAwaitsRun:
		r.park(t, turn, forRun)
	case runWaitsInMeet:
		r.park(t, turn, inMeet)
	case runAwaitsCall:
		r.park(t, turn, onCall)
	case runAskedForRun:
		r.asks(t, turn, forRun)
	case collectedToRun:
		r.asks(t, turn, forRun)
		r.collects(t, turn)
	case collectedToMeet:
		r.asks(t, turn, inMeet)
		r.collects(t, turn)
	case collectedToCall:
		r.asks(t, turn, onCall)
		r.collects(t, turn)
	case runCarriedOn:
		r.park(t, turn, forRun)
		job := mustRow(t, r.store, turn).LaunchID
		if _, ok, err := r.store.ClaimWaitOver(t.Context(), turn, job, sandbox.Fence{}); err != nil || !ok {
			t.Fatalf("ClaimWaitOver = %v, %v", ok, err)
		}
	}
}

// asks records ask on turn's job, which works on.
func (r *routerRig) asks(t *testing.T, turn string, ask sandbox.Ask) {
	t.Helper()
	job := mustRow(t, r.store, turn).LaunchID
	if got, err := r.store.RecordAsk(t.Context(), turn, job, ask); err != nil || got != sandbox.AskRecorded {
		t.Fatalf("RecordAsk = %q, %v", got, err)
	}
}

// collects claims turn's job, which has ended, for its collection.
func (r *routerRig) collects(t *testing.T, turn string) {
	t.Helper()
	tail := sandbox.CompletionTail(mustRow(t, r.store, turn).LaunchID)
	if _, ok, err := r.store.ClaimForResume(t.Context(), turn, tail, sandbox.Fence{}); err != nil || !ok {
		t.Fatalf("ClaimForResume = %v, %v", ok, err)
	}
}

// parked parks turn's job, collected, on what it asked for.
func (r *routerRig) parked(t *testing.T, turn string) {
	t.Helper()
	if err := r.store.MarkAwaiting(t.Context(), turn,
		sandbox.Clarification{AskedAt: time.Now().UTC().Add(-time.Minute)}); err != nil {
		t.Fatalf("MarkAwaiting: %v", err)
	}
}

// recount has the seat's coordinator read turn's run again.
func (r *routerRig) recount(t *testing.T, turn string) {
	t.Helper()
	if err := r.e.sandbox.Load().coordinator.OnStarted(t.Context(),
		types.ExecutorLaunched{AgentHandle: "swe", TurnID: turn}); err != nil {
		t.Fatal(err)
	}
}

// writes is seat's message in run-1's conversation, on swe's inbox.
func (r *routerRig) writes(t *testing.T, seat string, seq uint64) *events.Event {
	t.Helper()
	return r.post(t, seat, "chat:C1", "stop, do not push that", seq)
}

// requesterIn is whom a run in state works for: ceo where it asks a person, who is
// then the one it asks, lead otherwise.
func requesterIn(state string) string {
	if state == runAsksPerson {
		return "ceo"
	}
	return "lead"
}

// pairChart is swe, an agent, with the four people who write to it: ceo, whom a
// question is put to, lead, whom every other run works for, boss, who leads swe,
// and peer, who is none of them.
func pairChart(r *routerRig) {
	chart := &org.Organization{Name: "Acme", Roles: []*org.Role{{Name: "SWE"},
		{Name: "Lead", Kind: org.KindHuman}, {Name: "Boss", Kind: org.KindHuman, Manages: []string{"swe"}},
		{Name: "CEO", Kind: org.KindHuman}, {Name: "Peer", Kind: org.KindHuman}}}
	r.e.epoch.current.Store(&Company{Org: chart, Models: r.e.Company().Models})
	r.e.notify.registry = notify.NewRegistry(chart)
}

// WHO GETS A MESSAGE THAT TWO OF A SEAT'S RUNS ARE ABOUT, FOR EVERY PAIR OF STATES
// (ADR-3065), written in run-1's conversation, whoever reads it, the seat's router or its
// dispatcher. A row is run-1's state, a column run-2's: the run it is filed on (1, 2) or
// waits for (w1, w2), or none (-). FIRST A RUN THAT CAN TAKE IT, run-1 of two; then one that
// waits; then one left to a person. Skipped (_) is what cannot occur: two runs share a
// conversation only while one waits on a person, whose answer is no wake below the cap. Where
// neither holds the seat, the router leaves the mail to the dispatcher, untold.
//
// Mutation: rank a waiting run by its relation alone, no better than one left to a
// person, only once it is parked, once it is carried on, or for its own calls too; rank
// a meet or a call alike at the cap and below it, in the router or the dispatcher; tell
// nobody at the cap, or of a run in review.
func TestEveryPairOfRunsAMessageIsAbout(t *testing.T) {
	t.Parallel()
	// The columns: working, review, person, run, meet, call, then a job that asked
	// for a run, one being collected to wait on a run, in a meet, on its call, and one
	// carried on.
	const (
		works    = "1  1  1  1  1  1  1  1  1  1  1"
		reviewed = "w1 w1 w1 w1 w1 w1 w1 w1 w1 w1 w1"
		asks     = "2  w2 -  w2 w2 w2 2  w2 w2 w2 w2"

		parked = "2  w2 w1 w1 w1 w1 w1 w1 w2 w2 w2"
		asked  = "2  w2 1  1  1  1  1  1  w2 w2 w2"
		// Below the cap a meet's wait ends with the mail, a call's by itself.
		waits    = "2  w2 w1 w1 w2 w2 w1 w1 w2 w2 w2"
		askedFor = "2  w2 1  1  w2 w2 1  1  w2 w2 w2"

		one  = "_  _  1  _  _  _  _  _  _  _  _"
		wone = "_  _  w1 _  _  _  _  _  _  _  _"
	)
	same := []string{one, wone, asks, wone, wone, wone, one, wone, wone, wone, wone}
	for name, c := range map[string]struct {
		conversation string // run-2's
		capped       bool
		routed       bool     // below the cap, the router reads before the dispatcher
		want         []string // a row for each state of run-1
	}{
		"the same conversation, at the cap":    {"chat:C1", true, false, same},
		"the same conversation, below the cap": {"chat:C1", false, false, same},
		"the same conversation, routed first":  {"chat:C1", false, true, same},
		"another conversation, at the cap": {"chat:C2", true, false,
			[]string{works, reviewed, asks, parked, parked, parked, asked, parked, reviewed, reviewed, reviewed}},
		"another conversation, below the cap": {"chat:C2", false, false,
			[]string{works, reviewed, asks, waits, reviewed, reviewed, askedFor, waits, reviewed, reviewed, reviewed}},
		"another conversation, routed first": {"chat:C2", false, true,
			[]string{works, reviewed, asks, waits, reviewed, reviewed, askedFor, waits, reviewed, reviewed, reviewed}},
	} {
		for i, first := range pairStates {
			want := strings.Fields(c.want[i])
			for j, second := range pairStates {
				if want[j] == "_" {
					continue
				}
				t.Run(name+", "+first+" and "+second, func(t *testing.T) {
					t.Parallel()
					checkPair(t, c.conversation, first, second, want[j], c.capped, c.routed)
				})
			}
		}
	}
}

// checkPair is one cell of [TestEveryPairOfRunsAMessageIsAbout], for each writer.
func checkPair(t *testing.T, conversation, first, second, want string, capped, routed bool) {
	t.Helper()
	ctx := t.Context()
	r := newRouterRigFor(t, requesterIn(first), "chat:C1")
	if !capped {
		besideRigOf(t, r, 3)
	}
	chartRigFor(t, r)
	pairChart(r)
	r.startRunFor(t, "run-2", conversation, requesterIn(second))
	if conversation != "chat:C1" {
		r.wroteIn(t, "run-2", "chat:C1")
	}
	// EACH WAITS FOR THE OTHER, the run a message about both may have to stop.
	r.putIn(t, "run-1", first, "run-2")
	r.putIn(t, "run-2", second, "run-1")
	if !capped {
		r.recount(t, "run-2")
	}

	state := map[string]string{"1": first, "w1": first, "2": second, "w2": second, "-": runAsksPerson}[want]
	asks := first == runAsksPerson || second == runAsksPerson && conversation == "chat:C1"
	held := holdsSeat([]sandbox.PendingRun{mustRow(t, r.store, "run-1"), mustRow(t, r.store, "run-2")})
	route := newSeatRoute()
	for n, by := range []string{"ceo", "lead", "boss", "peer"} {
		answers := by == "ceo" && asks
		if answers && !capped {
			continue
		}
		ev := r.writes(t, by, uint64(7+n))
		filed, told := "", ""
		switch {
		case capped && !held:
		case answers:
			told = runsAfterLine
		case want == "1" || want == "2":
			filed = "run-" + want
		case capped && !slices.Contains([]string{runInReview, collectedToRun, collectedToMeet, collectedToCall,
			runCarriedOn}, state):
			told = runsAfterLine
		}
		var at besideAnswer
		if capped || routed {
			r.e.routeSeat(ctx, "swe", r.subject, r.group, route)
		} else {
			var err error
			if at, err = r.e.beside(ctx, "swe", []*events.Event{ev}); err != nil {
				t.Fatal(err)
			}
		}
		for _, turn := range []string{"run-1", "run-2"} {
			if got := slices.Contains(r.idsOn(t, turn), ev.ID.String()); got != (turn == filed) {
				t.Errorf("%s's message is on %s: %v, want it on %q alone", by, turn, got, filed)
			}
		}
		if got := toldOf(r, ev); got != told {
			t.Errorf("%s is told %q as it is routed, want %q", by, got, told)
		}
		if capped || routed {
			continue
		}
		// THE KEY IT WAITS ASIDE UNDER: the conversation, where a run keeps it busy.
		key := conversationIdentityOf([]*events.Event{ev})
		switch {
		case want == "-":
			key = ""
		case (want == "2" || want == "w2") && conversation != "chat:C1":
			key = sandbox.RunKey("run-2")
		}
		if at.Key != key {
			t.Errorf("%s's message waits aside under %q, want %q", by, at.Key, key)
		}
	}
}

// idsOn is the id of every wake turn's record holds.
func (r *routerRig) idsOn(t *testing.T, turn string) []string {
	t.Helper()
	var out []string
	for _, n := range wakeItems(mustRow(t, r.store, turn).Steer.Notes) {
		for _, w := range n.Wake.Wakes {
			out = append(out, w.ID)
		}
	}
	return out
}

// A RUN THAT HAS ITS ANSWER AND WAITS FOR ITS SEAT TAKES NOTHING FROM THE ONE AT
// WORK: it goes on only as that one leaves, so what is written in its
// conversation about work the other does is the other's.
//
// Mutation: rank it by its relation alone, and this goes red.
func TestARunWithItsAnswerComesAfterTheOneAtWork(t *testing.T) {
	t.Parallel()
	r := newChartRig(t)
	pairChart(r)
	r.startRun(t, "run-2", "chat:C2")
	r.wroteIn(t, "run-2", "chat:C1")
	r.runs.store = runsUnder{PendingStore: r.store, status: sandbox.StatusAnswered, turn: "run-1"}
	ev := r.writes(t, "peer", 7)
	r.e.routeSeat(t.Context(), "swe", r.subject, r.group, newSeatRoute())
	if !slices.Contains(r.idsOn(t, "run-2"), ev.ID.String()) || len(r.idsOn(t, "run-1")) != 0 {
		t.Errorf("run-1 holds %v and run-2 %v, want the message on the run at work", r.idsOn(t, "run-1"),
			r.idsOn(t, "run-2"))
	}
}

// A STOP WRITTEN AS A RUN IS ABOUT TO WAIT FOR ANOTHER REACHES THAT OTHER ONE, and
// stays with it alone once the first is parked: kept for the first, it would
// arrive as the run it should stop has left.
//
// Mutation: count the wait only once it is parked, and a case goes red.
func TestAStopWrittenAsARunIsAboutToWaitReachesTheRunItWaitsFor(t *testing.T) {
	t.Parallel()
	for _, capped := range []bool{true, false} {
		for _, state := range []string{runAskedForRun, collectedToRun} {
			t.Run(state+", at the cap "+strconv.FormatBool(capped), func(t *testing.T) {
				t.Parallel()
				r := newRouterRigFor(t, "lead", "chat:C1")
				besideRigOf(t, r, 3)
				pairChart(r)
				r.startRunFor(t, "run-2", "chat:C2", "lead")
				r.wroteIn(t, "run-2", "chat:C1")
				r.putIn(t, "run-1", state, "run-2")
				r.recount(t, "run-2")
				ran := func() [][]string { return nil }
				route := newSeatRoute()
				if !capped {
					ran = subscribeBeside(t, r)
				}
				ev := r.writes(t, "lead", 7)
				look := func(when string) {
					if capped {
						r.e.routeSeat(t.Context(), "swe", r.subject, r.group, route)
					}
					if on1, on2 := r.idsOn(t, "run-1"), r.idsOn(t, "run-2"); len(on1) != 0 ||
						!slices.Equal(on2, []string{ev.ID.String()}) || len(ran()) != 0 {
						t.Errorf("%s run-1 holds %v, run-2 %v, and turns ran on %v; want the stop on run-2 alone",
							when, on1, on2, ran())
					}
				}
				look("before the park")
				if state == runAskedForRun {
					r.collects(t, "run-1")
				}
				r.parked(t, "run-1")
				r.recount(t, "run-1")
				look("once run-1 is parked")
			})
		}
	}
}
