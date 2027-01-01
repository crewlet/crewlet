package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/tools"
)

// silentMeets is a fleet's meets, whose writes go unanswered while silent.
type silentMeets struct {
	coord.Meets
	silent bool
	// unread is silent for reads too.
	unread bool
	// looks are the alarms of the rig's coordinator, which the case fires.
	looks *looks
}

// meetWaitsUnread reports whether got has swe's message of m wait for the store to answer.
func meetWaitsUnread(got queue.Result, m meet.Meet) bool {
	return got.Outcome == queue.OutcomeAside && got.Key == sandbox.UnreadMeetKey(m.ID)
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
// the last message of a meet it may hold where full, with the meets' own store.
func fullMeetRig(t *testing.T, full bool) (*routerRig, meet.Meet, *silentMeets) {
	t.Helper()
	ctx := t.Context()
	alarms := &looks{}
	r, _ := besideRigCapped(t, 2, func(_ *routerRig, o *sandbox.CoordinatorOptions) { o.After = alarms.after })
	chart := &org.Organization{Name: "Acme", Roles: []*org.Role{{Name: "SWE"}, {Name: "Ops"},
		{Name: "Lead", Kind: org.KindHuman}}}
	r.e.epoch.current.Store(&Company{Org: chart})
	r.e.notify.registry = notify.NewRegistry(chart)
	meets := &silentMeets{Meets: r.e.backends.Fleet, looks: alarms}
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
		_, err := r.store.FileWake(ctx, "run-1", sandbox.WakeFiling{Launch: r.job, Room: sandbox.RoomMeet,
			Wake: sandbox.SealedWake{ID: "full-" + strconv.Itoa(i), Sealed: []byte("sealed"),
				Units: sandbox.MaxWakeItemUnits}})
		if errors.Is(err, sandbox.ErrWakesSpent) {
			break
		}
		if err != nil || i > sandbox.MaxMeetWakes {
			t.Fatalf("filling the run's record: %v after %d", err, i)
		}
	}
	return r, m, meets
}

// fillOthers fills run-1's record to the last wake it may hold of what is no meet's.
func fillOthers(t *testing.T, r *routerRig) {
	t.Helper()
	for i := range sandbox.MaxJobWakes {
		if _, err := r.store.FileWake(t.Context(), "run-1", sandbox.WakeFiling{Launch: r.job, Room: sandbox.RoomKept,
			Wake: sandbox.SealedWake{ID: "busy-" + strconv.Itoa(i), Sealed: []byte("sealed"),
				Units: sandbox.MaxWakeItemUnits}}); err != nil {
			t.Fatalf("filling the run's record: %v after %d", err, i)
		}
	}
}

// A BUSY THREAD COSTS A MEET NO MESSAGE: a run whose record holds every other wake it
// may, none of them read while its job works, is handed the meet's whole budget at
// its widest, and no writer is told that a message did not reach it.
//
// Mutation: hold a meet's messages to the room of the others, or their seals to half
// of theirs, and this goes red.
func TestABusyThreadCostsAMeetNoMessage(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, m, _ := fullMeetRig(t, false)
	fillOthers(t, r)
	// SIX BYTES A CHARACTER in its seal, which writes the words as JSON does.
	widest := strings.Repeat("<", steer.MaxWakeRunes)
	for seq := 1; seq <= meet.MessageBudget; seq++ {
		ev := events.New(meetFor("swe", m.Message(seq, "ops", "ops-turn", nil, widest, true, "")),
			events.TraceContext{})
		got := r.decide(t, ev)
		if filed := slices.Contains(r.idsOn(t, "run-1"), ev.ID.String()); got.Outcome != queue.OutcomeAck || !filed {
			t.Fatalf("message %d of the meet came to %+v, on the run's record %v; want it there", seq, got, filed)
		}
	}
	if cur, err := r.e.meets.Get(ctx, m.ID); err != nil || cur.Seq != m.Seq {
		t.Errorf("the engine said %d words in the meet (%v), want none: every message reached the run",
			cur.Seq-m.Seq, err)
	}
}

