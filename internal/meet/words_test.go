package meet_test

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/named"
)

// threeIn is a meet of lead, eng and ops, all joined.
func threeIn(t *testing.T) meet.Meet {
	t.Helper()
	m, _, err := meet.Open(joined(t).ID, meet.Call{Caller: meet.Caller{Seat: "lead", TurnID: "turn-1"}, Summary: "s"},
		[]meet.Participant{{Seat: "eng", State: meet.StateCalled}, {Seat: "ops", State: meet.StateCalled}}, opened)
	for _, seat := range []string{"eng", "ops"} {
		if err == nil {
			m, _, err = m.Join(seat, meet.HowRun, "job-"+seat, "turn-"+seat, opened)
		}
	}
	if err != nil {
		t.Fatalf("the meet: %v", err)
	}
	return m
}

// A CHANGE THE REST MUST HEAR OWES THEM ITS WORD IN THE SAME WRITE: a leave that
// leaves two owes both the word that says so, a fresh session owes everybody in the
// meet, the leave that leaves one closes the meet and owes its closing word alone,
// and a close owes everybody but the one whose call says it.
//
// Mutation: owe the one who left or was told, owe a leave's word beside the closing
// one, or leave the meet open with one in it, and a case goes red.
func TestAChangeOwesTheRestItsWord(t *testing.T) {
	t.Parallel()
	at := opened.Add(time.Minute)
	m := threeIn(t)
	left, row, err := m.LeaveSaid("eng", meet.ReasonLeft, at)
	if err != nil || row != nil {
		t.Fatalf("LeaveSaid: %v, with a row of its own %+v; want its word alone to say it", err, row)
	}
	last, _, err := left.LeaveSaid("ops", meet.ReasonEnded, at.Add(time.Minute))
	if err != nil {
		t.Fatalf("the last LeaveSaid: %v", err)
	}
	fresh, err := m.FreshSessionSaid("eng", at)
	if err != nil {
		t.Fatalf("FreshSessionSaid: %v", err)
	}
	closed, err := m.CloseSaid("eng", meet.CloseOutcome, "eng", at)
	if err != nil {
		t.Fatalf("CloseSaid: %v", err)
	}
	idle, err := m.CloseSaid("", meet.CloseIdle, "", at)
	if err != nil {
		t.Fatalf("the engine's CloseSaid: %v", err)
	}
	word := func(kind meet.WordKind, about string, why meet.Reason, seq int, to ...string) meet.Word {
		return meet.Word{Seq: seq, Kind: kind, About: about, Reason: why, To: to, At: at}
	}
	leaves := word(meet.WordLeft, "eng", meet.ReasonLeft, m.Seq+1, "lead", "ops")
	for name, c := range map[string]struct {
		got  meet.Meet
		open bool
		want []meet.Word
	}{
		"a leave": {left, true, []meet.Word{leaves}},
		"the leave that closes": {last, false,
			[]meet.Word{leaves, {Seq: m.Seq + 2, Kind: meet.WordClosing, To: []string{"lead"}, At: at.Add(time.Minute)}}},
		"a fresh session": {fresh, true, []meet.Word{word(meet.WordFreshSession, "eng", "", m.Seq+1, "lead", "eng", "ops")}},
		"a close":         {closed, false, []meet.Word{word(meet.WordClosing, "", "", m.Seq+1, "lead", "ops")}},
		"an idle close":   {idle, false, []meet.Word{word(meet.WordClosing, "", "", m.Seq+1, "lead", "eng", "ops")}},
	} {
		if c.got.Open() != c.open || !reflect.DeepEqual(c.got.Unsent, c.want) {
			t.Errorf("%s: open %v, owes\n%+v\nwant open %v, owing\n%+v", name, c.got.Open(), c.got.Unsent, c.open, c.want)
		}
	}
	if p, out := last.LastOut(); !out || p.Key() != "ops" {
		t.Errorf("the close says %q went last (%v), want ops", p.Key(), out)
	}
}

