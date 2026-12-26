package meet_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/named"
)

var (
	opened = time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	token  = "ghp_" + strings.Repeat("b", 36)
)

// called is a meet lead called, eng claimed on node-b and qa declined at
// capacity, with the call's row.
func called(t *testing.T) (meet.Meet, types.MeetCalled) {
	t.Helper()
	m, row, err := meet.Open(uuid.New(), meet.Call{
		Caller:  meet.Caller{Seat: "lead", TurnID: "turn-1", LaunchID: "launch-1"},
		Summary: "settle the release date " + token, Work: meet.Ref{Kind: named.WorkItem, ID: "t-1"}, Depth: 1,
	}, []meet.Participant{
		{Seat: "eng", Needed: true, State: meet.StateCalled, ClaimedBy: &meet.Claim{Node: "node-b", Epoch: 7}},
		{Seat: "qa", State: meet.StateCalled},
	}, opened)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if m, _, err = m.Decline("qa", meet.ReasonAtCapacity, opened); err != nil {
		t.Fatalf("Decline: %v", err)
	}
	return m, row
}

// joined is the called meet with eng joined in the run its call started.
func joined(t *testing.T) meet.Meet {
	t.Helper()
	m, _ := called(t)
	m, _, err := m.Join("eng", meet.HowStarted, "launch-2", "turn-2", opened.Add(time.Second))
	if err != nil {
		t.Fatalf("Join: %v", err)
	}
	return m
}

// A CALL OPENS THE MEET WITH ITS CALLER IN IT AND EVERY SEAT IT NAMES
// CALLED, AND ITS ROW SAYS WHAT THE RECORD DOES: every seat named, and the
// title redacted in both, because the record and the row are what people read
// afterwards.
//
// Mutation: leave the caller out of the participants, and lead cannot speak in
// its own meet; skip the redaction, and the token is in the record.
func TestACallOpensTheMeetWithItsCallerInItAndOneRowSayingSo(t *testing.T) {
	t.Parallel()
	m, row, err := meet.Open(uuid.New(), meet.Call{
		Caller:  meet.Caller{Seat: "lead", TurnID: "turn-1", LaunchID: "launch-1"},
		Summary: "settle the release date " + token, Work: meet.Ref{Kind: named.WorkItem, ID: "t-1"}, Depth: 1,
	}, []meet.Participant{
		{Seat: "eng", Needed: true, State: meet.StateCalled, ClaimedBy: &meet.Claim{Node: "node-b", Epoch: 7}},
		{Seat: "qa", State: meet.StateCalled},
	}, opened)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	lead, ok := m.Participant("lead")
	if !ok || lead.State != meet.StateJoined || lead.How != meet.HowRun || lead.TurnID != "turn-1" ||
		m.Participants[0].Seat != "lead" {
		t.Errorf("the caller stands %+v (in it: %v), want it first, joined in its own run", lead, ok)
	}
	if !m.Open() || m.Budget != meet.MessageBudget || m.Conversation != "meet:"+m.ID.String() ||
		!m.OpenedAt.Equal(opened) || !m.LastAt.Equal(opened) {
		t.Errorf("the meet opened as %+v", m)
	}
	if strings.Contains(m.Summary, token) || strings.Contains(row.Summary, token) ||
		!strings.HasPrefix(m.Summary, "settle the release date") || row.Summary != m.Summary {
		t.Errorf("the title is %q on the record and %q on the row, want it redacted in both", m.Summary, row.Summary)
	}
	for _, p := range m.Participants[1:] {
		if p.State != meet.StateCalled || p.At != opened {
			t.Errorf("%s opened %+v, want it called", p.Seat, p)
		}
	}
	if eng, _ := m.Participant("eng"); !eng.Needed || eng.ClaimedBy == nil || *eng.ClaimedBy != (meet.Claim{
		Node: "node-b", Epoch: 7}) {
		t.Errorf("eng opened %+v, want it needed, under node-b's claim", eng)
	}
	if row.MeetID != m.ID || row.Caller != "lead" || row.TurnID != "turn-1" || row.Depth != 1 ||
		row.Work != (types.MeetRef{Kind: named.WorkItem, ID: "t-1"}) || !slices.Equal(row.Seats, []string{"eng", "qa"}) {
		t.Errorf("the call's row is %+v, want every seat it called", row)
	}
	if meet.MaxColleagues+1 != coord.MaxMeetParticipants {
		t.Errorf("a meet holds %d colleagues and its caller, and the fleet's record %d seats",
			meet.MaxColleagues, coord.MaxMeetParticipants)
	}
}

