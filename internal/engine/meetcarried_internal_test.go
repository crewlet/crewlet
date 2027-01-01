package engine

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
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

// A RUN WHOSE MARK LANDED, ITS ANSWER LOST, IS CARRIED ON ALL THE SAME: the next read of the
// message behind it has the seat's watch open its job.
//
// Mutation: ask for no watch where the run is found carried on.
func TestAMessageBehindARunCarriedOnIsNotLeftWithoutAJob(t *testing.T) {
	t.Parallel()
	r := newChartRig(t)
	r.runs.store = &lostMark{PendingStore: r.runs.store} // Before the seat's router reads it.
	inboxMeetRigOf(t, r, 2)
	jobs := opensJobs(r)
	r.parksIn(t, "run-1", r.meetOf(t, "run-1"))
	said := messageIn("boss", "chat:C9", "stop the release", 7, true)
	for _, read := range []string{"first", "next"} {
		if at, err := r.e.beside(t.Context(), "swe", []*events.Event{said}); err != nil || at.Key == "" {
			t.Fatalf("the %s read has the message wait under %q (%v), want behind the run", read, at.Key, err)
		}
	}
	waitFor(t, "the run's job to open", func() bool { return jobs.Load() > 0 })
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

// lostMark is a store whose first mark of a run carried on lands, its answer lost.
type lostMark struct {
	sandbox.PendingStore
	lost atomic.Bool
}

func (s *lostMark) HearInMeet(ctx context.Context, turn string, h sandbox.Hearing) (sandbox.HeardOutcome, error) {
	outcome, err := s.PendingStore.HearInMeet(ctx, turn, h)
	if err == nil && !s.lost.Swap(true) {
		return "", errors.New("no answer")
	}
	return outcome, err
}
