package meet_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/named"
)

// stored is a store holding the joined meet, which it answers.
func stored(t *testing.T) (*meet.Store, meet.Meet) {
	t.Helper()
	s := meet.NewStore(memory.NewFleet())
	m := joined(t)
	if err := s.Create(t.Context(), m); err != nil {
		t.Fatalf("Create: %v", err)
	}
	return s, m
}

// A MEET IS READ BACK WHOLE: every field the fleet's record carries for it,
// the typed item and requester included, so a node reading another's meet
// decides from what the writer decided.
//
// Mutation: drop any field from toRecord or fromRecord, or a called seat's session from
// [meet.Open], and this goes red.
func TestAMeetIsReadBackWhole(t *testing.T) {
	t.Parallel()
	grants := []iam.Grant{iam.GrantAdmin}
	m, _, err := meet.Open(uuid.New(), meet.Call{Caller: meet.Caller{Seat: "lead", TurnID: "turn-1",
		LaunchID: "launch-1"}, Summary: "settle it", Work: meet.Ref{Kind: named.WorkItem, ID: "t-1"},
		Conversation: "work:task:t-1", Depth: 2,
	}, []meet.Participant{{Seat: "eng", Needed: true, State: meet.StateCalled, Session: "turn-9",
		ClaimedBy: &meet.Claim{Node: "node-b", Epoch: 7}}, {Seat: "lead", Run: "turn-2", State: meet.StateCalled}},
		opened)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if eng, _ := m.Participant("eng"); eng.Session != "turn-9" {
		t.Errorf("the opened meet has eng met in the session of %q, want turn-9's as called", eng.Session)
	}
	m.Basis = types.BasisCalledBy
	m.WorkItem = &types.WorkItem{Backend: types.WorkWorklet, ID: "t-1", Key: "ENG-1", Project: "ENG"}
	m.WorkingFor = &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ceo", Grants: &grants}
	m.Participants[0].Waiting = &meet.Waiting{Job: "job-1", Until: opened.Add(4 * time.Minute)}
	m.Participants[0].Since, m.Participants[0].Spoke, m.Participants[0].Asked = 1, 2, 3
	m.Participants[0].Unread, m.Participants[0].Done = 4, 5
	m.Seq, m.Used, m.Steered = 3, 2, 1
	m.People = []meet.Person{{Kind: iam.ActorHuman, Name: "ada", Spoke: 1, At: opened, Request: uuid.New(), Asked: 2,
		AskedAt: opened.Add(time.Second)}}
	m.ClosedAt, m.ClosedBy, m.CloseReason = opened.Add(time.Hour), "lead", meet.CloseOutcome
	m.Outcome = &meet.Outcome{Seq: 2, By: "lead/turn-2", At: opened.Add(time.Minute)}
	m.OutcomePosted = &meet.Ref{Kind: named.WorkItem, ID: "t-1"}
	m.Unsent = []meet.Word{{Seq: 1, Kind: meet.WordAwaited, To: []string{"eng"}, At: opened},
		{Seq: 2, Kind: meet.WordDeclined, About: "lead/turn-2", Reason: meet.ReasonLost,
			To: []string{"lead", "eng"}, Recorded: true, At: opened}, {Seq: 3, Kind: meet.WordClosing,
			To: []string{"eng"}, At: opened.Add(time.Hour)}}

	s := meet.NewStore(memory.NewFleet())
	if err := s.Create(t.Context(), m); err != nil {
		t.Fatalf("Create: %v", err)
	}
	got, err := s.Get(t.Context(), m.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !reflect.DeepEqual(got, m) {
		t.Errorf("the meet read back as\n%+v\nwritten as\n%+v", got, m)
	}
}

// unreadableMeets is a fleet's meets, each record there with one value no build of this one
// wrote.
type unreadableMeets struct {
	coord.Meets
	spoil func(*coord.Meet)
}

func (s unreadableMeets) Meet(ctx context.Context, id uuid.UUID) (coord.Meet, bool, error) {
	rec, found, err := s.Meets.Meet(ctx, id)
	s.spoil(&rec)
	return rec, found, err
}

// A RECORD WHOSE VALUES DO NOT DECODE IS SAID TO BE UNREADABLE, never a store that said
// nothing: a caller waits for the second and would wait for good on the first.
//
// Mutation: wrap the decoder's error alone at any of them, and its case goes red.
func TestARecordThatDoesNotDecodeIsUnreadable(t *testing.T) {
	t.Parallel()
	for name, spoil := range map[string]func(*coord.Meet){
		"its work item":         func(m *coord.Meet) { m.WorkItem = json.RawMessage(`"t-1"`) },
		"whom it works for":     func(m *coord.Meet) { m.WorkingFor = json.RawMessage(`"ceo"`) },
		"who posts its outcome": func(m *coord.Meet) { m.Outcome = &coord.MeetOutcome{Seq: 1, By: 9} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet := memory.NewFleet()
			m, _, err := meet.Open(uuid.New(), meet.Call{Caller: meet.Caller{Seat: "lead", TurnID: "turn-1"},
				Summary: "settle it"}, []meet.Participant{{Seat: "eng", State: meet.StateCalled}}, opened)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			if err := meet.NewStore(fleet).Create(t.Context(), m); err != nil {
				t.Fatalf("Create: %v", err)
			}
			if _, err := meet.NewStore(unreadableMeets{fleet, spoil}).Get(t.Context(), m.ID); !errors.Is(err,
				coord.ErrMeetUnreadable) {
				t.Errorf("Get = %v, want ErrMeetUnreadable", err)
			}
		})
	}
}