// decide has swe's inbox decide msg, delivered to it as ev.
func (r *routerRig) decide(t *testing.T, ev *events.Event) queue.Result {
	t.Helper()
	_, got, decided := r.e.dispatchMeet(t.Context(), "swe", []*events.Event{ev},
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
		return closedBy(cur, "ops")
	})
	if err != nil {
		t.Fatal(err)
	}
	ev := events.New(meetFor("swe", closingWord(closed, "swe")), events.TraceContext{})

	got := r.decide(t, ev)
	if got.Outcome != queue.OutcomeAside || got.Key != sandbox.MeetWordKey("run-1") || r.e.meetSettled(ctx, "swe", ev) {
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
// decided again. It holds up nothing meanwhile: it waits aside, and the seat's inbox
// goes on.
//
// Mutation: settle it whatever the record answered, or defer it, and this goes
// red.
func TestAWriterIsToldOnceTheMeetsRecordAnswers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, m, meets := fullMeetRig(t, true)
	ev := events.New(meetFor("swe", m.Message(1, "ops", "ops-turn", nil, "is it green?", true, "")),
		events.TraceContext{})

	meets.silent = true
	if got := r.decide(t, ev); !meetWaitsUnread(got, m) || r.e.meetSettled(ctx, "swe", ev) {
		t.Fatalf("with the writer untold the message came to %+v, settled %v; want it waiting for the record", got,
			r.e.meetSettled(ctx, "swe", ev))
	}
	meets.looks.fire(t) // The record is read, and a write still refused.
	meets.unread = true
	if got := r.decide(t, ev); !meetWaitsUnread(got, m) {
		t.Fatalf("with the meet unread the message came to %+v, want it waiting for the record", got)
	}
	meets.silent, meets.unread = false, false
	meets.looks.fire(t)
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
		_, _, err := r.e.holdInMeet(ctx, "swe", "swe", "run-1", r.job, m.ID, time.Minute)
		ended <- err
	}()
	(&meetRig{e: r.e}).listening(t, m.ID)
	r.e.meetListens.mu.Lock()
	cut()
	r.e.meetListens.held["swe"][m.ID][0].heard <- meetHeardMsg{
		msg:  m.Message(2, "", "", nil, "ops closed the meet", false, types.MeetKindClosing),
		wake: steer.Wake{ID: "mw-2", Meet: m.ID.String(), Text: "ops closed the meet"}}
	r.e.meetListens.mu.Unlock()
	if err := <-ended; err == nil {
		t.Fatal("the cut wait ended with no error")
	}
	if row := mustRow(t, r.store, "run-1"); len(row.Meets) != 0 || !slices.Contains(r.idsOn(t, "run-1"), "mw-2") {
		t.Errorf("the run is in %d meets and holds %v, want it in none and told", len(row.Meets), r.idsOn(t, "run-1"))
	}
}

// closes is ops closing m on the record, and the engine's word of it.
func closes(t *testing.T, r *routerRig, m meet.Meet) *events.Event {
	t.Helper()
	closed, err := r.e.meets.Update(t.Context(), m.ID, func(cur meet.Meet) (meet.Meet, error) {
		return closedBy(cur, "ops")
	})
	if err != nil {
		t.Fatal(err)
	}
	return events.New(meetFor("swe", closingWord(closed, "swe")), events.TraceContext{})
}

// leavingRuns is a run store told that a run leaves a meet before the row says so.
type leavingRuns struct {
	sandbox.PendingStore
	leaving func()
}

func (s leavingRuns) LeaveMeet(ctx context.Context, turnID string, id uuid.UUID) (bool, error) {
	s.leaving()
	return s.PendingStore.LeaveMeet(ctx, turnID, id)
}

// A CLOSE IS HEARD ONCE, THOUGH ITS WORD COMES AS A HELD WAIT READS IT OFF THE
// RECORD: the wait listens until the run is out of the meet, so the word is handed
// to it or finds nobody there, and is no note for the run to read again.
//
// Mutation: take the run out of the meet once the wait stopped listening, and this
// goes red.
func TestACloseThatComesAsAWaitReadsItOffTheRecordIsHeardOnce(t *testing.T) {
	t.Parallel()
	r, m, _ := fullMeetRig(t, false)
	word := closes(t, r, m)
	run := mustRow(t, r.store, "run-1")
	r.runs.store = leavingRuns{PendingStore: r.store, leaving: sync.OnceFunc(func() { r.decide(t, word) })}
	got, err := r.e.holdMeetWait(t.Context(), run, m.ID, "swe", time.Minute)
	if err != nil || got.Ended != meetHeard || len(got.Heard) != 1 || got.Heard[0].msg.Kind != types.MeetKindClosing {
		t.Fatalf("the wait answered %+v, %v; want it to hear the close once", got, err)
	}
	if !r.e.meetSettled(t.Context(), "swe", word) || slices.Contains(r.idsOn(t, "run-1"), word.ID.String()) {
		t.Errorf("the word is settled %v and on the run's record %v, want it settled and heard by the wait alone",
			r.e.meetSettled(t.Context(), "swe", word), slices.Contains(r.idsOn(t, "run-1"), word.ID.String()))
	}
	if row := mustRow(t, r.store, "run-1"); len(row.Meets) != 0 {
		t.Errorf("the run that heard the close is still in %v", row.Meets)
	}
}