// A WORD SENT IS TAKEN OFF BY ITS NUMBER: a node that sent an older word clears
// nothing of a newer one, a word stays until everybody is told AND its row is
// published, and clearing it again changes nothing.
//
// Mutation: clear by participant whatever the number, or drop a word on either half
// alone, and this goes red.
func TestAWordSentIsTakenOffByItsNumber(t *testing.T) {
	t.Parallel()
	m, err := threeIn(t).FreshSessionSaid("eng", opened)
	if err == nil {
		m, err = m.FreshSessionSaid("ops", opened)
	}
	if err != nil {
		t.Fatalf("FreshSessionSaid: %v", err)
	}
	older, newer := m.Unsent[0], m.Unsent[1]
	all := []string{"lead", "eng", "ops"}
	got, err := m.Told([]meet.Sent{{Seq: older.Seq, To: all, Recorded: true}})
	if err != nil || !reflect.DeepEqual(got.Unsent, []meet.Word{newer}) {
		t.Fatalf("after word %d was sent the meet owes %+v (%v), want word %d whole", older.Seq, got.Unsent, err, newer.Seq)
	}
	if _, err = got.Told([]meet.Sent{{Seq: older.Seq, To: all, Recorded: true}}); !errors.Is(err, meet.ErrNoChange) {
		t.Errorf("clearing a word gone answered %v, want ErrNoChange", err)
	}
	for name, s := range map[string]meet.Sent{
		"told, no row": {Seq: newer.Seq, To: all}, "a row, nobody told": {Seq: newer.Seq, Recorded: true},
	} {
		if half, err := got.Told([]meet.Sent{s}); err != nil || len(half.Unsent) != 1 {
			t.Errorf("%s: the meet owes %+v (%v), want the word still", name, half.Unsent, err)
		}
	}
	if part, err := got.Told([]meet.Sent{{Seq: newer.Seq, To: []string{"eng"}, Recorded: true}}); err != nil ||
		!slices.Equal(part.Unsent[0].To, []string{"lead", "ops"}) {
		t.Errorf("eng told: the word is still for %+v (%v), want lead and ops", part.Unsent, err)
	}
}

// NO ROOM IS MADE BY LOSING A LEAVE: at the most words a meet holds, the next one
// lets the oldest fresh-session word go, and the record is still one the store takes.
//
// Mutation: drop the oldest word whatever it says, or none, and this goes red.
func TestAFullMeetLetsAFreshSessionWordGoAndNeverALeave(t *testing.T) {
	t.Parallel()
	m, _, err := threeIn(t).LeaveSaid("eng", meet.ReasonLeft, opened)
	for i := 0; err == nil && i < coord.MaxMeetUnsent; i++ {
		m, err = m.FreshSessionSaid("ops", opened)
	}
	if err != nil {
		t.Fatalf("the words: %v", err)
	}
	if len(m.Unsent) != coord.MaxMeetUnsent || m.Unsent[0].Kind != meet.WordLeft || m.Unsent[1].Seq != m.Unsent[0].Seq+2 {
		t.Errorf("the meet owes %+v, want %d words, the leave first and the oldest fresh session gone", m.Unsent,
			coord.MaxMeetUnsent)
	}
}

// SOMEBODY WHO COMES BACK AND GOES AGAIN COSTS NOBODY ELSE'S LEAVE ITS ROOM: a
// participant may leave, be back and leave until the list is full, and what is let go is
// its own older word, never the one leave of somebody else, though that is the oldest.
// With every participant out once and back, the close fits beside each one's word.
//
// Mutation: let the oldest word go once no fresh-session word is left, and this goes red.
func TestAParticipantThatKeepsLeavingLosesNobodyElsesLeave(t *testing.T) {
	t.Parallel()
	out := func(m meet.Meet, key string) (meet.Meet, error) {
		m, _, err := m.LeaveSaid(key, meet.ReasonLeft, opened)
		if err == nil {
			m, _, err = m.Join(key, meet.HowRun, "job-again", "turn-again", opened)
		}
		return m, err
	}
	m, err := out(threeIn(t), "eng")
	first := m.Unsent[0]
	for i := 0; err == nil && i < 2*coord.MaxMeetUnsent; i++ {
		m, err = out(m, "ops")
	}
	if err != nil {
		t.Fatalf("the leaves: %v", err)
	}
	if len(m.Unsent) != coord.MaxMeetUnsent || !reflect.DeepEqual(m.Unsent[0], first) || m.Unsent[9].Seq != m.Seq {
		t.Errorf("the meet owes %+v, want %d words, eng's leave first and ops's newest last", m.Unsent, coord.MaxMeetUnsent)
	}

	var called []meet.Participant
	for _, seat := range []string{"a", "b", "c", "d", "e", "f", "g"} {
		called = append(called, meet.Participant{Seat: seat, State: meet.StateCalled})
	}
	full, _, err := meet.Open(m.ID, meet.Call{Caller: meet.Caller{Seat: "lead", TurnID: "turn-1"}, Summary: "s"}, called,
		opened)
	for range 3 {
		for _, p := range full.Participants {
			if err == nil {
				full, err = out(full, p.Key())
			}
		}
	}
	if err == nil {
		full, err = full.CloseSaid("", meet.CloseIdle, "", opened)
	}
	if err != nil {
		t.Fatalf("the full meet: %v", err)
	}
	about := map[string]bool{}
	for _, w := range full.Unsent {
		about[w.About] = true
	}
	if len(full.Unsent) != coord.MaxMeetUnsent || len(about) != coord.MaxMeetParticipants+1 {
		t.Errorf("the closed meet owes %+v, want a word that each of the %d was out, and the close", full.Unsent,
			coord.MaxMeetParticipants)
	}
}