// AN UPDATE IS A TRANSITION, AND A REFUSAL WRITES NOTHING: a seat leaving
// twice is told ErrNoChange the second time and the record is as the first
// leave left it; a meet nobody recorded is ErrNoMeet, never an empty record.
//
// Mutation: write the record on apply's error, or answer an unknown meet with
// a zero one, and a case goes red.
func TestAnUpdateIsATransitionAndARefusalWritesNothing(t *testing.T) {
	t.Parallel()
	s, m := stored(t)
	ctx := t.Context()
	var row types.MeetLeft
	leave := func(m meet.Meet) (meet.Meet, error) {
		next, left, err := m.Leave("eng", meet.ReasonEnded, opened.Add(time.Minute))
		row = left
		return next, err
	}
	after, err := s.Update(ctx, m.ID, leave)
	if err != nil || row.Seat != "eng" || row.Reason != "ended" {
		t.Fatalf("the first leave = %v, row %+v", err, row)
	}
	if eng, _ := after.Participant("eng"); eng.State != meet.StateLeft {
		t.Errorf("Update answered eng as %+v, want it left", eng)
	}
	if _, err := s.Update(ctx, m.ID, leave); !errors.Is(err, meet.ErrNoChange) {
		t.Errorf("the second leave = %v, want ErrNoChange as it is", err)
	}
	if got, _ := s.Get(ctx, m.ID); !got.Participants[1].At.Equal(opened.Add(time.Minute)) {
		t.Errorf("a refused leave wrote: eng changed at %s", got.Participants[1].At)
	}
	if _, err := s.Update(ctx, uuid.New(), leave); !errors.Is(err, meet.ErrNoMeet) {
		t.Errorf("an update of no meet = %v, want ErrNoMeet", err)
	}
	if _, err := s.Get(ctx, uuid.New()); !errors.Is(err, meet.ErrNoMeet) {
		t.Errorf("a read of no meet = %v, want ErrNoMeet", err)
	}
	if err := s.Create(ctx, m); err != nil {
		t.Errorf("a retried create = %v, want nothing written and no error", err)
	}
	if got, _ := s.Get(ctx, m.ID); got.Participants[1].State != meet.StateLeft {
		t.Error("a retried create reset the meet")
	}
}

// A HOLD ON A SEAT FINDS THE OPEN MEETS IT STILL TAKES PART IN, and no other:
// not a closed one, not one it declined or left, not one it was never in.
func TestOpenForFindsTheOpenMeetsASeatStillTakesPartIn(t *testing.T) {
	t.Parallel()
	s, in := stored(t)
	ctx := t.Context()
	closed, left, other := joined(t), joined(t), joined(t)
	closed, _, _ = closed.Close("", meet.CloseIdle, opened)
	left, _, _ = left.Leave("eng", meet.ReasonPaused, opened)
	other.Participants[1].Seat = "ops"
	for _, m := range []meet.Meet{closed, left, other} {
		if err := s.Create(ctx, m); err != nil {
			t.Fatalf("Create: %v", err)
		}
	}
	got, err := s.OpenFor(ctx, "eng")
	if err != nil {
		t.Fatalf("OpenFor: %v", err)
	}
	if len(got) != 1 || got[0].ID != in.ID {
		t.Errorf("eng's open meets are %v, want only %s", ids(got), in.ID)
	}
	all, err := s.AllMeets(ctx)
	if err != nil || len(all) != 4 {
		t.Errorf("AllMeets = %d meets, %v; want all four", len(all), err)
	}
	if n, err := s.Purge(ctx, opened.Add(time.Second)); err != nil || n != 1 {
		t.Errorf("Purge = %d, %v; want the one closed meet", n, err)
	}
}

func ids(ms []meet.Meet) []uuid.UUID {
	out := make([]uuid.UUID, 0, len(ms))
	for _, m := range ms {
		out = append(out, m.ID)
	}
	return slices.Clip(out)
}

// A WATCH HANDS THE MEET AS IT NOW STANDS, THEN EACH NEWER STATE, and ends
// with its context: what a seat's wait call returns on. A meet nobody
// recorded is ErrNoMeet at once, never a watch that hears nothing.
//
// Mutation: deliver the oldest state rather than the newest, or keep the
// channel open past its context, and the case goes red.
func TestAWatchHandsTheMeetThenEachNewerStateAndEndsWithItsContext(t *testing.T) {
	t.Parallel()
	s, m := stored(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	states, err := s.Watch(ctx, m.ID)
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	if first := <-states; first.ID != m.ID || first.Seq != 0 {
		t.Fatalf("the watch began with %+v, want the meet as it stands", first)
	}
	for range 3 {
		if _, err := s.Update(t.Context(), m.ID, func(m meet.Meet) (meet.Meet, error) {
			m, _, err := m.Send("lead", nil, false, "", opened)
			return m, err
		}); err != nil {
			t.Fatalf("Update: %v", err)
		}
	}
	for seq := 0; seq < 3; {
		next, ok := <-states
		if !ok || next.Seq <= seq {
			t.Fatalf("after seq %d the watch gave %+v (open: %v), want a newer state", seq, next, ok)
		}
		seq = next.Seq
	}
	cancel()
	for range states {
	}
	if _, err := s.Watch(t.Context(), uuid.New()); !errors.Is(err, meet.ErrNoMeet) {
		t.Errorf("a watch of no meet = %v, want ErrNoMeet", err)
	}
}