// A MEMBER'S LAST MESSAGE IS NEVER LOST TO THE CLOSE THAT FOLLOWS IT: decided once
// the meet is over, it has no writer to be told that the run's record is full, so
// it waits for the run's next job as the close does; and one the close overtook,
// since the meet's record did not answer for it at first, still finds the run,
// whose row no longer names the meet.
//
// Mutation: settle a message whose writer is past telling, or match a run in a
// closed meet by its row alone, and a case goes red.
func TestAMembersLastMessageReachesTheRunThoughTheMeetIsOver(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ full, closeFirst bool }{
		"the record full, the message handed back first": {full: true},
		"the record full, the close handed back first":   {full: true, closeFirst: true},
		"the close overtook the message":                 {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, m, meets := fullMeetRig(t, c.full)
			last := events.New(meetFor("swe", m.Message(1, "ops", "ops-turn", nil, "do not deploy before 17:00",
				false, "")), events.TraceContext{})
			word := closes(t, r, m)
			if !c.full {
				meets.unread = true
				if got := r.decide(t, last); !meetWaitsUnread(got, m) {
					t.Fatalf("with the meet unread the message came to %+v, want it waiting for the record", got)
				}
				meets.unread = false
				meets.looks.fire(t)
				r.decide(t, word)
				if row := mustRow(t, r.store, "run-1"); len(row.Meets) != 0 {
					t.Fatalf("the close left the run in %d meets", len(row.Meets))
				}
				r.decide(t, last)
			} else {
				for _, ev := range []*events.Event{last, word} {
					if got := r.decide(t, ev); got.Outcome != queue.OutcomeAside ||
						got.Key != sandbox.MeetWordKey("run-1") || r.e.meetSettled(t.Context(), "swe", ev) {
						t.Fatalf("a full run's message of a closed meet came to %+v, want it aside for the run", got)
					}
				}
				next := mustRow(t, r.store, "run-1")
				next.LaunchID = ""
				if _, err := r.store.BeginLaunch(t.Context(), next, sandbox.Fence{}); err != nil {
					t.Fatal(err)
				}
				back := []*events.Event{last, word}
				if c.closeFirst {
					slices.Reverse(back)
				}
				for _, ev := range back {
					r.decide(t, ev)
				}
			}
			for what, ev := range map[string]*events.Event{"the message": last, "the close": word} {
				if !slices.Contains(r.idsOn(t, "run-1"), ev.ID.String()) || !r.e.meetSettled(t.Context(), "swe", ev) {
					t.Errorf("%s is on the run %v and settled %v, want both", what,
						slices.Contains(r.idsOn(t, "run-1"), ev.ID.String()), r.e.meetSettled(t.Context(), "swe", ev))
				}
			}
		})
	}
}

// A RUN THAT WAITS IN A MEET HEARS THE WORD SET ASIDE FOR IT, HELD OR PARKED: "swe
// did not get your message" waits for a full run's next job, and the run then waits
// for the very answer that will never come. What else waits on the run stays
// aside: handed back with it, what its record cannot take would end every wait.
//
// Mutation: hand nothing back as either wait starts, or hand back all that waits
// on the run, and a case goes red.
func TestAWaitInAMeetHearsTheWordSetAsideForItsRun(t *testing.T) {
	t.Parallel()
	for _, park := range []bool{false, true} {
		t.Run("parked "+strconv.FormatBool(park), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, m, _ := fullMeetRig(t, true)
			key := sandbox.MeetWordKey("run-1")
			word := events.New(meetFor("swe", m.Message(2, "", "", []string{"swe"}, "ops did not get message 1",
				false, "")), events.TraceContext{})
			other := events.New(meetFor("swe", m.Message(3, "", "", nil, "other", false, "")), events.TraceContext{})
			var mu sync.Mutex
			came := map[string][]queue.Result{}
			seen := func(ev *events.Event) []queue.Result {
				mu.Lock()
				defer mu.Unlock()
				return slices.Clone(came[ev.ID.String()])
			}
			inboxOf := func(ctx context.Context, evs []*events.Event) queue.Result {
				got := queue.Aside(sandbox.RunKey("run-1"), "it waits on the run")
				if evs[0].ID != other.ID {
					_, got, _ = r.e.dispatchMeet(ctx, "swe", evs,
						inbox.Conditions{Owned: true, TurnEngineReady: true, AdmitsTriggers: true}, inbox.Screening{})
				}
				mu.Lock()
				defer mu.Unlock()
				came[evs[0].ID.String()] = append(came[evs[0].ID.String()], got)
				return got
			}
			if err := r.q.SubscribeBatch(ctx, r.subject, r.group, inboxOf, notify.KeyOf, nil); err != nil {
				t.Fatal(err)
			}
			for _, ev := range []*events.Event{other, word} {
				if err := r.q.Publish(ctx, r.subject, ev); err != nil {
					t.Fatal(err)
				}
				eventually(t, "the mail to be set aside", func() bool { return len(seen(ev)) == 1 })
			}
			if got := seen(word)[0]; got.Outcome != queue.OutcomeAside || got.Key != key {
				t.Fatalf("the engine's word to a full run came to %+v, want it aside under %s", got, key)
			}

			// THE FULL RECORD READ, or its waiting items end a held wait by themselves.
			run := mustRow(t, r.store, "run-1")
			readAll(t, r.store, run.TurnID)
			if park {
				if _, err := r.e.parkInMeet(ctx, run, m, "swe", time.Minute); err != nil {
					t.Fatal(err)
				}
				eventually(t, "the parked run to be carried on by the word", func() bool {
					wait := mustRow(t, r.store, "run-1").MeetWait
					return wait != nil && wait.Heard != nil && wait.Heard.ID == word.ID.String()
				})
			} else {
				heard, ended, err := r.e.holdInMeet(ctx, "swe", "swe", "run-1", run.LaunchID, m.ID, time.Minute)
				if err != nil || ended != meetHeard || len(heard) != 1 || heard[0].msg.Seq != 2 {
					t.Fatalf("the held wait ended %q with %d messages (%v), want the word heard", ended, len(heard), err)
				}
			}
			eventually(t, "the word to be settled", func() bool { return r.e.meetSettled(ctx, "swe", word) })
			if got := seen(other); len(got) != 1 {
				t.Errorf("the other mail that waits on the run was handed back %d times, want it left aside", len(got)-1)
			}
		})
	}
}