// WHOM A MEET WAITS FOR IS SAID ONCE HOWEVER OFTEN IT CHANGED UNSENT, so it costs
// nobody's leave its room: at the most words a meet holds, an older word that it waits
// goes where a newer one says for whom it does now.
//
// Mutation: leave such a word out of what a newer one says again, and eng's leave is
// what goes.
func TestAFullMeetKeepsALeaveOverAnOlderWordOfWhomItWaitsFor(t *testing.T) {
	t.Parallel()
	m, _, err := threeIn(t).LeaveSaid("eng", meet.ReasonLeft, opened)
	if err != nil {
		t.Fatalf("eng leaves: %v", err)
	}
	m = outcome(t, m, "lead")
	for i := 0; i < coord.MaxMeetUnsent; i++ {
		// ops waits having read all there is, lead still to answer it; lead answers eng.
		if m, _, err = m.Send("ops", nil, false, "", opened); err != nil {
			t.Fatalf("ops speaks: %v", err)
		}
		if m, err = m.Wait("ops", "job-ops", time.Time{}, opened, m.Seq, nil); err != nil {
			t.Fatalf("ops waits: %v", err)
		}
		m.Budget++
		if m, _, err = m.DoneSaid("lead", opened); err != nil {
			t.Fatalf("lead says its outcome stands: %v", err)
		}
	}
	kinds := map[meet.WordKind]int{}
	for _, w := range m.Unsent {
		kinds[w.Kind]++
	}
	if len(m.Unsent) != coord.MaxMeetUnsent || kinds[meet.WordLeft] != 1 ||
		m.Unsent[len(m.Unsent)-1].Kind != meet.WordAwaited {
		t.Errorf("the meet owes %+v, want %d words, eng's leave among them and the newest that it waits for ops",
			m.Unsent, coord.MaxMeetUnsent)
	}
}

