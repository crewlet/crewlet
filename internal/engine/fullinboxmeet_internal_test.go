package engine

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// inboxMeetRig is [inboxMeetRigOf] a rig of its own, the seat's cap two.
func inboxMeetRig(t *testing.T) (*routerRig, *sandbox.Coordinator) {
	t.Helper()
	return inboxMeetRigOf(t, newRouterRig(t), 2)
}

// says delivers message seq of m from from, of kind, to swe.
func (r *routerRig) says(t *testing.T, m meet.Meet, seq int, from, text string, kind types.MeetMessageKind) {
	t.Helper()
	if _, err := r.e.deliverMeet(t.Context(), m, m.Message(seq, from, "", nil, text, false, kind), meetWriter{},
		[]string{"swe"}); err != nil {
		t.Fatal(err)
	}
}

// runEnds ends turn's run, and has the seat's coordinator read so.
func (r *routerRig) runEnds(t *testing.T, turn string) {
	t.Helper()
	ctx := t.Context()
	run, decided, err := r.store.DecideEnding(ctx, turn, sandbox.Decision{
		License: sandbox.License{WhileIn: sandbox.Active, Launch: sandbox.EveryLaunch}})
	if err != nil || !decided {
		t.Fatalf("DecideEnding = %v, %v", decided, err)
	}
	if _, finished, err := r.store.Finish(ctx, turn, run.Ending.ID); err != nil || !finished {
		t.Fatalf("Finish = %v, %v", finished, err)
	}
	r.recount(t, turn)
}

// countsAside has d count in n what it sets aside, and decide the meets' messages.
func countsAside(n *atomic.Int64) func(*routerRig, *Dispatcher) {
	return func(r *routerRig, d *Dispatcher) {
		routesMeets(r, d)
		setAside := d.SetAside
		d.SetAside = func(ctx context.Context, handle string, at besideAnswer, evs []*events.Event) error {
			n.Add(int64(len(evs)))
			return setAside(ctx, handle, at, evs)
		}
	}
}

// A RUN PARKED IN A MEET HEARS IT THOUGH THE INBOX TAKES NO NEW MAIL: more waits aside on the
// run than the inbox keeps, none of it mail the run may be handed, and the run that alone can
// make room waits for a message that comes through this very inbox. The next message carries it
// on, and so does the closing word; what waited runs once the run is over.
//
// Mutations, each red: read the inbox only while a run holds the seat; follow the seat's runs
// only as the last one leaves its slot, and the inbox is read on for a seat with no run.
func TestARunParkedInAMeetHearsItThoughTheInboxTakesNone(t *testing.T) {
	t.Parallel()
	for name, said := range map[string]struct {
		from string
		kind types.MeetMessageKind
	}{"the next message": {from: "lead"}, "the closing word": {kind: types.MeetKindClosing}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, coordinator := inboxMeetRig(t)
			m := r.meetOf(t, "run-1")
			var aside atomic.Int64
			ran := subscribeBeside(t, r, countsAside(&aside))
			for i := range queue.MaxAside + 1 {
				r.postFor(t, "lead", bob, "chat:C1", "and this", uint64(100+i))
			}
			if got := aside.Load(); got != queue.MaxAside+1 || len(ran()) != 0 {
				t.Fatalf("%d messages wait aside and %d turns ran, want all %d waiting", got, len(ran()), queue.MaxAside+1)
			}
			r.parksIn(t, "run-1", m)
			if count := coordinator.SeatCount("swe"); count.Holding != 0 || count.Waiting != 1 {
				t.Fatalf("the seat counts %+v, want run-1 waiting and holding no slot", count)
			}
			if r.carried(t, "run-1") {
				t.Fatal("mail the run may not be handed carried it on")
			}
			r.says(t, m, 2, said.from, "The API is ready.", said.kind)
			waitFor(t, "the meet's message to carry the run on", func() bool {
				wait := mustRow(t, r.store, "run-1").MeetWait
				return wait != nil && wait.Heard != nil && wait.Heard.ID == meetWakeID(m, 2, "swe")
			})
			r.runEnds(t, "run-1")
			waitFor(t, "what waited on the run to run", func() bool { return len(ran()) > 0 })
			r.e.wakeRouters.mu.Lock()
			defer r.e.wakeRouters.mu.Unlock()
			if r.e.wakeRouters.running["swe"] != nil {
				t.Error("the inbox is still read for runs though the seat has none")
			}
		})
	}
}

