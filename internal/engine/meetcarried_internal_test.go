package engine

import (
	"context"
	"errors"
	"strconv"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// inboxMeetRigOf is r's run-1 working on swe's seat, which its node holds, with a router and a
// store of meets; the seat's cap is limit.
func inboxMeetRigOf(t *testing.T, r *routerRig, limit int) (*routerRig, *sandbox.Coordinator) {
	t.Helper()
	r.e.meets = meet.NewStore(coordmem.NewFleet())
	r.e.runWaits.deliver = func(context.Context, sandbox.PendingRun) error { return nil }
	t.Cleanup(r.e.stopRunWaits)
	r.nodeHoldsSwe(t)
	coordinator := besideRigOf(t, r, limit, func(r *routerRig, o *sandbox.CoordinatorOptions) {
		o.Busy = r.e.seatRunsMoved
	})
	t.Cleanup(r.e.stopRouters)
	return r, coordinator
}

// meetOf is an open meet that lead called from a run at work, which may still speak there, swe
// in it through turn, whose row names it.
func (r *routerRig) meetOf(t *testing.T, turn string) meet.Meet {
	t.Helper()
	now, caller := time.Now().UTC(), "lead-of-"+turn
	if _, err := r.store.BeginLaunch(t.Context(), sandbox.PendingRun{TurnID: caller, AgentHandle: "lead", Role: "Lead",
		Harness: "claude-code", CreatedAt: now, ConversationKey: "chat:" + caller}, sandbox.Fence{}); err != nil {
		t.Fatal(err)
	}
	m, _, err := meet.Open(uuid.New(), meet.Call{Caller: meet.Caller{Seat: "lead", TurnID: caller},
		Summary: "the release plan", Conversation: mustRow(t, r.store, turn).ConversationKey},
		[]meet.Participant{{Seat: "swe", State: meet.StateCalled}}, now)
	if err == nil {
		m, _, err = m.Join("swe", meet.HowRun, mustRow(t, r.store, turn).LaunchID, turn, now)
	}
	if err == nil {
		err = r.e.meets.Create(t.Context(), m)
	}
	if err == nil {
		_, err = r.store.JoinMeet(t.Context(), turn, m.ID)
	}
	if err != nil {
		t.Fatalf("%s's meet: %v", turn, err)
	}
	return m
}

// parksIn has turn's job wait in m and end, and the seat's coordinator read so.
func (r *routerRig) parksIn(t *testing.T, turn string, m meet.Meet) {
	t.Helper()
	ctx := t.Context()
	if got, err := r.e.waitInMeet(ctx, turn, mustRow(t, r.store, turn).LaunchID, m.ID, true, waitBound); err != nil ||
		got.Ended != meetHoldParked {
		t.Fatalf("%s's park answered %+v, %v; want parked", turn, got, err)
	}
	if err := r.store.MarkAwaiting(ctx, turn, sandbox.Clarification{AskedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	r.recount(t, turn)
}

// carried reports whether turn, parked in a meet, is carried on.
func (r *routerRig) carried(t *testing.T, turn string) bool {
	t.Helper()
	wait := mustRow(t, r.store, turn).MeetWait
	return wait != nil && wait.Over()
}

// A MESSAGE READ AGAIN BEFORE THE JOB IT CARRIED A RUN ON TO HAS OPENED STARTS NO TURN BESIDE IT:
// a seat that moved meanwhile has its next node handed the message, which finds the run carried
// on already.
//
// Mutation: have mail wait behind a run only where this node carried it on.
func TestAMessageReadAgainWhileItsRunIsCarriedOnStartsNoTurn(t *testing.T) {
	t.Parallel()
	r, _ := inboxMeetRigOf(t, newChartRig(t), 2)
	r.parksIn(t, "run-1", r.meetOf(t, "run-1"))
	said := []*events.Event{messageIn("boss", "chat:C9", "stop the release", 7, true)}
	for _, reader := range []string{"the node that carries it on", "the seat's next node"} {
		at, err := r.e.beside(t.Context(), "swe", said)
		if err != nil || at.Key != sandbox.RunKey("run-1") {
			t.Fatalf("%s has the message wait under %q (%v), want behind run-1", reader, at.Key, err)
		}
		if !r.carried(t, "run-1") {
			t.Fatal("the lead's message did not carry the run on")
		}
		r.e.carriedMail.forgetSeat("swe")
	}
}

// afterListing is a store that has then run once, right after the seat's runs were next listed.
// A silent one does not answer for a run.
type afterListing struct {
	sandbox.PendingStore
	then   atomic.Pointer[func()]
	silent atomic.Bool
}

func (s *afterListing) Get(ctx context.Context, turn string) (sandbox.PendingRun, bool, error) {
	if s.silent.Load() {
		return sandbox.PendingRun{}, false, errSilent
	}
	return s.PendingStore.Get(ctx, turn)
}

func (s *afterListing) ListActiveForSeat(ctx context.Context, handle string) ([]sandbox.PendingRun, error) {
	listed, err := s.PendingStore.ListActiveForSeat(ctx, handle)
	if then := s.then.Swap(nil); then != nil {
		(*then)()
	}
	return listed, err
}

// A MESSAGE READ BESIDE A LISTING OLDER THAN WHAT IT DID STARTS NO TURN EITHER: the dispatcher lists
// the seat's runs, the router then carries the run on with the same message, and the dispatcher goes
// on with a run that, as it was listed, still waits for nothing it has. So it is once the run's next
// job has opened too, and where the record does not say, the message waits to be read again.
//
// Mutations, each red: go by the listing alone for a run that the same mail carried on before; take
// only a run whose next job has not opened for one that went on; take no answer for no; start a turn
// where the run is found parked no more.
func TestAMessageReadBesideAnOlderListingWaitsForTheRunItCarriedOn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		// other has another message carry the run on, opens its next job open by then.
		other, opens, silent bool
		want                 string
	}{
		"carried on":           {want: sandbox.RunKey("run-1")},
		"its next job open":    {opens: true, want: sandbox.RunKey("run-1")},
		"on by another, open":  {other: true, opens: true, want: sandbox.RunKey("run-1")},
		"its record not there": {silent: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newChartRig(t)
			store := &afterListing{PendingStore: r.runs.store} // Before the seat's router reads it.
			r.runs.store = store
			inboxMeetRigOf(t, r, 2)
			m := r.meetOf(t, "run-1")
			r.parksIn(t, "run-1", m)
			r.e.stopRouters()
			if tc.silent {
				tc.want = sandbox.UnreadMeetKey(m.ID)
			}
			said := []*events.Event{messageIn("boss", "chat:C9", "stop the release", 7, true)}
			listed, err := r.store.ListActiveForSeat(t.Context(), "swe")
			if err != nil {
				t.Fatal(err)
			}
			first := said
			if tc.other {
				first = []*events.Event{messageIn("boss", "chat:C9", "hold the release", 6, true)}
			}
			between := false
			router := func() {
				between = r.e.carryParked(t.Context(), "swe", listed, first, newRouteMemo()) && r.carried(t, "run-1")
				if tc.opens {
					r.carriedOn(t, "run-1")
				}
				store.silent.Store(tc.silent)
			}
			store.then.Store(&router)
			at, err := r.e.beside(t.Context(), "swe", said)
			if err != nil || at.Key != tc.want {
				t.Errorf("the message waits under %q (%v), want %q", at.Key, err, tc.want)
			}
			if !between {
				t.Error("the router didn't carry the run on between the dispatcher's listing and its answer")
			}
		})
	}
}