// A CALL THE RECORD COULD NOT HOLD IS REFUSED, before anything is written, and
// says what to change.
func TestACallTheRecordCannotHoldIsRefused(t *testing.T) {
	t.Parallel()
	caller := meet.Caller{Seat: "lead", TurnID: "turn-1"}
	seats := func(n int) []meet.Participant {
		out := make([]meet.Participant, n)
		for i := range out {
			out[i] = meet.Participant{Seat: string(rune('a' + i)), State: meet.StateCalled}
		}
		return out
	}
	for name, c := range map[string]struct {
		call  meet.Call
		seats []meet.Participant
	}{
		"no title":            {meet.Call{Caller: caller, Summary: "  "}, seats(1)},
		"a title past bound":  {meet.Call{Caller: caller, Summary: strings.Repeat("é", meet.MaxSummaryRunes+1)}, seats(1)},
		"nobody to meet":      {meet.Call{Caller: caller, Summary: "x"}, nil},
		"too many colleagues": {meet.Call{Caller: caller, Summary: "x"}, seats(meet.MaxColleagues + 1)},
		"the caller named":    {meet.Call{Caller: caller, Summary: "x"}, []meet.Participant{{Seat: "lead", State: meet.StateCalled}}},
		"a seat named twice":  {meet.Call{Caller: caller, Summary: "x"}, append(seats(1), seats(1)...)},
		"a seat not called": {meet.Call{Caller: caller, Summary: "x"},
			[]meet.Participant{{Seat: "qa", State: meet.StateJoined, How: meet.HowRun}}},
		"work of no kind": {meet.Call{Caller: caller, Summary: "x", Work: meet.Ref{Kind: "ticket", ID: "t-1"}},
			seats(1)},
		"work with no id": {meet.Call{Caller: caller, Summary: "x", Work: meet.Ref{Kind: named.WorkItem}}, seats(1)},
	} {
		if _, _, err := meet.Open(uuid.New(), c.call, c.seats, opened); err == nil {
			t.Errorf("%s: the call was made", name)
		}
	}
	if _, _, err := meet.Open(uuid.Nil, meet.Call{Caller: caller, Summary: "x"}, seats(1), opened); err == nil {
		t.Error("a meet of no id was opened")
	}
	if _, _, err := meet.Open(uuid.New(), meet.Call{Caller: caller, Summary: "x"},
		seats(meet.MaxColleagues), opened); err != nil {
		t.Errorf("a call of %d colleagues = %v, want it made", meet.MaxColleagues, err)
	}
}

// A TRANSITION NEVER CHANGES THE MEET IT WAS CALLED ON: inside Update's apply
// a refused attempt is asked again from the record as it stands, and a meet
// the caller still holds must read as it did.
func TestATransitionNeverChangesTheMeetItWasCalledOn(t *testing.T) {
	t.Parallel()
	m := joined(t)
	before := m.Participants[1]
	if _, _, err := m.Leave("eng", meet.ReasonEnded, opened.Add(time.Minute)); err != nil {
		t.Fatalf("Leave: %v", err)
	}
	if _, _, err := m.Send("eng", nil, true, "", opened.Add(time.Minute)); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if m.Participants[1].State != meet.StateJoined || m.Participants[1].Asked != before.Asked || m.Seq != 0 {
		t.Errorf("the meet transitions were called on changed: %+v", m.Participants[1])
	}
}

