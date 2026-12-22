package engine

import (
	"slices"
	"testing"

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
)

var pairStates = []string{runWorks, runInReview, runAsksPerson, runAwaitsRun, runWaitsInMeet}

// putIn puts turn, a working run of swe's, in state. A person's question is put
// to ceo.
func (r *routerRig) putIn(t *testing.T, turn, state string) {
	t.Helper()
	switch state {
	case runInReview:
		r.runs.store = runsUnder{PendingStore: r.runs.store, status: sandbox.StatusResumed, turn: turn}
	case runAsksPerson:
		r.park(t, turn, sandboxtest.Question("staging or production?", sandbox.AskToRequester), "ceo")
	case runAwaitsRun:
		r.park(t, turn, sandbox.Ask{Question: "waits for another run",
			Wait: &sandbox.RunWait{Turn: "run-9", Seat: "ops", Reason: "it holds the branch"}})
	case runWaitsInMeet:
		r.park(t, turn, sandbox.Ask{Question: sandbox.MeetWaitQuestion, Meet: &sandbox.MeetWait{Meet: uuid.New()}})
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
	r.e.notify.registry = notify.NewRegistry(chart, nil)
}

// WHO GETS A MESSAGE THAT TWO OF A SEAT'S RUNS ARE ABOUT, FOR EVERY PAIR OF STATES
// (ADR-3065, "How a wake is handed over"), written in run-1's conversation. A row
// is run-1's state, a column run-2's: the run it is filed on (1, 2) or waits for
// (w1, w2), or none (-). The answer itself goes to neither. Blank or skipped is
// what cannot occur: two runs share a conversation only while one waits on a
// person (ADR-0169, ADR-0176), and below the cap an answer is taken before the
// runs are asked ([Dispatcher.waitBeside]).
//
// Mutation: rank a run that waits on a person by its relation alone, rank another
// waiting one last too, tell nobody at the cap, or tell of a run in review.
func TestEveryPairOfRunsAMessageIsAbout(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		conversation string // run-2's
		want         [][]string
	}{
		"the same conversation": {"chat:C1", [][]string{
			{"", "", "1", "", ""},
			{"", "", "w1", "", ""},
			{"2", "w2", "-", "w2", "w2"},
			{"", "", "w1", "", ""},
			{"", "", "w1", "", ""},
		}},
		"another conversation": {"chat:C2", [][]string{
			{"1", "1", "1", "1", "1"},
			{"w1", "w1", "w1", "w1", "w1"},
			{"2", "w2", "-", "w2", "w2"},
			{"w1", "w1", "w1", "w1", "w1"},
			{"w1", "w1", "w1", "w1", "w1"},
		}},
	} {
		for i, first := range pairStates {
			for j, second := range pairStates {
				if c.want[i][j] == "" {
					continue
				}
				for _, capped := range []bool{true, false} {
					cell := name + ", " + first + " and " + second + ", below the cap"
					if capped {
						cell = name + ", " + first + " and " + second + ", at the cap"
					}
					t.Run(cell, func(t *testing.T) {
						t.Parallel()
						checkPair(t, c.conversation, first, second, c.want[i][j], capped)
					})
				}
			}
		}
	}
}

// checkPair is one cell of [TestEveryPairOfRunsAMessageIsAbout], for each writer.
func checkPair(t *testing.T, conversation, first, second, want string, capped bool) {
	t.Helper()
	ctx := t.Context()
	r := newRouterRigFor(t, requesterIn(first), "chat:C1")
	var coordinator *sandbox.Coordinator
	if !capped {
		coordinator = besideRigOf(t, r, 3)
	}
	chartRigFor(t, r)
	pairChart(r)
	r.startRunFor(t, "run-2", conversation, requesterIn(second))
	if conversation != "chat:C1" {
		r.wroteIn(t, "run-2", "chat:C1")
	}
	r.putIn(t, "run-1", first)
	r.putIn(t, "run-2", second)
	if !capped {
		if err := coordinator.OnStarted(ctx, types.ExecutorLaunched{AgentHandle: "swe", TurnID: "run-2"}); err != nil {
			t.Fatal(err)
		}
	}

	state := map[string]string{"1": first, "w1": first, "2": second, "w2": second, "-": runAsksPerson}[want]
	asks := first == runAsksPerson || second == runAsksPerson && conversation == "chat:C1"
	memo := newRouteMemo()
	for n, by := range []string{"ceo", "lead", "boss", "peer"} {
		answers := by == "ceo" && asks
		if answers && !capped {
			continue
		}
		ev := r.writes(t, by, uint64(7+n))
		filed, told := "", ""
		switch {
		case answers:
			told = runsAfterLine
		case want == "1" || want == "2":
			filed = "run-" + want
		case capped && state != runInReview:
			told = runsAfterLine
		}
		var at besideAnswer
		if capped {
			r.e.routeSeat(ctx, "swe", r.subject, r.group, memo)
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
		if capped {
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
	r.e.routeSeat(t.Context(), "swe", r.subject, r.group, newRouteMemo())
	if !slices.Contains(r.idsOn(t, "run-2"), ev.ID.String()) || len(r.idsOn(t, "run-1")) != 0 {
		t.Errorf("run-1 holds %v and run-2 %v, want the message on the run at work", r.idsOn(t, "run-1"),
			r.idsOn(t, "run-2"))
	}
}