// opensJobs counts the jobs r's engine opens for run-1 as its wait is over, from before any is.
func opensJobs(r *routerRig) *atomic.Int64 {
	n := &atomic.Int64{}
	r.e.runWaits.deliver = func(_ context.Context, run sandbox.PendingRun) error {
		if run.TurnID == "run-1" {
			n.Add(1)
		}
		return nil
	}
	return n
}

// jobsOf has r's engine open the next job of a run as its wait is over, and counts them.
func jobsOf(r *routerRig) *atomic.Int64 {
	n := &atomic.Int64{}
	r.e.runWaits.deliver = func(ctx context.Context, run sandbox.PendingRun) error {
		if _, ok, err := r.store.ClaimWaitOver(ctx, run.TurnID, run.LaunchID, sandbox.Fence{}); err != nil || !ok {
			return err
		}
		next, _, err := r.store.Get(ctx, run.TurnID)
		if err != nil {
			return err
		}
		next.LaunchID = ""
		if _, err := r.store.BeginLaunch(ctx, next, sandbox.Fence{}); err != nil {
			return err
		}
		n.Add(1)
		return r.e.sandbox.Load().coordinator.OnStarted(ctx, types.ExecutorLaunched{AgentHandle: "swe", TurnID: run.TurnID})
	}
	return n
}