// A MOVE THAT WOULD CHANGE NOTHING IS ErrNoChange, so the hold guard, the
// router's stale-delivery rules and an idle close can race one another and
// only the first writes, and publishes, anything.
func TestAMoveThatWouldChangeNothingIsNoChange(t *testing.T) {
	t.Parallel()
	at := opened.Add(time.Minute)
	m := joined(t)
	left, _, err := m.Leave("eng", meet.ReasonPaused, at)
	if err != nil {
		t.Fatalf("Leave: %v", err)
	}
	closed, _, err := m.Close("", meet.CloseIdle, at)
	if err != nil {
		t.Fatalf("Close: %v", err)
	}
	for name, err := range map[string]error{
		"leaving again":         second(left.Leave("eng", meet.ReasonEnded, at)),
		"leaving a declined":    second(m.Leave("qa", meet.ReasonEnded, at)),
		"declining a joined":    second(m.Decline("eng", meet.ReasonAtCapacity, at)),
		"declining a declined":  second(m.Decline("qa", meet.ReasonLost, at)),
		"joining the same run":  second(m.Join("eng", meet.HowStarted, "launch-2", "turn-2", at)),
		"closing again":         second(closed.Close("lead", meet.CloseOutcome, at)),
		"leaving a closed meet": second(closed.Leave("eng", meet.ReasonEnded, at)),
	} {
		if !errors.Is(err, meet.ErrNoChange) {
			t.Errorf("%s = %v, want ErrNoChange", name, err)
		}
	}
}

// second is a transition's error, its record and row let go.
func second[R any](_ meet.Meet, _ R, err error) error { return err }

// EACH REFUSAL IS ITS OWN ERROR, so a tool tells its agent what to do.
func TestEachRefusalIsItsOwnError(t *testing.T) {
	t.Parallel()
	at := opened.Add(time.Minute)
	m := joined(t)
	closed, _, err := m.Close("lead", meet.CloseOutcome, at)
	if err != nil {
		t.Fatalf("Close: %v", err)
	}
	put := outcome(t, m, "lead")
	kind := func(m meet.Meet, from string, to []string, kind types.MeetMessageKind) error {
		_, _, err := m.Send(from, to, false, kind, at)
		return err
	}
	_, _, sendClosed := closed.Send("eng", nil, false, "", at)
	_, _, sendStranger := m.Send("mallory", nil, false, "", at)
	_, _, sendCalled := m.Send("qa", nil, false, "", at)
	_, _, sendToStranger := m.Send("eng", []string{"mallory"}, false, "", at)
	for name, c := range map[string]struct{ got, want error }{
		"joining a closed meet":    {second(closed.Join("qa", meet.HowRun, "l", "t", at)), meet.ErrClosed},
		"sending in a closed meet": {sendClosed, meet.ErrClosed},
		"a stranger sending":       {sendStranger, meet.ErrNotParticipant},
		"a declined seat sending":  {sendCalled, meet.ErrNotParticipant},
		"addressing a stranger":    {sendToStranger, meet.ErrNotParticipant},
		"a stranger joining":       {second(m.Join("mallory", meet.HowRun, "l", "t", at)), meet.ErrNotParticipant},
		"done with no outcome":     {second(m.SayDone("eng", at)), meet.ErrNoOutcome},
		"missing in no outcome":    {kind(m, "eng", nil, types.MeetKindMissing), meet.ErrNoOutcome},
		"closing on no outcome":    {only(m.CloseNow("lead", at)), meet.ErrNoOutcome},
		"another's outcome stands": {kind(put, "eng", nil, types.MeetKindOutcome), meet.ErrOutcomeStands},
		"done again":               {second(put.SayDone("lead", at)), meet.ErrNoChange},
		"a declined seat done":     {second(put.SayDone("qa", at)), meet.ErrNotParticipant},
		"done in a closed meet":    {second(closed.SayDone("eng", at)), meet.ErrClosed},
		"closing a closed meet":    {only(closed.CloseNow("lead", at)), meet.ErrClosed},
	} {
		if !errors.Is(c.got, c.want) {
			t.Errorf("%s = %v, want %v", name, c.got, c.want)
		}
	}
	for name, err := range map[string]error{
		"a seat's closing word":             kind(m, "eng", nil, types.MeetKindClosing),
		"the engine's outcome":              kind(m, "", nil, types.MeetKindOutcome),
		"an outcome to one of the meet":     kind(m, "lead", []string{"eng"}, types.MeetKindOutcome),
		"what is missing, to one of it":     kind(put, "eng", []string{"lead"}, types.MeetKindMissing),
		"a kind this build does not know":   kind(m, "lead", nil, "a_later_kind"),
		"a close by a seat not in the meet": second(m.Close("mallory", meet.CloseOutcome, at)),
	} {
		if err == nil {
			t.Errorf("%s was taken", name)
		}
	}
}

