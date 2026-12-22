package engine

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// silentMeets is a fleet's meets, whose writes go unanswered while silent.
type silentMeets struct {
	coord.Meets
	silent bool
	// unread is silent for reads too.
	unread bool
}

func (s *silentMeets) Meet(ctx context.Context, id uuid.UUID) (coord.Meet, bool, error) {
	if s.unread {
		return coord.Meet{}, false, errors.New("the fleet's store is unreachable")
	}
	return s.Meets.Meet(ctx, id)
}

func (s *silentMeets) UpdateMeet(ctx context.Context, id uuid.UUID, apply func(coord.Meet) (coord.Meet, error)) (
	coord.Meet, bool, error) {
	if s.silent {
		return coord.Meet{}, false, errors.New("the fleet's store is unreachable")
	}
	return s.Meets.UpdateMeet(ctx, id, apply)
}

// fullMeetRig is swe's run-1 joined in a meet ops called, its record filled to
// the last wake it may hold where full, with the meets' own store.
func fullMeetRig(t *testing.T, full bool) (*routerRig, meet.Meet, *silentMeets) {
	t.Helper()
	ctx := t.Context()
	r, _ := besideRig(t)
	chart := &org.Organization{Name: "Acme", Roles: []*org.Role{{Name: "SWE"}, {Name: "Ops"},
		{Name: "Lead", Kind: org.KindHuman}}}
	r.e.epoch.current.Store(&Company{Org: chart})
	r.e.notify.registry = notify.NewRegistry(chart, nil)
	meets := &silentMeets{Meets: r.e.backends.Fleet}
	r.e.meets = meet.NewStore(meets)
	m, _, err := meet.Open(uuid.New(), meet.Call{Caller: meet.Caller{Seat: "ops", TurnID: "ops-turn"},
		Summary: "the canary"}, []meet.Participant{{Seat: "swe", State: meet.StateCalled}}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if m, _, err = m.Join("swe", meet.HowRun, r.job, "run-1", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := r.e.meets.Create(ctx, m); err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.FileWake(ctx, "run-1", sandbox.WakeFiling{Launch: r.job, Room: sandbox.RoomMeet,
		Wake: sandbox.SealedWake{ID: "joins", Sealed: []byte("sealed"), Units: 1},
		Meet: sandbox.MeetMove{ID: m.ID, Join: true}}); err != nil {
		t.Fatal(err)
	}
	for i := 0; full; i++ {
		_, err := r.store.FileWake(ctx, "run-1", sandbox.WakeFiling{Launch: r.job, Room: sandbox.RoomKept,
			Wake: sandbox.SealedWake{ID: "full-" + strconv.Itoa(i), Sealed: []byte("sealed"),
				Units: sandbox.MaxWakeItemUnits}})
		if errors.Is(err, sandbox.ErrWakesSpent) {
			break
		}
		if err != nil || i > sandbox.MaxTurnWakes {
			t.Fatalf("filling the run's record: %v after %d", err, i)
		}
	}
	return r, m, meets
}

// decide has swe's inbox decide msg, delivered to it as ev.
func (r *routerRig) decide(t *testing.T, ev *events.Event) queue.Result {
	t.Helper()
	got, decided := r.e.dispatchMeet(t.Context(), "swe", []*events.Event{ev},
		inbox.Conditions{Owned: true, TurnEngineReady: true, AdmitsTriggers: true}, inbox.Screening{})
	if !decided {
		t.Fatal("a meet's message was left to start a turn")
	}
	return got
}

// THE ENGINE'S WORD IN A MEET IS NEVER LOST ON A RUN WITH NO ROOM: a close is
// nobody's message, so nobody could be told the run did not get it, and the run
// would go on in a meet that is over. It waits aside for the run, unsettled, and
// is on its next job, which is out of the meet by it.
//
// Mutation: settle it as any other message the record refused, and this goes red.
func TestTheEnginesWordInAMeetWaitsForAFullRun(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, m, _ := fullMeetRig(t, true)
	closed, err := r.e.meets.Update(ctx, m.ID, func(cur meet.Meet) (meet.Meet, error) {
		next, _, _, err := closeWithWord(cur, "ops", meet.CloseOutcome, time.Now())
		return next, err
	})
	if err != nil {
		t.Fatal(err)
	}
	ev := events.New(meetFor("swe", closed.Message(closed.Seq, "", "", nil, "ops closed the meet", false, true)),
		events.TraceContext{})

	got := r.decide(t, ev)
	if got.Outcome != queue.OutcomeAside || got.Key != sandbox.RunKey("run-1") || r.e.meetSettled(ctx, "swe", ev) {
		t.Fatalf("a close a full run could not take came to %+v, settled %v; want it aside for the run", got,
			r.e.meetSettled(ctx, "swe", ev))
	}
	row := mustRow(t, r.store, "run-1")
	next := row
	next.LaunchID = ""
	if _, err := r.store.BeginLaunch(ctx, next, sandbox.Fence{}); err != nil {
		t.Fatal(err)
	}
	if mustRow(t, r.store, "run-1").LaunchID == row.LaunchID {
		t.Fatal("the relaunch kept the run's job")
	}
	if got := r.decide(t, ev); got.Outcome != queue.OutcomeAck {
		t.Fatalf("on the run's next job the close came to %+v, want it taken", got)
	}
	if !slices.Contains(r.idsOn(t, "run-1"), ev.ID.String()) || len(mustRow(t, r.store, "run-1").Meets) != 0 {
		t.Errorf("the next job holds the close: %v, and is in %d meets; want it held and the run in none",
			slices.Contains(r.idsOn(t, "run-1"), ev.ID.String()), len(mustRow(t, r.store, "run-1").Meets))
	}
}

// A WRITER WHOSE MESSAGE A RUN HAD NO ROOM FOR IS TOLD SO, THOUGH THE MEET'S RECORD
// DID NOT ANSWER AT FIRST: the message is not settled until they are, and is
// decided again. It holds up nothing meanwhile: it comes back behind the waiting
// mail, and the seat's inbox goes on.
//
// Mutation: settle it whatever the record answered, or defer it, and this goes
// red.
func TestAWriterIsToldOnceTheMeetsRecordAnswers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, m, meets := fullMeetRig(t, true)
	ev := events.New(meetFor("swe", m.Message(1, "ops", "ops-turn", nil, "is it green?", true, false)),
		events.TraceContext{})

	meets.silent = true
	if got := r.decide(t, ev); got.Outcome != queue.OutcomeNak || !got.NodeFault || r.e.meetSettled(ctx, "swe", ev) {
		t.Fatalf("with the writer untold the message came to %+v, settled %v; want it offered again, behind the waiting mail", got,
			r.e.meetSettled(ctx, "swe", ev))
	}
	meets.unread = true
	if got := r.decide(t, ev); got.Outcome != queue.OutcomeNak || !got.NodeFault {
		t.Fatalf("with the meet unread the message came to %+v, want it offered again, behind the waiting mail", got)
	}
	meets.silent, meets.unread = false, false
	if got := r.decide(t, ev); got.Outcome != queue.OutcomeAck || !r.e.meetSettled(ctx, "swe", ev) {
		t.Fatalf("with the writer told the message came to %+v, want it settled", got)
	}
	cur, err := r.e.meets.Get(ctx, m.ID)
	if err != nil || cur.Seq != m.Seq+1 {
		t.Errorf("the meet holds %d messages (%v), want the engine's one word to ops", cur.Seq-m.Seq, err)
	}
}

// A CLOSE HANDED TO A WAIT AS IT WAS CUT TAKES THE RUN OUT OF THE MEET: its
// delivery is settled, so nothing later would.
//
// Mutation: file the word as any other message, and the row still names the meet.
func TestACloseACutWaitWasHandedEndsTheMeetForItsRun(t *testing.T) {
	t.Parallel()
	r, m, _ := fullMeetRig(t, false)
	taken, err := r.store.TakeNotes(t.Context(), "run-1", sandbox.NoteTake{Launch: r.job,
		IDs:      []string{mustRow(t, r.store, "run-1").Steer.Notes[0].ID},
		Statuses: sandbox.ItemStatuses, Confirms: true,
		Read: sandbox.NoteRead{Phase: "execute", Boundary: "step", Launch: r.job, Take: "take-1"}})
	if err != nil || len(taken) != 1 {
		t.Fatalf("TakeNotes = %d, %v", len(taken), err)
	}
	ctx, cut := context.WithCancel(t.Context())
	defer cut()
	ended := make(chan error, 1)
	go func() {
		_, _, err := r.e.holdInMeet(ctx, "swe", "swe", "run-1", r.job, m.ID, time.Minute, nil)
		ended <- err
	}()
	(&meetRig{e: r.e}).listening(t, m.ID)
	r.e.meetListens.mu.Lock()
	cut()
	r.e.meetListens.held["swe"][m.ID][0].heard <- meetHeardMsg{
		msg:  m.Message(2, "", "", nil, "ops closed the meet", false, true),
		wake: steer.Wake{ID: "mw-2", Meet: m.ID.String(), Text: "ops closed the meet"}}
	r.e.meetListens.mu.Unlock()
	if err := <-ended; err == nil {
		t.Fatal("the cut wait ended with no error")
	}
	if row := mustRow(t, r.store, "run-1"); len(row.Meets) != 0 || !slices.Contains(r.idsOn(t, "run-1"), "mw-2") {
		t.Errorf("the run is in %d meets and holds %v, want it in none and told", len(row.Meets), r.idsOn(t, "run-1"))
	}
}
