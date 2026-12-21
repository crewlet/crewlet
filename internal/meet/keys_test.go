package meet_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/meet"
)

// withRuns is a meet lead called from turn-1 with eng and two of lead's own
// runs, turn-2 and turn-3, all joined.
func withRuns(t *testing.T) meet.Meet {
	t.Helper()
	m, _, err := meet.Open(uuid.New(), meet.Call{Caller: meet.Caller{Seat: "lead", TurnID: "turn-1",
		LaunchID: "launch-1"}, Summary: "split the release work"}, []meet.Participant{
		{Seat: "eng", State: meet.StateCalled},
		{Seat: "lead", Run: "turn-2", State: meet.StateCalled},
		{Seat: "lead", Run: "turn-3", State: meet.StateCalled},
	}, opened)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	for _, j := range []struct{ key, launch, turn string }{
		{"eng", "launch-e", "turn-e"}, {"lead/turn-2", "launch-2", "turn-2"}, {"lead/turn-3", "launch-3", "turn-3"},
	} {
		if m, _, err = m.Join(j.key, meet.HowRun, j.launch, j.turn, opened); err != nil {
			t.Fatalf("Join(%s): %v", j.key, err)
		}
	}
	return m
}

// A KEY NAMES ONE PARTICIPANT AND NEVER COLLIDES WITH A HANDLE: a seat's key
// is its handle and a run's is `<seat>/<turn id>`, which ParseKey reads back.
// That rests on no handle holding "/", which this pins: a handle grammar
// loosened to take one would let a seat's key name another seat's run.
//
// Mutation: drop ParseKey's handle check, or key a run by its turn id alone,
// and a case goes red.
func TestAKeyNamesOneParticipantAndNeverCollidesWithAHandle(t *testing.T) {
	t.Parallel()
	for _, handle := range []string{"lead/turn-2", "lead/", "/turn-2"} {
		if iam.ValidSeatHandle(handle) {
			t.Errorf("%q is a valid seat handle: a seat's key could then name a run", handle)
		}
	}
	m := withRuns(t)
	keys := map[string]bool{}
	for _, p := range m.Participants {
		key := p.Key()
		if keys[key] {
			t.Errorf("two participants share the key %q", key)
		}
		keys[key] = true
		seat, run, err := meet.ParseKey(key)
		if err != nil || seat != p.Seat || run != p.Run {
			t.Errorf("ParseKey(%q) = %q, %q, %v; want %q, %q", key, seat, run, err, p.Seat, p.Run)
		}
		if got, ok := m.Participant(key); !ok || got.Seat != p.Seat || got.Run != p.Run {
			t.Errorf("Participant(%q) = %+v, %v", key, got, ok)
		}
	}
	for _, want := range []string{"lead", "eng", "lead/turn-2", "lead/turn-3"} {
		if !keys[want] {
			t.Errorf("the keys are %v, want %q among them", keys, want)
		}
	}
	if _, ok := m.Participant("turn-2"); ok {
		t.Error("a run's turn id alone names a participant")
	}
	for _, key := range []string{"", "/turn-2", "lead/", "Lead Seat/turn-2"} {
		if _, _, err := meet.ParseKey(key); err == nil {
			t.Errorf("ParseKey(%q) read it as a participant", key)
		}
	}
}

// A CALL NAMES ITS OWN SEAT'S RUNS BESIDE SEATS, and its row says which: each
// run is a participant of the caller's seat, never claimed (no holder is
// asked for a run), counted with the seats against the call's bound. A run of
// another seat, the calling run itself, or one run twice is refused.
//
// Mutation: let Open take another seat's run, or the caller's own, or count
// runs apart from seats, and a case goes red.
func TestACallNamesItsOwnSeatsRunsBesideSeats(t *testing.T) {
	t.Parallel()
	caller := meet.Call{Caller: meet.Caller{Seat: "lead", TurnID: "turn-1", LaunchID: "launch-1"}, Summary: "x"}
	m, row, err := meet.Open(uuid.New(), caller, []meet.Participant{
		{Seat: "eng", State: meet.StateCalled},
		{Seat: "lead", Run: "turn-2", Needed: true, State: meet.StateCalled,
			ClaimedBy: &meet.Claim{Node: "node-b", Epoch: 7}},
	}, opened)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if !slices.Equal(row.Seats, []string{"eng"}) || !slices.Equal(row.Runs, []string{"turn-2"}) {
		t.Errorf("the call's row names seats %v and runs %v, want [eng] and [turn-2]", row.Seats, row.Runs)
	}
	run, ok := m.Participant("lead/turn-2")
	if !ok || run.State != meet.StateCalled || !run.Needed || run.ClaimedBy != nil {
		t.Errorf("the run stands %+v (in it: %v), want it called, needed and claimed by no holder", run, ok)
	}
	called := func(seat, run string) meet.Participant {
		return meet.Participant{Seat: seat, Run: run, State: meet.StateCalled}
	}
	full := []meet.Participant{called("eng", ""), called("qa", ""), called("ops", ""), called("pm", "")}
	for i := range meet.MaxColleagues - len(full) + 1 {
		full = append(full, called("lead", "turn-"+string(rune('a'+i))))
	}
	for name, ps := range map[string][]meet.Participant{
		"another seat's run":         {called("eng", "turn-9")},
		"the calling run":            {called("lead", "turn-1")},
		"a run named twice":          {called("lead", "turn-2"), called("lead", "turn-2")},
		"seats and runs past bound":  full,
		"the caller's seat, unkeyed": {called("lead", "")},
	} {
		if _, _, err := meet.Open(uuid.New(), caller, ps, opened); err == nil {
			t.Errorf("%s: the call was made", name)
		}
	}
	if _, _, err := meet.Open(uuid.New(), caller, full[1:], opened); err != nil {
		t.Errorf("a call of %d seats and runs = %v, want it made", meet.MaxColleagues, err)
	}
}