// TWO RUNS PARKED IN MEETS, WITH THE LIST FULL FROM BOTH, EACH HEAR THEIRS: neither waits for
// the other to make room.
//
// Mutation: read the inbox for the first parked run alone, and the second hears nothing.
func TestTwoRunsParkedInMeetsEachHearTheirsThoughTheInboxTakesNone(t *testing.T) {
	t.Parallel()
	// ONE MORE THAN IT HAS AT WORK: at its cap the seat's inbox is held, and nothing waits aside.
	r, coordinator := inboxMeetRigOf(t, newRouterRig(t), 3)
	r.startRun(t, "run-2", "chat:C2")
	r.recount(t, "run-2")
	meets := map[string]meet.Meet{"run-1": r.meetOf(t, "run-1"), "run-2": r.meetOf(t, "run-2")}
	var aside atomic.Int64
	subscribeBeside(t, r, countsAside(&aside))
	for i := range queue.MaxAside + 1 {
		r.postFor(t, "lead", bob, "chat:C"+strconv.Itoa(1+i%2), "and this", uint64(100+i))
	}
	if got := aside.Load(); got != queue.MaxAside+1 {
		t.Fatalf("%d messages wait aside, want all %d", got, queue.MaxAside+1)
	}
	for turn, m := range meets {
		r.parksIn(t, turn, m)
	}
	if count := coordinator.SeatCount("swe"); count.Holding != 0 || count.Waiting != 2 {
		t.Fatalf("the seat counts %+v, want both runs waiting", count)
	}
	for turn, m := range meets {
		r.says(t, m, 2, "lead", "The API is ready.", "")
		waitFor(t, turn+" to hear its meet", func() bool { return r.carried(t, turn) })
	}
}

// WHAT CARRIES A PARKED RUN ON IS ALL THE INBOX IS READ FOR WHILE NO RUN HOLDS THE SEAT: a
// person's message for the run carries it on though the inbox takes none, and another meet's
// call is left for the dispatcher, never answered "at capacity" by a seat with room.
//
// Mutations, each red: carry on with meets' messages alone; decide every meet message there.
func TestTheInboxIsReadForAParkedRunAlone(t *testing.T) {
	t.Parallel()
	r, _ := inboxMeetRig(t)
	m := r.meetOf(t, "run-1")
	var aside atomic.Int64
	subscribeBeside(t, r, countsAside(&aside))
	for i := range queue.MaxAside + 1 {
		r.postFor(t, "lead", bob, "chat:C1", "and this", uint64(100+i))
	}
	r.parksIn(t, "run-1", m)

	other, _, err := meet.Open(uuid.New(), meet.Call{Caller: meet.Caller{Seat: "lead", TurnID: "lead-turn-2"},
		Summary: "the canary", Conversation: "chat:C7"}, []meet.Participant{{Seat: "swe", State: meet.StateCalled}},
		time.Now().UTC())
	if err == nil {
		other, _, err = other.Join("swe", meet.HowStarted, "swe-launch", "swe-other", time.Now().UTC())
	}
	if err == nil {
		err = r.e.meets.Create(t.Context(), other)
	}
	if err != nil {
		t.Fatal(err)
	}
	r.says(t, other, 1, "lead", "Is the canary green?", "")
	r.post(t, "lead", "chat:C1", "use staging, not production", 7)
	waitFor(t, "the person's message to carry the run on", func() bool { return r.carried(t, "run-1") })
	now, err := r.e.meets.Get(t.Context(), other.ID)
	if err != nil {
		t.Fatal(err)
	}
	if p, _ := now.Participant("swe"); p.State != meet.StateJoined {
		t.Errorf("swe is %+v in the other meet, want its place kept for the dispatcher", p)
	}
}

// refusesWake is a store whose records never take the wake refuses names.
type refusesWake struct {
	sandbox.PendingStore
	refuses func(id string) bool
}

func (s refusesWake) FileWake(ctx context.Context, turn string, f sandbox.WakeFiling) (sandbox.RunNote, error) {
	if s.refuses(f.Wake.ID) {
		return sandbox.RunNote{}, sandbox.ErrWakeTooLarge
	}
	return s.PendingStore.FileWake(ctx, turn, f)
}