// NO TRANSITION MOVES A PARTICIPANT: the stored record names whom a word is for by
// place, so every transition of a meet, in any order, leaves each participant where
// the call put it, and adds or drops none.
//
// EVERY EXPORTED TRANSITION IS HERE, found by its shape (a method of a meet that
// answers one), so a new one is not in it silently.
//
// Mutation: sort or drop participants in a transition, or add one untested, and this
// goes red.
func TestNoTransitionMovesAParticipant(t *testing.T) {
	t.Parallel()
	at := opened.Add(time.Minute)
	start, _, err := meet.Open(joined(t).ID, meet.Call{Caller: meet.Caller{Seat: "lead", TurnID: "turn-1"}, Summary: "s"},
		[]meet.Participant{{Seat: "zoe", State: meet.StateCalled}, {Seat: "eng", State: meet.StateCalled},
			{Seat: "ops", State: meet.StateCalled}}, opened)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	first := func(m meet.Meet, _ any, err error) (meet.Meet, error) { return m, err }
	steps := map[string]func(meet.Meet) (meet.Meet, error){
		"Join": func(m meet.Meet) (meet.Meet, error) {
			return first(m.Join("ops", meet.HowRun, "job", "turn-ops", at))
		},
		"Decline":     func(m meet.Meet) (meet.Meet, error) { return first(m.Decline("zoe", meet.ReasonLost, at)) },
		"DeclineSaid": func(m meet.Meet) (meet.Meet, error) { return m.DeclineSaid("zoe", meet.ReasonLost, at) },
		"Send":        func(m meet.Meet) (meet.Meet, error) { return first(m.Send("lead", nil, true, "", at)) },
		"Steer": func(m meet.Meet) (meet.Meet, error) {
			return first(m.Steer(iam.ActorHuman, "ada", uuid.New(), at))
		},
		"FreshSessionSaid": func(m meet.Meet) (meet.Meet, error) {
			return m.FreshSessionSaid("ops", at)
		},
		"SendSaid": func(m meet.Meet) (meet.Meet, error) {
			return first(m.SendSaid("lead", nil, false, types.MeetKindOutcome, at))
		},
		"Leave":     func(m meet.Meet) (meet.Meet, error) { return first(m.Leave("eng", meet.ReasonLeft, at)) },
		"LeaveSaid": func(m meet.Meet) (meet.Meet, error) { return first(m.LeaveSaid("eng", meet.ReasonLeft, at)) },
		"Told": func(m meet.Meet) (meet.Meet, error) {
			return m.Told([]meet.Sent{{Seq: m.Unsent[0].Seq, To: []string{"lead"}, Recorded: true}})
		},
		"Wait": func(m meet.Meet) (meet.Meet, error) {
			return m.Wait("ops", "job", at.Add(time.Minute), at, 0, func(meet.Participant) bool { return true })
		},
		"Unwait":     func(m meet.Meet) (meet.Meet, error) { return m.Unwait("ops", "job", at) },
		"HoldUnread": func(m meet.Meet) (meet.Meet, error) { return m.HoldUnread("ops", 0, at) },
		"SayDone":    func(m meet.Meet) (meet.Meet, error) { return first(m.SayDone("ops", at)) },
		"DoneSaid":   func(m meet.Meet) (meet.Meet, error) { return first(m.DoneSaid("ops", at)) },
		"CloseNow":   func(m meet.Meet) (meet.Meet, error) { return m.CloseNow("ops", at) },
		"PostOutcome": func(m meet.Meet) (meet.Meet, error) {
			return first(m.PostOutcome("lead", named.Ref{Kind: named.WorkItem, ID: "t-1", Text: "ENG-1"}))
		},
		"Close":     func(m meet.Meet) (meet.Meet, error) { return first(m.Close("lead", meet.CloseOutcome, at)) },
		"CloseSaid": func(m meet.Meet) (meet.Meet, error) { return m.CloseSaid("lead", meet.CloseOutcome, "lead", at) },
	}
	// What each needs done first.
	before := map[string][]string{"FreshSessionSaid": {"Join"}, "Told": {"Join", "FreshSessionSaid"},
		"Wait": {"Join"}, "Unwait": {"Join", "Wait"}, "HoldUnread": {"Join", "Send"}, "SayDone": {"Join", "SendSaid"},
		"DoneSaid": {"Join", "SendSaid"}, "CloseNow": {"Join", "SendSaid"}, "PostOutcome": {"CloseSaid"}}
	keys := func(m meet.Meet) (out []string) {
		for _, p := range m.Participants {
			out = append(out, p.Key())
		}
		return out
	}
	want := keys(start)
	typ := reflect.TypeFor[meet.Meet]()
	for i := range typ.NumMethod() {
		method := typ.Method(i)
		if method.Type.NumOut() < 2 || method.Type.Out(0) != typ {
			continue
		}
		if steps[method.Name] == nil {
			t.Errorf("%s answers a meet and is not held to this: add it", method.Name)
			continue
		}
		m := start
		for _, name := range append(slices.Clone(before[method.Name]), method.Name) {
			if m, err = steps[name](m); err != nil {
				t.Fatalf("%s before %s: %v", name, method.Name, err)
			}
		}
		if got := keys(m); !slices.Equal(got, want) {
			t.Errorf("after %s the participants are %q, want %q where the call put them", method.Name, got, want)
		}
	}
}