// routesMeets has d decide the meets' messages as r's engine does.
func routesMeets(r *routerRig, d *Dispatcher) {
	d.Meet = func(ctx context.Context, seat string, evs []*events.Event, _ inbox.Conditions,
		s inbox.Screening) (*sandbox.RoomClaim, queue.Result, bool) {
		return r.e.dispatchMeet(ctx, seat, evs,
			inbox.Conditions{Owned: true, TurnEngineReady: true, AdmitsTriggers: true}, s)
	}
}

// closes has ops close m, and is the close's word.
func (r *routerRig) closes(t *testing.T, m meet.Meet) types.MeetMessage {
	t.Helper()
	closed, err := r.e.meets.Update(t.Context(), m.ID, func(cur meet.Meet) (meet.Meet, error) {
		return closedBy(cur, "ops")
	})
	if err != nil {
		t.Fatal(err)
	}
	return closingWord(closed, "swe")
}

// tells is msg, delivered on swe's inbox to key's participant.
func (r *routerRig) tells(t *testing.T, key string, msg types.MeetMessage) *events.Event {
	t.Helper()
	ev := events.New(meetFor(key, msg), events.TraceContext{})
	if err := r.q.Publish(t.Context(), r.subject, ev); err != nil {
		t.Fatal(err)
	}
	return ev
}

// carriedOn has the engine carry turn's parked run on into its next job.
func (r *routerRig) carriedOn(t *testing.T, turn string) {
	t.Helper()
	next := mustRow(t, r.store, turn)
	if _, ok, err := r.store.ClaimWaitOver(t.Context(), turn, next.LaunchID, sandbox.Fence{}); err != nil || !ok {
		t.Fatalf("ClaimWaitOver = %v, %v", ok, err)
	}
	next.LaunchID = ""
	if _, err := r.store.BeginLaunch(t.Context(), next, sandbox.Fence{}); err != nil {
		t.Fatal(err)
	}
	r.recount(t, turn)
}