// walksOn parks run-1 in m and carries it on for as long as its mail does, at most times: how
// many jobs opened, and the messages they took, in the order they took them.
func (r *routerRig) walksOn(t *testing.T, m meet.Meet, most int) (jobs int, took []string) {
	t.Helper()
	for r.parksIn(t, "run-1", m); r.carried(t, "run-1"); r.parksIn(t, "run-1", m) {
		if jobs++; jobs > most {
			t.Fatalf("more than %d jobs were opened", most)
		}
		r.carriedOn(t, "run-1")
		row := mustRow(t, r.store, "run-1")
		r.job = row.LaunchID
		items := 0
		for _, n := range wakeItems(row.Steer.Notes) {
			if n.For == r.job {
				items++
			}
		}
		if items == 0 {
			continue
		}
		for _, w := range r.readWakes(t, items).wakes {
			took = append(took, w.ID)
		}
	}
	return jobs, took
}

// A RUN THAT PARKS IN A MEET IS CARRIED ON BY WHAT WAITS FOR IT ALREADY, though nothing more
// arrives, and never for ever: each job takes what its record has room for, up to what a whole
// turn may hold, and what is left opens one job more at most. Then the run waits in its meet,
// and the rest runs as turns of its own once the run is over: nothing is left aside.
//
// Mutations, each red: hand back nothing as the run parks; carry on with every message handed
// back, whatever it carried on before; or with each once whatever the jobs took.
func TestWhatWaitsForARunCarriesItOnAsItParksInAMeetAndEnds(t *testing.T) {
	t.Parallel()
	r := newRouterRig(t)
	first := messageIn("lead", "chat:C1", "the one no job can take", 99, true)
	r.runs.store = refusesWake{PendingStore: r.runs.store, // Before the seat's router reads it.
		refuses: func(id string) bool { return id == first.ID.String() }}
	inboxMeetRigOf(t, r, 2)
	m := r.meetOf(t, "run-1")
	var aside atomic.Int64
	const waiting, perTurn = queue.MaxAside + 1, sandbox.MaxTurnWakes * sandbox.MaxItemWakes
	ran := subscribeBeside(t, r, countsAside(&aside))
	if err := r.q.Publish(t.Context(), r.subject, first); err != nil {
		t.Fatal(err)
	}
	for i := 1; i < waiting; i++ {
		r.post(t, "lead", "chat:C1", "and "+strconv.Itoa(i), uint64(100+i))
	}
	if got := aside.Load(); got != waiting {
		t.Fatalf("%d messages wait aside, want all %d", got, waiting)
	}
	jobs, handed := r.walksOn(t, m, 2*waiting)
	took := map[string]bool{}
	for _, id := range handed {
		took[id] = true
	}
	if len(took) != perTurn || took[first.ID.String()] {
		t.Errorf("the run's jobs took %d messages, want the %d a turn may hold, never the one refused", len(took), perTurn)
	}
	if most := sandbox.MaxTurnWakes/sandbox.MaxJobWakes + 1; jobs > most {
		t.Errorf("%d jobs were opened, want at most %d: one for each that takes some, and one more", jobs, most)
	}
	if got := ran(); len(got) != 0 {
		t.Fatalf("turns ran on %v beside the run that is parked on their conversation", got)
	}
	r.runEnds(t, "run-1")
	worked := func() map[string]int {
		times := map[string]int{}
		for _, ids := range ran() {
			for _, id := range ids {
				times[id]++
			}
		}
		return times
	}
	waitFor(t, "every message no job took to run", func() bool { return len(worked()) >= waiting-perTurn })
	for id, times := range worked() {
		if times != 1 || took[id] {
			t.Errorf("message %s ran %d times as a turn, taken by a job: %v; want once each, none that a job took",
				id, times, took[id])
		}
	}
	if n, err := r.q.Readmit(t.Context(), r.subject, r.group, "chat:C1"); err != nil || n != 0 {
		t.Errorf("%d messages still wait aside (%v), want none", n, err)
	}
}