// A RUN JOINS IN ITS OWN RUN ALONE, and its rows say which run: a run of the
// caller's seat is never started, so a join naming another run, or a started
// one, is refused, and its join, decline and leave carry its turn id.
//
// Mutation: drop Join's own-run check, or the rows' Run, and a case goes red.
func TestARunJoinsInItsOwnRunAloneAndItsRowsNameIt(t *testing.T) {
	t.Parallel()
	m, _, err := meet.Open(uuid.New(), meet.Call{Caller: meet.Caller{Seat: "lead", TurnID: "turn-1"},
		Summary: "x"}, []meet.Participant{
		{Seat: "lead", Run: "turn-2", State: meet.StateCalled},
		{Seat: "lead", Run: "turn-3", State: meet.StateCalled},
	}, opened)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, _, err := m.Join("lead/turn-2", meet.HowStarted, "", "turn-2", opened); err == nil {
		t.Error("a run joined as a started turn")
	}
	if _, _, err := m.Join("lead/turn-2", meet.HowRun, "launch-3", "turn-3", opened); err == nil {
		t.Error("a run joined in another run")
	}
	m, joinedRow, err := m.Join("lead/turn-2", meet.HowRun, "launch-2", "turn-2", opened)
	if err != nil || joinedRow.Seat != "lead" || joinedRow.Run != "turn-2" {
		t.Errorf("the run's join = %+v, %v; want lead's run turn-2", joinedRow, err)
	}
	m, declined, err := m.Decline("lead/turn-3", meet.ReasonEnded, opened)
	if err != nil || declined.Seat != "lead" || declined.Run != "turn-3" {
		t.Errorf("the run's decline = %+v, %v; want lead's run turn-3", declined, err)
	}
	_, left, err := m.Leave("lead/turn-2", meet.ReasonLeft, opened)
	if err != nil || left.Seat != "lead" || left.Run != "turn-2" {
		t.Errorf("the run's leave = %+v, %v; want lead's run turn-2", left, err)
	}
}

// A MESSAGE NAMES ITS PARTICIPANTS BY KEY: a run's message is its own, spoken
// by its key, and one addressed to a run asks that run alone, never its seat.
//
// Mutation: match a sender or an addressee by seat, and a case goes red.
func TestAMessageNamesItsWriterAndAddresseesByKey(t *testing.T) {
	t.Parallel()
	m := withRuns(t)
	m, _, err := m.Send("lead/turn-2", []string{"lead/turn-3"}, true, false, opened)
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	spoke, _ := m.Participant("lead/turn-2")
	asked, _ := m.Participant("lead/turn-3")
	seat, _ := m.Participant("lead")
	if spoke.Spoke != 1 || asked.Asked != 1 || seat.Spoke != 0 || seat.Asked != 0 {
		t.Errorf("after turn-2 asked turn-3: turn-2 %+v, turn-3 %+v, lead %+v", spoke, asked, seat)
	}
	if owed := m.Owed("lead"); !slices.Equal(owed, []string{"lead/turn-3"}) {
		t.Errorf("owed an answer: %v, want [lead/turn-3]", owed)
	}
	if _, _, err := m.Send("lead/turn-9", nil, false, false, opened); !errors.Is(err, meet.ErrNotParticipant) {
		t.Errorf("a run the meet never called spoke: %v", err)
	}
}

// THE OUTCOME IS NOT ASKED OF A RUN: it is its seat's word, given once by the
// seat's own participant, so a run's answer is refused and the seat's taken.
//
// Mutation: drop Answer's run check, and a run answers for its seat.
func TestTheOutcomeIsNotAskedOfARun(t *testing.T) {
	t.Parallel()
	m, _, err := withRuns(t).Close("eng", meet.CloseOutcome, opened.Add(time.Minute))
	if err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, _, err := m.Answer("lead/turn-2", meet.VerdictConfirm, opened); !errors.Is(err, meet.ErrRunAnswers) {
		t.Errorf("a run answered the outcome: %v", err)
	}
	if _, row, err := m.Answer("lead", meet.VerdictConfirm, opened); err != nil || row.Seat != "lead" {
		t.Errorf("the seat's answer = %+v, %v", row, err)
	}
}

// A HOLD ON A SEAT FINDS EVERY MEET ANY OF ITS PARTICIPANTS IS IN: a meet
// that holds only one of the seat's runs is among them, so a hold leaves it.
//
// Mutation: match OpenFor on the seat's own participant alone, and the meet
// holding only lead's run is missed.
func TestOpenForFindsAMeetHoldingOnlyARunOfTheSeat(t *testing.T) {
	t.Parallel()
	s := meet.NewStore(memory.NewFleet())
	m, _, err := meet.Open(uuid.New(), meet.Call{Caller: meet.Caller{Seat: "eng", TurnID: "turn-e"},
		Summary: "x"}, []meet.Participant{{Seat: "eng", Run: "turn-f", State: meet.StateCalled}}, opened)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	m.Participants[0].Seat = "ops"
	if err := s.Create(t.Context(), m); err != nil {
		t.Fatalf("Create: %v", err)
	}
	got, err := s.OpenFor(t.Context(), "eng")
	if err != nil || len(got) != 1 || got[0].ID != m.ID {
		t.Errorf("eng's open meets = %v, %v; want the one holding its run", ids(got), err)
	}
}