// A MESSAGE WHOSE RUN IS CARRIED ON WITHOUT AN ANSWER IS NOT LEFT BEHIND IT, whether the write landed
// or not: the run's next job opens, once, and the message is that job's. It is published once, and
// nobody reads again what waits aside for a run that is never carried on. The meet's next message is
// that job's too, and opens no other.
//
// Mutations, each red: have the message wait behind the run as if it had been carried on; ask for no
// watch of a run whose write has no answer, and the row that landed waits for the message's next read.
func TestAMessageWhoseRunIsCarriedOnWithoutAnAnswerIsReadByItsNextJob(t *testing.T) {
	t.Parallel()
	for name, lands := range map[string]bool{"the write landed": true, "it did not": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newChartRig(t)
			r.runs.store = &lostMark{PendingStore: r.runs.store, lands: lands} // Before the seat's router reads it.
			inboxMeetRigOf(t, r, 2)
			jobs := jobsOf(r)
			m := r.meetOf(t, "run-1")
			r.parksIn(t, "run-1", m)
			var aside atomic.Int64
			ran := subscribeBeside(t, r, countsAside(&aside))
			said := r.post(t, "boss", "chat:C9", "stop the release", 7)
			reads := func(id string) func() bool {
				return func() bool { return mustRow(t, r.store, "run-1").HoldsWake(id) }
			}
			waitFor(t, "the run's next job to have the message", reads(said.ID.String()))
			r.says(t, m, 2, "lead", "The API is ready.", "")
			waitFor(t, "that job to have the meet's message", reads(meetWakeID(m, 2, "swe")))
			if got := jobs.Load(); got != 1 || len(ran()) != 0 {
				t.Errorf("%d jobs opened and %d turns ran beside, want the one job alone", got, len(ran()))
			}
		})
	}
}

// A RUN WHOSE WRITE LANDED WITHOUT AN ANSWER OPENS ITS JOB AT ONCE, not as the message is read next.
//
// Mutation: ask for no watch where the write has no answer.
func TestARunCarriedOnWithoutAnAnswerOpensItsJobAtOnce(t *testing.T) {
	t.Parallel()
	r := newChartRig(t)
	r.runs.store = &lostMark{PendingStore: r.runs.store, lands: true} // Before the seat's router reads it.
	inboxMeetRigOf(t, r, 2)
	jobs := jobsOf(r)
	m := r.meetOf(t, "run-1")
	r.parksIn(t, "run-1", m)
	said := []*events.Event{messageIn("boss", "chat:C9", "stop the release", 7, true)}
	if at, err := r.e.beside(t.Context(), "swe", said); err != nil || at.Key != sandbox.UnreadMeetKey(m.ID) {
		t.Fatalf("the message waits under %q (%v), want to be read again", at.Key, err)
	}
	waitFor(t, "the run's job to open", func() bool { return jobs.Load() == 1 })
}

// refusedMark refuses every mark that carries a run on while down.
type refusedMark struct {
	sandbox.PendingStore
	down  atomic.Bool
	tries atomic.Int64
}

func (s *refusedMark) HearInMeet(ctx context.Context, turn string, h sandbox.Hearing) (sandbox.HeardOutcome, error) {
	if s.down.Load() {
		s.tries.Add(1)
		return "", errSilent
	}
	return s.PendingStore.HearInMeet(ctx, turn, h)
}

// A RUN THAT CANNOT BE CARRIED ON STOPS NONE OF THE SEAT'S OTHER MAIL: its own message waits, and is
// tried at a growing interval, while each of the others runs as it comes; the run is carried on, and
// the message its, once the write is taken.
//
// Mutation: have the message wait as for the seat's runs to be read, and the inbox is held for it.
func TestARunThatCannotBeCarriedOnStopsNoOtherMail(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newChartRig(t)
		store := &refusedMark{PendingStore: r.runs.store} // Before the seat's router reads it.
		r.runs.store = store
		_, c := inboxMeetRigOf(t, r, 2)
		m := r.meetOf(t, "run-1")
		r.parksIn(t, "run-1", m)
		store.down.Store(true)
		ran := subscribeBeside(t, r, routesMeets)
		r.post(t, "boss", "chat:C9", "stop the release", 7)
		synctest.Wait()
		if !c.AwaitsMeet("swe", m.ID) || c.AwaitsRuns(t.Context(), "swe") {
			t.Fatalf("its message waits with the meet %v, for the seat's runs %v; want the meet alone",
				c.AwaitsMeet("swe", m.ID), c.AwaitsRuns(t.Context(), "swe"))
		}
		const others = 10
		for i := range others {
			r.post(t, "peer", "chat:D"+strconv.Itoa(i), "a question", uint64(50+i))
			time.Sleep(time.Minute)
			synctest.Wait()
			if got := len(ran()); got != i+1 {
				t.Fatalf("%d of the %d other messages ran by a minute after the last came", got, i+1)
			}
		}
		if r.carried(t, "run-1") {
			t.Fatal("the premise: the run was carried on by a write the store refused")
		}
		// Every half a minute at most, by the message's wait and by the seat's router.
		if got := store.tries.Load(); got > 4*others+20 {
			t.Errorf("the write was tried %d times in %d minutes", got, others)
		}
		store.down.Store(false)
		time.Sleep(time.Minute)
		synctest.Wait()
		if !r.carried(t, "run-1") || c.AwaitsMeet("swe", m.ID) {
			t.Errorf("once the write is taken the run is carried on %v, its message waiting still %v; want it, and not",
				r.carried(t, "run-1"), c.AwaitsMeet("swe", m.ID))
		}
		if got := len(ran()); got != others {
			t.Errorf("%d turns ran, want the %d others' alone: the message is the run's", got, others)
		}
	})
}