// EVERY MESSAGE THAT WAITED FOR THE RUN IS WORKED ONCE, IN THE ORDER IT WAS SENT: the first go
// to the run's jobs, as many as a whole turn may hold, and the rest to turns of their own once
// it is over.
//
// Mutations, each red: hand back nothing as the run parks; carry on with each message once
// whatever the jobs took.
func TestWhatWaitedForARunParkedInAMeetIsWorkedOnceInOrder(t *testing.T) {
	t.Parallel()
	r, _ := inboxMeetRig(t)
	m := r.meetOf(t, "run-1")
	var aside atomic.Int64
	const waiting, perTurn = queue.MaxAside + 1, sandbox.MaxTurnWakes * sandbox.MaxItemWakes
	ran := subscribeBeside(t, r, countsAside(&aside))
	var sent []string
	for i := range waiting {
		sent = append(sent, r.post(t, "lead", "chat:C1", "and "+strconv.Itoa(i), uint64(100+i)).ID.String())
	}
	if got := aside.Load(); got != waiting {
		t.Fatalf("%d messages wait aside, want all %d", got, waiting)
	}
	if _, took := r.walksOn(t, m, waiting); !slices.Equal(took, sent[:perTurn]) {
		t.Errorf("the run's jobs took %d messages, want the first %d in order", len(took), perTurn)
	}
	r.runEnds(t, "run-1")
	rest := func() []string { return slices.Concat(ran()...) }
	waitFor(t, "the rest to run", func() bool { return len(rest()) >= waiting-perTurn })
	if got := rest(); !slices.Equal(got, sent[perTurn:]) {
		t.Errorf("turns ran on %d messages after the run, want the last %d in order, once each", len(got), waiting-perTurn)
	}
	if n, err := r.q.Readmit(t.Context(), r.subject, r.group, "chat:C1"); err != nil || n != 0 {
		t.Errorf("%d messages still wait aside (%v), want none", n, err)
	}
}

// A RUN WHOSE WAITING MAIL CARRIES IT ON NO MORE IS STILL CARRIED ON BY ITS MEET, its next
// message and, where nobody speaks, the closing word the engine sends an idle one: with the
// list full of mail that a job of the run was offered and did not take. And a claim given
// back, its box not having come up, leaves the run to be carried on by that mail still: it
// counts only once a job opened.
//
// Mutations, each red: hold a meet's messages to the guard too; read the inbox only while a
// run holds the seat; forget what carried the run on as its claim is given back.
func TestAMeetCarriesOnARunThatItsWaitingMailCarriesOnNoMore(t *testing.T) {
	t.Parallel()
	for name, said := range map[string]struct {
		from string
		kind types.MeetMessageKind
	}{"the next message": {from: "lead"}, "the closing word": {kind: types.MeetKindClosing}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newRouterRig(t)
			r.runs.store = refusesWake{PendingStore: r.runs.store, refuses: func(string) bool { return true }}
			inboxMeetRigOf(t, r, 2)
			m := r.meetOf(t, "run-1")
			var aside atomic.Int64
			subscribeBeside(t, r, countsAside(&aside))
			for i := range queue.MaxAside + 1 {
				r.post(t, "lead", "chat:C1", "and "+strconv.Itoa(i), uint64(100+i))
			}
			if got := aside.Load(); got != queue.MaxAside+1 {
				t.Fatalf("%d messages wait aside, want all %d", got, queue.MaxAside+1)
			}
			r.parksIn(t, "run-1", m)
			if !r.carried(t, "run-1") {
				t.Fatal("what waited for the run did not carry it on")
			}
			job := mustRow(t, r.store, "run-1").LaunchID
			if _, ok, err := r.store.ClaimWaitOver(ctx, "run-1", job, sandbox.Fence{}); err != nil || !ok {
				t.Fatalf("ClaimWaitOver = %v, %v", ok, err)
			}
			if ok, err := r.store.ReleaseClaim(ctx, "run-1",
				sandbox.Release{Launch: job, To: sandbox.StatusAwaiting}); err != nil || !ok {
				t.Fatalf("ReleaseClaim = %v, %v", ok, err)
			}
			r.recount(t, "run-1")
			if !r.carried(t, "run-1") {
				t.Fatal("the run is carried on no more though no job of it opened")
			}

			r.carriedOn(t, "run-1")
			r.parksIn(t, "run-1", m)
			if r.carried(t, "run-1") {
				t.Fatal("mail a job was offered and did not take carried the run on again")
			}
			r.says(t, m, 2, said.from, "The API is ready.", said.kind)
			waitFor(t, "the meet to carry the run on", func() bool { return r.carried(t, "run-1") })
		})
	}
}