// only is a transition's error, its record let go.
func only(_ meet.Meet, err error) error { return err }

// THE BUDGET COUNTS THE PARTICIPANTS' MESSAGES ALONE: the engine's word (a
// seat leaving, the close) is numbered with them but spends none of it, so it
// can always be said, the closing one included. Nor does the first outcome, so a
// meet always has room for one; another one does.
//
// Mutation: count the engine's messages, or the first outcome, and the sixteenth
// seat's message is refused; drop the check, or never count an outcome, and one
// past the budget is sent.
func TestTheBudgetCountsOnlyTheParticipantsMessages(t *testing.T) {
	t.Parallel()
	m := outcome(t, joined(t), "lead")
	at := opened.Add(time.Minute)
	if m.Used != 0 {
		t.Errorf("the first outcome spent %d of the budget, want none of it", m.Used)
	}
	var err error
	for i := range meet.MessageBudget {
		if m, _, err = m.Send("", nil, false, "", at); err != nil {
			t.Fatalf("the engine's word %d: %v", i, err)
		}
		from := []string{"lead", "eng"}[i%2]
		if m, _, err = m.Send(from, nil, false, "", at); err != nil {
			t.Fatalf("message %d of the budget: %v", i+1, err)
		}
	}
	for from, kind := range map[string]types.MeetMessageKind{"eng": "", "lead": types.MeetKindOutcome} {
		if _, _, err := m.Send(from, nil, false, kind, at); !errors.Is(err, meet.ErrBudgetSpent) {
			t.Errorf("%s's message past the budget = %v, want ErrBudgetSpent", from, err)
		}
	}
	m, seq, err := m.Send("", nil, false, types.MeetKindClosing, at)
	if err != nil || seq != 2*meet.MessageBudget+2 || m.Used != meet.MessageBudget {
		t.Errorf("the engine's closing word = seq %d, used %d, %v; want it numbered after every message and "+
			"counted against nothing", seq, m.Used, err)
	}
}

// A SEND MARKS WHO SPOKE AND WHO WAS ASKED: what a seat's wait and the
// router read to tell an answer owed from one given. A seat that joins later
// starts from the seq it joined at.
func TestASendMarksWhoSpokeAndWhoWasAskedAndAJoinWhereItStarts(t *testing.T) {
	t.Parallel()
	at := opened.Add(time.Minute)
	m := joined(t)
	m, seq, err := m.Send("lead", []string{"eng"}, true, "", at)
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	lead, _ := m.Participant("lead")
	eng, _ := m.Participant("eng")
	qa, _ := m.Participant("qa")
	if seq != 1 || lead.Spoke != 1 || eng.Asked != 1 || qa.Asked != 0 || lead.Asked != 0 || !m.LastAt.Equal(at) {
		t.Errorf("after lead asked eng: lead %+v, eng %+v, qa %+v", lead, eng, qa)
	}
	m, _, err = m.Send("eng", nil, true, "", at)
	if err != nil {
		t.Fatalf("Send to everyone: %v", err)
	}
	lead, _ = m.Participant("lead")
	qa, _ = m.Participant("qa")
	if lead.Asked != 2 || qa.Asked != 0 {
		t.Errorf("a message to everyone asked lead at %d and qa at %d, want lead at 2 and qa, declined, never",
			lead.Asked, qa.Asked)
	}
	m, row, err := m.Join("qa", meet.HowStarted, "launch-3", "turn-3", at)
	if err != nil {
		t.Fatalf("a declined seat joining after all: %v", err)
	}
	qa, _ = m.Participant("qa")
	if qa.Since != 2 || qa.Reason != "" || row.Seat != "qa" || row.How != "started" || row.TurnID != "turn-3" {
		t.Errorf("qa joined as %+v with row %+v, want it in from seq 2", qa, row)
	}
}