// A RUN CARRIED ON BY A NODE GONE BEFORE ITS JOB OPENED GOES ON WITH ITS SEAT'S NEXT HOLDER,
// which opens the job as it recovers the seat: the message waits for that job and is read by it.
//
// Mutations, each red: watch no parked run of a seat recovered; or hold no key of one.
func TestARunCarriedOnGoesOnWhereItsNodeIsGone(t *testing.T) {
	t.Parallel()
	r, _ := inboxMeetRigOf(t, newChartRig(t), 2)
	jobs := opensJobs(r)
	r.parksIn(t, "run-1", r.meetOf(t, "run-1"))
	said := messageIn("boss", "chat:C9", "stop the release", 7, true)
	if at, err := r.e.beside(t.Context(), "swe", []*events.Event{said}); err != nil || at.Key == "" ||
		!r.carried(t, "run-1") {
		t.Fatalf("the message waits under %q (%v), want behind the run it carries on", at.Key, err)
	}
	// THE NEXT HOLDER KNOWS ONLY WHAT IS ON RECORD.
	r.e.stopRouters()
	r.e.stopRunWaits()
	waits := &r.e.runWaits
	waits.mu.Lock()
	waits.stopped, waits.delivered, waits.last = false, nil, nil
	waits.mu.Unlock()
	r.e.carriedMail.forgetSeat("swe")
	before := jobs.Load()

	ran := subscribeBeside(t, r, routesMeets)
	next := coordinatorOn(t, r, 2, func(r *routerRig, o *sandbox.CoordinatorOptions) {
		o.Busy, o.Unresumable, o.Parked = r.e.seatRunsMoved, r.e.parkedRunRecovered, r.e.runParked
	})
	at, err := r.q.Attachment(t.Context(), r.subject, r.group)
	if err != nil {
		t.Fatal(err)
	}
	if err := next.RecoverSeat(t.Context(), "swe", "node-b:1", 7, at, nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the next holder to open the run's job", func() bool { return jobs.Load() > before })
	if err := r.q.Publish(t.Context(), r.subject, said); err != nil {
		t.Fatal(err)
	}
	if got := ran(); len(got) != 0 {
		t.Fatalf("turns ran on %v beside the run the message carried on", got)
	}
	holder, was := sandbox.Fence{Owner: "node-b:1", Epoch: 7}, mustRow(t, r.store, "run-1")
	if _, ok, err := r.store.ClaimWaitOver(t.Context(), "run-1", was.LaunchID, holder); err != nil || !ok {
		t.Fatalf("ClaimWaitOver = %v, %v", ok, err)
	}
	was.LaunchID = ""
	if _, err := r.store.BeginLaunch(t.Context(), was, holder); err != nil {
		t.Fatal(err)
	}
	r.recount(t, "run-1")
	r.job = mustRow(t, r.store, "run-1").LaunchID
	if took := r.readWakes(t, 1).wakes; len(took) != 1 || took[0].ID != said.ID.String() {
		t.Errorf("the run's job took %v, want the message", took)
	}
}

// lostMark is a store whose first mark of a run carried on has no answer, landed or not.
type lostMark struct {
	sandbox.PendingStore
	lands bool
	lost  atomic.Bool
}

func (s *lostMark) HearInMeet(ctx context.Context, turn string, h sandbox.Hearing) (sandbox.HeardOutcome, error) {
	if s.lost.Swap(true) {
		return s.PendingStore.HearInMeet(ctx, turn, h)
	}
	if s.lands {
		if _, err := s.PendingStore.HearInMeet(ctx, turn, h); err != nil {
			return "", err
		}
	}
	return "", errors.New("no answer")
}