// A MESSAGE SET ASIDE WHILE THE RUN PARKS IS NOT LEFT BEHIND: the park is on the run's record
// before its mail is handed back, and the handler that was setting one aside meanwhile has it
// handed back too, so it carries the run on.
//
// Mutation: hand back only what waits aside by then (the queue's readmits), or hand it back
// before the park is recorded, and the run stays parked beside its mail.
func TestAMessageSetAsideWhileTheRunParksCarriesItOn(t *testing.T) {
	t.Parallel()
	r, _ := inboxMeetRig(t)
	m := r.meetOf(t, "run-1")
	parks := sync.OnceFunc(func() { r.parksIn(t, "run-1", m) }) // The run's own doing, not the handler's.
	subscribeBeside(t, r, routesMeets, func(r *routerRig, d *Dispatcher) {
		setAside := d.SetAside
		d.SetAside = func(ctx context.Context, handle string, at besideAnswer, evs []*events.Event) error {
			parks()
			return setAside(ctx, handle, at, evs)
		}
	})
	r.post(t, "lead", "chat:C1", "use staging, not production", 7)
	waitFor(t, "the message to carry the run on", func() bool { return r.carried(t, "run-1") })
}

// A LEAD'S MESSAGE THAT CARRIES THE PARKED RUN ON STARTS NO TURN OF ITS OWN BESIDE IT, whichever
// of the dispatcher and the router reads it first: it waits for the job it opens.
//
// Mutation: answer that the mail waits behind the run only where this very read carried it on,
// and a round goes red.
func TestALeadsMessageThatCarriesARunOnStartsNoTurnBesideIt(t *testing.T) {
	t.Parallel()
	for round := range 12 {
		t.Run(fmt.Sprint(round), func(t *testing.T) {
			t.Parallel()
			r, _ := inboxMeetRigOf(t, newChartRig(t), 2)
			r.parksIn(t, "run-1", r.meetOf(t, "run-1"))
			said := messageIn("boss", "chat:C9", "stop the release", 7, true)
			if round%2 == 0 { // The router first, or the two as they come.
				listed, err := r.store.ListActiveForSeat(t.Context(), "swe")
				if err != nil || !r.e.carryParked(t.Context(), "swe", listed, []*events.Event{said}, newRouteMemo()) {
					t.Fatalf("the router's read failed: %v", err)
				}
				if !r.carried(t, "run-1") {
					t.Fatal("the lead's message did not carry the run on")
				}
			}
			ran := subscribeBeside(t, r, routesMeets)
			if err := r.q.Publish(t.Context(), r.subject, said); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the lead's message to carry the run on", func() bool { return r.carried(t, "run-1") })
			if got := ran(); len(got) != 0 {
				t.Errorf("a turn ran on %v beside the run the message carried on", got)
			}
		})
	}
}

// A MEET'S MESSAGE READ BY THE DISPATCHER AND THE ROUTER AT ONCE CARRIES THE RUN ON ONCE, and
// neither answers that the seat is busy or at capacity.
//
// Mutation: take a message the run heard before for one it did not hear
// ([sandbox.PendingStore.HearInMeet]), and a round goes red.
func TestAMeetsMessageReadTwiceAtOnceCarriesTheRunOnOnce(t *testing.T) {
	t.Parallel()
	for round := range 12 {
		t.Run(fmt.Sprint(round), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, _ := inboxMeetRig(t)
			m := r.meetOf(t, "run-1")
			r.parksIn(t, "run-1", m)
			listed, err := r.store.ListActiveForSeat(ctx, "swe")
			if err != nil {
				t.Fatal(err)
			}
			evs := []*events.Event{events.New(meetFor("swe", m.Message(2, "lead", "", nil, "The API is ready.", false, "")),
				events.TraceContext{})}
			start := make(chan struct{})
			var both sync.WaitGroup
			var got queue.Result
			both.Go(func() {
				<-start
				r.e.routeMeets(ctx, "swe", listed, evs, newRouteMemo())
			})
			both.Go(func() {
				<-start
				conds := inbox.Conditions{Owned: true, TurnEngineReady: true, AdmitsTriggers: true}
				_, got, _ = r.e.dispatchMeet(ctx, "swe", evs, conds, inbox.Screen(conds, evs))
			})
			close(start)
			both.Wait()
			if wait := mustRow(t, r.store, "run-1").MeetWait; wait == nil || wait.Heard == nil ||
				wait.Heard.ID != evs[0].ID.String() {
				t.Errorf("the run's wait is %+v, want it to have heard the message", wait)
			}
			if got.Outcome != queue.OutcomeAck {
				t.Errorf("the dispatcher answered %+v, want the message settled", got)
			}
			now, err := r.e.meets.Get(ctx, m.ID)
			if err != nil {
				t.Fatal(err)
			}
			if p, _ := now.Participant("swe"); p.State != meet.StateJoined || now.Seq != m.Seq {
				t.Errorf("swe is %+v and the meet at message %d, want it joined and nothing said of it", p, now.Seq)
			}
		})
	}
}