// A CLOSE ENDS EVERY WAIT, and its row says how long the meet ran, how many
// messages it carried, on which outcome it closed and without whom.
func TestACloseEndsEveryWaitAndItsRowCountsTheMeet(t *testing.T) {
	t.Parallel()
	m := joined(t)
	m, err := update(m, func(m meet.Meet) (meet.Meet, error) {
		m.Participants[1].Waiting = &meet.Waiting{Job: "job-2"}
		return m, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	m, _, _ = m.Send("lead", nil, false, "", opened)
	if _, row, err := m.Close("", meet.CloseIdle, opened); err != nil || row.OutcomeSeq != 0 || row.Without != nil {
		t.Errorf("a close with no outcome put = %+v, %v; want none on its row, and nobody it closed without", row, err)
	}
	m = outcome(t, m, "lead")
	closed, row, err := m.Close("lead", meet.CloseOutcome, opened.Add(90*time.Second))
	if err != nil {
		t.Fatalf("Close: %v", err)
	}
	if eng, _ := closed.Participant("eng"); eng.Waiting != nil || closed.Open() || closed.ClosedBy != "lead" {
		t.Errorf("after the close eng waits %+v and the meet is %+v", eng.Waiting, closed)
	}
	if row.CloseReason != "outcome" || row.ClosedBy != "lead" || row.MessageCount != 2 || row.DurationMS != 90_000 ||
		row.OutcomeSeq != 2 || !slices.Equal(row.Without, []string{"eng"}) {
		t.Errorf("the close's row is %+v, want it on message 2, without eng", row)
	}
}

// A JOIN TAKES A STARTED TURN BEFORE ITS LAUNCH IS KNOWN, and a seat in the
// meet that turns up in another run on the work joins in that run, keeping
// what it has heard: the run, not the seat, is what a message reaches.
func TestAJoinTakesAStartedTurnWithNoLaunchAndASeatsMoveToAnotherRun(t *testing.T) {
	t.Parallel()
	at := opened.Add(time.Minute)
	m, _ := called(t)
	m, _, err := m.Join("eng", meet.HowStarted, "", "turn-2", at)
	if err != nil {
		t.Fatalf("a started join with no launch yet: %v", err)
	}
	if _, _, err := m.Join("eng", meet.HowStarted, "", "turn-2", at); !errors.Is(err, meet.ErrNoChange) {
		t.Errorf("the same join again = %v, want ErrNoChange", err)
	}
	m, _, _ = m.Send("lead", nil, false, "", at)
	m, row, err := m.Join("eng", meet.HowRun, "launch-9", "turn-9", at)
	if err != nil {
		t.Fatalf("a move to another run: %v", err)
	}
	if eng, _ := m.Participant("eng"); eng.LaunchID != "launch-9" || eng.How != meet.HowRun || eng.Since != 0 ||
		row.LaunchID != "launch-9" {
		t.Errorf("eng moved as %+v with row %+v, want it in launch-9, in from the start", eng, row)
	}
}

// update is m changed by apply, as a test sets a field no transition does.
func update(m meet.Meet, apply func(meet.Meet) (meet.Meet, error)) (meet.Meet, error) {
	m.Participants = append([]meet.Participant(nil), m.Participants...)
	return apply(m)
}

// A MESSAGE'S ROW CARRIES ITS WORDS REDACTED: the record never holds them, and
// the row is what people read afterwards.
func TestAMessagesRowCarriesItsWordsRedacted(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	row := meet.MessageSent(id, 3, "eng", []string{"lead"}, "the key is "+token, true, types.MeetKindMissing)
	if strings.Contains(row.Content, token) || !strings.HasPrefix(row.Content, "the key is") ||
		row.MeetID != id || row.Seq != 3 || row.Sender != "eng" || !row.AsksAnswer || len(row.To) != 1 ||
		row.Kind != types.MeetKindMissing {
		t.Errorf("the message's row is %+v", row)
	}
}