// A SECOND MESSAGE FOR A WAIT THAT HEARD ONE WAITS FOR THE JOB THE FIRST CARRIES THE
// RUN ON TO, and stops nothing: the seat's other mail is worked at once, the
// message is on the next job's record, and a close takes the run out of the meet
// there. So it is while the job that asked is collected and once the run is parked.
//
// Mutation: leave the second message undecided, and every case goes red.
func TestASecondMessageForAWaitThatHeardOneWaitsForTheNextJob(t *testing.T) {
	t.Parallel()
	for _, parked := range []bool{false, true} {
		for _, closes := range []bool{false, true} {
			t.Run("parked "+strconv.FormatBool(parked)+", the close "+strconv.FormatBool(closes), func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				r, m, _ := fullMeetRig(t, false)
				ran := subscribeBeside(t, r, routesMeets)
				if _, err := r.e.parkInMeet(ctx, mustRow(t, r.store, "run-1"), m, "swe", time.Minute); err != nil {
					t.Fatal(err)
				}
				r.collects(t, "run-1")
				if parked {
					r.parked(t, "run-1")
					r.recount(t, "run-1")
				}
				first := r.tells(t, "swe", m.Message(2, "ops", "ops-turn", []string{"swe"}, "yes, 17:00 is fine", false,
					""))
				said := m.Message(3, "ops", "ops-turn", []string{"swe"}, "and bring the numbers", false, "")
				if closes {
					said = r.closes(t, m)
				}
				second := r.tells(t, "swe", said)
				other := r.post(t, "ceo", "chat:C9", "what is the build status", 7)
				if got := ran(); len(got) != 1 || !slices.Equal(got[0], []string{other.ID.String()}) {
					t.Fatalf("turns ran on %v, want the unrelated message at once", got)
				}
				if wait := mustRow(t, r.store, "run-1").MeetWait; wait.Heard == nil ||
					wait.Heard.ID != first.ID.String() || r.e.meetSettled(ctx, "swe", second) {
					t.Fatalf("the wait heard %+v and the second message is settled %v, want the first heard and the "+
						"second waiting", wait.Heard, r.e.meetSettled(ctx, "swe", second))
				}

				if !parked {
					r.parked(t, "run-1")
					r.recount(t, "run-1")
				}
				r.carriedOn(t, "run-1")
				eventually(t, "the second message to be on the next job's record", func() bool {
					return slices.Contains(r.idsOn(t, "run-1"), second.ID.String()) &&
						r.e.meetSettled(t.Context(), "swe", second)
				})
				if in := slices.Contains(mustRow(t, r.store, "run-1").Meets, m.ID); in == closes {
					t.Errorf("the run is in the meet %v once the close reached it %v", in, closes)
				}
			})
		}
	}
}

// A MESSAGE FOR A RUN THAT WAITS ON ITS OWN CALLS WAITS FOR ITS NEXT JOB AND STOPS
// NOTHING, whether it is for the seat's place in the meet or for the run's own, and
// whether the job is collected or parked: the seat's other mail is worked at once.
//
// Mutation: leave the message undecided for the seat's place, or for the run's own,
// and its cases go red.
func TestAMessageForARunOnItsOwnCallsWaitsForItsNextJob(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"swe", "swe/run-1"} {
		for _, parked := range []bool{false, true} {
			t.Run("to "+key+", parked "+strconv.FormatBool(parked), func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				r, m, _ := fullMeetRig(t, false)
				from := "ops"
				if key != "swe" {
					from = "swe/run-0"
					m = r.joinsAsRun(t, "run-1", "run-0")
				}
				ran := subscribeBeside(t, r, routesMeets)
				r.asks(t, "run-1", sandbox.Ask{Call: &sandbox.CallWait{Tool: "run_tests", Seq: 1}})
				r.collects(t, "run-1")
				if parked {
					r.parked(t, "run-1")
					r.recount(t, "run-1")
				}
				said := r.tells(t, key, m.Message(2, from, "a-turn", []string{key}, "take the numbers along", false, ""))
				other := r.post(t, "ceo", "chat:C9", "what is the build status", 7)
				if got := ran(); len(got) != 1 || !slices.Equal(got[0], []string{other.ID.String()}) {
					t.Fatalf("turns ran on %v, want the unrelated message at once", got)
				}
				if r.e.meetSettled(ctx, "swe", said) {
					t.Fatal("the message is settled before its run could read it")
				}
				if !parked {
					r.parked(t, "run-1")
					r.recount(t, "run-1")
				}
				r.carriedOn(t, "run-1")
				eventually(t, "the message to be on the next job's record", func() bool {
					return slices.Contains(r.idsOn(t, "run-1"), said.ID.String()) &&
						r.e.meetSettled(t.Context(), "swe", said)
				})
			})
		}
	}
}

// joinsAsRun is a meet that turn caller of swe called turn into, both in it as runs.
func (r *routerRig) joinsAsRun(t *testing.T, turn, caller string) meet.Meet {
	t.Helper()
	ctx, key := t.Context(), "swe/"+turn
	m, _, err := meet.Open(uuid.New(), meet.Call{Caller: meet.Caller{Seat: "swe", TurnID: caller},
		Summary: "the numbers"}, []meet.Participant{{Seat: "swe", Run: turn, State: meet.StateCalled}}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if m, _, err = m.Join(key, meet.HowRun, r.job, turn, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := r.e.meets.Create(ctx, m); err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.FileWake(ctx, turn, sandbox.WakeFiling{Launch: r.job, Room: sandbox.RoomMeet,
		Wake: sandbox.SealedWake{ID: "joins-as-run", Sealed: []byte("sealed"), Units: 1},
		Meet: sandbox.MeetMove{ID: m.ID, Join: true}}); err != nil {
		t.Fatal(err)
	}
	return m
}

// A SEAT WHOSE LEAVE IS NOT RECORDED YET HOLDS UP NOTHING: the message waits aside, and
// the seat has left once the record answers.
//
// Mutation: defer the message, or settle it, while the leave did not land, and this
// goes red.
func TestALeaveTheMeetsRecordDidNotTakeIsTriedAgainBehindTheMail(t *testing.T) {
	t.Parallel()
	r, m, meets := fullMeetRig(t, false)
	r.collects(t, "run-1") // in review: a member's message leaves its seat busy
	ev := events.New(meetFor("swe", m.Message(2, "ops", "ops-turn", []string{"swe"}, "is it green?", true, "")),
		events.TraceContext{})
	meets.silent = true
	if got := r.decide(t, ev); !meetWaitsUnread(got, m) || r.e.meetSettled(t.Context(), "swe", ev) {
		t.Fatalf("with the leave unrecorded the message came to %+v, want it waiting for the record", got)
	}
	meets.silent = false
	meets.looks.fire(t)
	if got := r.decide(t, ev); got.Outcome != queue.OutcomeAck {
		t.Fatalf("with the record answering the message came to %+v, want it settled", got)
	}
	now, err := r.e.meets.Get(t.Context(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if p, _ := now.Participant("swe"); p.State != meet.StateLeft || p.Reason != meet.ReasonBusyOnWork {
		t.Errorf("the seat is %s (%s) in the meet, want it left as busy", p.State, p.Reason)
	}
}

// silentRuns is a seat's runs, whose rows leave the first write of a meet's message
// unanswered: refused, or landed where lands.
type silentRuns struct {
	sandbox.PendingStore
	lands bool
	asked atomic.Int32
}

var errRowSilent = errors.New("the fleet's store is unreachable")

func (s *silentRuns) HearInMeet(ctx context.Context, turn string, h sandbox.Hearing) (sandbox.HeardOutcome, error) {
	first := s.asked.Add(1) == 1
	if first && !s.lands {
		return "", errRowSilent
	}
	outcome, err := s.PendingStore.HearInMeet(ctx, turn, h)
	if first {
		return "", errRowSilent
	}
	return outcome, err
}

func (s *silentRuns) FileWake(ctx context.Context, turn string, f sandbox.WakeFiling) (sandbox.RunNote, error) {
	first := s.asked.Add(1) == 1
	if first && !s.lands {
		return sandbox.RunNote{}, errRowSilent
	}
	note, err := s.PendingStore.FileWake(ctx, turn, f)
	if first {
		return sandbox.RunNote{}, errRowSilent
	}
	return note, err
}

// A MESSAGE A RUN'S ROW DID NOT ANSWER FOR HOLDS UP NOTHING AND ARRIVES ONCE, whether
// the run hears it in a wait or reads it as a note, and whether the write was refused
// or landed unsaid: the seat's other mail is worked, and the second try leaves the
// run with one copy, in the one place.
//
// Mutation: defer it, or settle it, where the row does not answer, or write a message
// the row holds a second time, and a case goes red.
func TestAMessageTheRunsRowDidNotAnswerForArrivesOnce(t *testing.T) {
	t.Parallel()
	for _, waits := range []bool{false, true} {
		for _, lands := range []bool{false, true} {
			t.Run(fmt.Sprintf("waits %v, lands %v", waits, lands), func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				r, m, meets := fullMeetRig(t, false)
				if waits {
					if _, err := r.e.parkInMeet(ctx, mustRow(t, r.store, "run-1"), m, "swe", time.Minute); err != nil {
						t.Fatal(err)
					}
					r.collects(t, "run-1")
					r.parked(t, "run-1")
					r.recount(t, "run-1")
				}
				rows := &silentRuns{PendingStore: r.runs.store, lands: lands}
				r.runs.store = rows
				ran := subscribeBeside(t, r, routesMeets)
				said := r.tells(t, "swe", m.Message(2, "ops", "ops-turn", []string{"swe"}, "yes, 17:00 is fine", false,
					""))
				other := r.post(t, "ceo", "chat:C9", "what is the build status", 7)
				eventually(t, "the unrelated message to run", func() bool { return len(ran()) > 0 })
				eventually(t, "the meet's message to be settled", func() bool {
					meets.looks.pass()
					return r.e.meetSettled(ctx, "swe", said)
				})
				if got := ran(); len(got) != 1 || !slices.Equal(got[0], []string{other.ID.String()}) {
					t.Errorf("turns ran on %v, want the unrelated message alone", got)
				}
				if n := rows.asked.Load(); n != 2 {
					t.Errorf("the row was asked %d times, want the write and its second try", n)
				}
				row := mustRow(t, r.store, "run-1")
				heard := row.MeetWait != nil && row.MeetWait.Heard != nil && row.MeetWait.Heard.ID == said.ID.String()
				notes := 0
				for _, id := range r.idsOn(t, "run-1") {
					if id == said.ID.String() {
						notes++
					}
				}
				if heard != waits || (notes == 1) == waits || notes > 1 {
					t.Errorf("the run heard it in its wait %v and holds it as %d notes, want it once", heard, notes)
				}
			})
		}
	}
}

// A MEMBER'S LAST MESSAGE THAT COMES BEHIND THE CLOSE IS STILL READ: the close ends the
// run's wait and takes it out of the meet, and the message is on its next job.
//
// Mutation: find the run of a meet that is over by its own row alone, or settle what
// it cannot take yet, and this goes red.
func TestALastMessageBehindTheCloseReachesTheNextJob(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, m, _ := fullMeetRig(t, false)
	if _, err := r.e.parkInMeet(ctx, mustRow(t, r.store, "run-1"), m, "swe", time.Minute); err != nil {
		t.Fatal(err)
	}
	r.collects(t, "run-1")
	r.parked(t, "run-1")
	r.recount(t, "run-1")

	// BOTH WAIT ON THE INBOX before it is read, the close first.
	closing := r.tells(t, "swe", r.closes(t, m))
	last := r.tells(t, "swe", m.Message(2, "ops", "ops-turn", []string{"swe"}, "yes, 17:00 is fine", false, ""))
	ran := subscribeBeside(t, r, routesMeets)
	eventually(t, "the close to end the run's wait", func() bool { return r.e.meetSettled(t.Context(), "swe", closing) })
	row := mustRow(t, r.store, "run-1")
	if row.MeetWait == nil || row.MeetWait.Heard == nil || row.MeetWait.Heard.ID != closing.ID.String() ||
		len(row.Meets) != 0 || r.e.meetSettled(ctx, "swe", last) {
		t.Fatalf("the run waits with %+v in meets %v, and the last message is settled %v; want the close heard and "+
			"the message waiting", row.MeetWait, row.Meets, r.e.meetSettled(ctx, "swe", last))
	}
	r.carriedOn(t, "run-1")
	eventually(t, "the last message to be on the next job's record", func() bool {
		return slices.Contains(r.idsOn(t, "run-1"), last.ID.String()) && r.e.meetSettled(t.Context(), "swe", last)
	})
	if got := ran(); len(got) != 0 {
		t.Errorf("turns ran on %v, want none", got)
	}
}

// WHAT COMES AS A JOB THAT ASKED TO WAIT IN A MEET ENDS IS HEARD, before its run is
// parked: the engine's word, a member's message, the close and a comment each end
// the wait, and none makes the seat leave the meet as busy or waits for a job the
// run may never get. A comment written while that job still works is on its record
// instead, to be read by it, and ends no wait.
//
// Mutation: hear nothing while the job is collected, let mail carry on only a
// parked run, or let it carry on one still at work, and a case goes red.
func TestAWaitInAMeetHearsWhatComesAsItsJobEnds(t *testing.T) {
	t.Parallel()
	for _, collected := range []bool{false, true} {
		for _, what := range []string{"the engine's word", "a member's message", "the close", "a comment"} {
			t.Run(what+", its job ended "+strconv.FormatBool(collected), func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				r, m, _ := fullMeetRig(t, false)
				ran := subscribeBeside(t, r, routesMeets)
				if _, err := r.e.parkInMeet(ctx, mustRow(t, r.store, "run-1"), m, "swe", time.Minute); err != nil {
					t.Fatal(err)
				}
				if collected {
					r.collects(t, "run-1")
				}
				var msg types.MeetMessage
				switch what {
				case "the engine's word":
					msg = m.Message(2, "", "", []string{"swe"}, "ops did not get message 1", false, "")
				case "a member's message":
					msg = m.Message(2, "ops", "ops-turn", []string{"swe"}, "yes, 17:00 is fine", false, "")
				case "the close":
					msg = r.closes(t, m)
				}
				var ev *events.Event
				if what == "a comment" {
					ev = r.post(t, "lead", "chat:C1", "stop, do not push that", 7)
				} else {
					ev = events.New(meetFor("swe", msg), events.TraceContext{})
					if err := r.q.Publish(ctx, r.subject, ev); err != nil {
						t.Fatal(err)
					}
				}

				wait := mustRow(t, r.store, "run-1").MeetWait
				switch {
				case what != "a comment":
					if wait.Heard == nil || wait.Heard.ID != ev.ID.String() || !r.e.meetSettled(ctx, "swe", ev) {
						t.Errorf("the wait heard %+v and the message is settled %v, want it heard and settled",
							wait.Heard, r.e.meetSettled(ctx, "swe", ev))
					}
				case wait.Mail != collected || slices.Contains(r.idsOn(t, "run-1"), ev.ID.String()) == collected:
					t.Errorf("the comment ended the wait %v and is on the job's record %v, want one alone: the wait "+
						"ended once the job has", wait.Mail, slices.Contains(r.idsOn(t, "run-1"), ev.ID.String()))
				}
				if !collected {
					r.collects(t, "run-1")
				}
				r.parked(t, "run-1")
				if got := mustRow(t, r.store, "run-1").MeetWait; got == nil || got.Over() != wait.Over() {
					t.Errorf("the parked run's wait is %+v, want what it was before the park, %+v", got, wait)
				}
				now, err := r.e.meets.Get(ctx, m.ID)
				if err != nil {
					t.Fatal(err)
				}
				if p, _ := now.Participant("swe"); p.State != meet.StateJoined {
					t.Errorf("the seat is %s (%s) in the meet, want it still joined", p.State, p.Reason)
				}
				if got := ran(); len(got) != 0 {
					t.Errorf("turns ran on %v, want none", got)
				}
			})
		}
	}
}

// A COMMENT A FULL RUN REFUSED IS STILL HANDED OVER ONCE THAT RUN ENDS, whether or
// not the run waited in a meet meanwhile: parked there it is carried on by the comment,
// as by any mail for it, and where no job took it the comment runs as a turn of its own
// at the run's end.
//
// Mutation: hand back as a run ends only its meet's words, and a case goes red.
func TestACommentAFullRunRefusedIsHandedOverOnceItEnds(t *testing.T) {
	t.Parallel()
	for _, meets := range []bool{false, true} {
		t.Run("in a meet meanwhile "+strconv.FormatBool(meets), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, m, _ := fullMeetRig(t, false)
			fillOthers(t, r)
			ran := subscribeBeside(t, r)
			row := mustRow(t, r.store, "run-1")
			ledger := newBridgeLedger(r.store)
			ledger.bind(sandbox.OpenedJob{LaunchID: r.job, Round: row.Round})
			if err := ledger.Record(ctx, "run-1", mcpbridge.Call{Call: tools.Call{Name: "code_open_change"}, Seq: 1,
				StartedAt: time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC),
				Wrote:     []types.WrittenRecord{types.ConversationWritten(gitlet.ChangeConversation("c-1"))}}); err != nil {
				t.Fatal(err)
			}
			refused := r.commentOn(t, "lead", "c-1", "drop the old flag with it", 7).ID.String()
			if got := r.filed(t); slices.Contains(got, refused) {
				t.Fatal("the full record took the comment")
			}
			if meets {
				run := mustRow(t, r.store, "run-1")
				readAll(t, r.store, run.TurnID)
				if _, err := r.e.parkInMeet(ctx, run, m, "swe", time.Minute); err != nil {
					t.Fatal(err)
				}
				r.collects(t, "run-1")
				r.parked(t, "run-1")
				r.recount(t, "run-1")
				eventually(t, "the comment to carry the parked run on", func() bool {
					wait := mustRow(t, r.store, "run-1").MeetWait
					return wait != nil && wait.Mail
				})
			}
			if got := ran(); len(got) != 0 {
				t.Fatalf("turns ran on %v while the run the comment is about still stood", got)
			}

			run, decided, err := r.store.DecideEnding(ctx, "run-1", sandbox.Decision{
				License: sandbox.License{WhileIn: sandbox.Active, Launch: sandbox.EveryLaunch}})
			if err != nil || !decided {
				t.Fatalf("deciding the run's ending: %v, %v", decided, err)
			}
			if _, finished, err := r.store.Finish(ctx, "run-1", run.Ending.ID); err != nil || !finished {
				t.Fatalf("finishing the run: %v, %v", finished, err)
			}
			r.recount(t, "run-1")
			eventually(t, "the comment to run as a turn of its own", func() bool { return len(ran()) == 1 })
			if got := ran(); !slices.Equal(got[0], []string{refused}) {
				t.Errorf("the turn after the run took %v, want the comment %s", got[0], refused)
			}
		})
	}
}

// readAll has run's job read every item its record holds.
func readAll(t *testing.T, runs sandbox.PendingStore, turn string) {
	t.Helper()
	run := storedRun(t, runs, turn)
	var ids []string
	for _, n := range run.Steer.Notes {
		ids = append(ids, n.ID)
	}
	if _, err := runs.TakeNotes(t.Context(), turn, sandbox.NoteTake{Launch: run.LaunchID, IDs: ids,
		Statuses: sandbox.ItemStatuses, Confirms: true, Read: sandbox.NoteRead{Phase: "execute", Boundary: "step",
			Launch: run.LaunchID, Take: "take-" + uuid.NewString()}}); err != nil {
		t.Fatalf("%s reading its notes: %v", turn, err)
	}
}
