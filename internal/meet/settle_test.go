package meet_test

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/meet"
)

// outcome is m with an outcome put to it by the participant from names, and what that
// came to.
func outcome(t *testing.T, m meet.Meet, from string) meet.Meet {
	t.Helper()
	next, _, err := m.SendSaid(from, nil, false, types.MeetKindOutcome, opened)
	if err != nil {
		t.Fatalf("%s puts an outcome: %v", from, err)
	}
	return next
}

// done is m with the participant key names done, and what that came to.
func done(t *testing.T, m meet.Meet, key string) meet.Meet {
	t.Helper()
	next, _, err := m.DoneSaid(key, opened)
	if err != nil {
		t.Fatalf("%s says it is done: %v", key, err)
	}
	return next
}

// parked is m with the participant key names parked in it, handed all that was said.
func parked(t *testing.T, m meet.Meet, key string) meet.Meet {
	t.Helper()
	next, err := m.Wait(key, "job-"+key, time.Time{}, opened, m.Seq, nil)
	if err != nil {
		t.Fatalf("%s parks: %v", key, err)
	}
	return next
}

// A MEET CLOSES ONCE EVERYBODY STILL IN IT IS DONE WITH ITS OUTCOME, in the write that
// makes it so, and not before: nobody in it can see what another is still at, so nobody
// decides it for the rest. The one that put the outcome is done by putting it. The close
// is the engine's, and everybody but the last to say so is owed its word.
//
// Mutation: close at the outcome, or while one is still to say so, leave the writer to
// say it too, or owe the last one a word its own call says, and this goes red.
func TestAMeetClosesOnceEverybodyInItIsDone(t *testing.T) {
	t.Parallel()
	m := outcome(t, threeIn(t), "lead")
	if left := m.NotDone(); !m.Open() || !slices.Equal(left, []string{"eng", "ops"}) {
		t.Fatalf("lead put the outcome: open %v, not done %v; want it open, for eng and ops", m.Open(), left)
	}
	m = done(t, m, "eng")
	if left := m.NotDone(); !m.Open() || len(m.Unsent) != 0 || !slices.Equal(left, []string{"ops"}) {
		t.Fatalf("eng is done: open %v, owing %+v, not done %v; want it open, for ops alone", m.Open(), m.Unsent, left)
	}
	m, row, err := m.DoneSaid("ops", opened.Add(time.Minute))
	if err != nil || row.Seat != "ops" || row.OutcomeSeq != 1 || row.MeetID != m.ID {
		t.Fatalf("ops is done = row %+v, %v; want it done with message 1", row, err)
	}
	closing := []meet.Word{{Seq: 2, Kind: meet.WordClosing, To: []string{"lead", "eng"}, At: opened.Add(time.Minute)}}
	if m.Open() || m.ClosedBy != "" || m.CloseReason != meet.CloseOutcome || !reflect.DeepEqual(m.Unsent, closing) {
		t.Errorf("all are done: open %v, closed by %q for %q, owing %+v; want the engine's close on the outcome, owing %+v",
			m.Open(), m.ClosedBy, m.CloseReason, m.Unsent, closing)
	}
	if row := m.ClosedRow(); row.OutcomeSeq != 1 || row.Without != nil {
		t.Errorf("the close's row is %+v, want it on message 1 and without nobody", row)
	}
}

// ONE THAT SAYS WHAT IS MISSING KEEPS THE MEET GOING, and is done once it says so
// after: the writer was told, and answers or puts another outcome.
//
// Mutation: take what is missing as a word that its writer is done, or as a message that
// asks the outcome's writer nothing, and this goes red.
func TestWhatIsMissingKeepsTheMeetGoing(t *testing.T) {
	t.Parallel()
	m := done(t, outcome(t, threeIn(t), "lead"), "ops")
	m, _, err := m.SendSaid("eng", nil, false, types.MeetKindMissing, opened)
	if err != nil {
		t.Fatalf("eng says what is missing: %v", err)
	}
	if left := m.NotDone(); !m.Open() || !slices.Equal(left, []string{"lead", "eng"}) {
		t.Fatalf("not done: %v (open %v); want eng, and lead, whose outcome it says something of", left, m.Open())
	}
	answered, _, err := m.SendSaid("lead", []string{"eng"}, false, "", opened)
	if err != nil || !answered.Open() || !slices.Equal(answered.NotDone(), []string{"eng"}) {
		t.Fatalf("lead answers: not done %v (open %v), %v; want eng alone", answered.NotDone(), answered.Open(), err)
	}
	if closed := done(t, answered, "eng"); closed.Open() {
		t.Error("eng is done with what lead answered, and the meet is still open")
	}
}

// ANOTHER OUTCOME ASKS EVERYBODY AGAIN: what one was done with is not what stands now.
// Another member puts one only once the first one's writer is out of the meet.
//
// Mutation: keep a word said of an outcome that no longer stands, and eng is done with
// one it never read.
func TestAnotherOutcomeAsksEverybodyAgain(t *testing.T) {
	t.Parallel()
	m := done(t, outcome(t, threeIn(t), "lead"), "eng")
	m = outcome(t, m, "lead")
	if left := m.NotDone(); m.Outcome.Seq != 2 || !slices.Equal(left, []string{"eng", "ops"}) {
		t.Errorf("not done with message %d: %v; want eng and ops, asked again", m.Outcome.Seq, left)
	}
	if _, _, err := m.Send("eng", nil, false, types.MeetKindOutcome, opened); !errors.Is(err, meet.ErrOutcomeStands) {
		t.Errorf("eng's outcome beside lead's = %v, want ErrOutcomeStands", err)
	}
	left, _, err := m.Leave("lead", meet.ReasonEnded, opened)
	if err != nil {
		t.Fatalf("lead leaves: %v", err)
	}
	if m = outcome(t, left, "eng"); m.Outcome.By != "eng" || !slices.Equal(m.NotDone(), []string{"ops"}) {
		t.Errorf("eng's outcome with lead gone stands by %q, not done %v; want eng's, for ops", m.Outcome.By, m.NotDone())
	}
}

// A MEET NEVER CLOSES ON WORDS THE OUTCOME'S WRITER HAS NOT WEIGHED: anything said to it
// asks whether the outcome stands, though its message asks nothing. It answers by saying
// so, or by speaking, which closes the meet where it was the last.
//
// Mutation: ask the writer only what a message asks, and eng's words are in no outcome;
// close on a message that asks another something, and ops's answer comes to nobody.
func TestAMeetNeverClosesOnWordsItsWriterHasNotWeighed(t *testing.T) {
	t.Parallel()
	m := done(t, outcome(t, threeIn(t), "lead"), "ops")
	m, _, err := m.SendSaid("eng", nil, false, "", opened)
	if err != nil {
		t.Fatalf("eng speaks: %v", err)
	}
	if m = done(t, m, "eng"); !m.Open() || !slices.Equal(m.NotDone(), []string{"lead"}) {
		t.Fatalf("after eng spoke and said it is done: open %v, not done %v; want lead still to weigh it", m.Open(),
			m.NotDone())
	}
	if stands := done(t, m, "lead"); stands.Open() || stands.CloseReason != meet.CloseOutcome {
		t.Errorf("lead says its outcome stands: open %v, closed for %q; want the close", stands.Open(), stands.CloseReason)
	}
	spoke, seq, err := m.SendSaid("lead", nil, false, "", opened)
	if err != nil || spoke.Open() || spoke.CloseReason != meet.CloseOutcome || seq != m.Seq+1 ||
		len(spoke.Unsent) != 1 || !slices.Equal(spoke.Unsent[0].To, []string{"eng", "ops"}) {
		t.Errorf("lead answers eng: open %v, closed for %q, message %d, owing %+v, %v; want the close behind it, owed to "+
			"the other two", spoke.Open(), spoke.CloseReason, seq, spoke.Unsent, err)
	}
	asks, _, err := m.SendSaid("lead", []string{"ops"}, true, "", opened)
	if err != nil || !asks.Open() || !slices.Equal(asks.NotDone(), []string{"ops"}) {
		t.Errorf("lead asks ops something: open %v, not done %v, %v; want it open, for ops's answer", asks.Open(),
			asks.NotDone(), err)
	}
}

// A MESSAGE THAT SPENDS THE BUDGET CLOSES THE MEET BEHIND IT, for its budget, unless it
// leaves everybody done, which is then why it closed. The engine's own word spends none.
//
// Mutation: count the engine's word, leave a meet of a spent budget open, or say budget
// over an outcome everybody is done with, and a case goes red.
func TestAMessageThatSpendsTheBudgetClosesTheMeet(t *testing.T) {
	t.Parallel()
	last := joined(t)
	last.Used = last.Budget - 1
	m, _, err := last.SendSaid("eng", nil, false, "", opened)
	if err != nil || m.Open() || m.CloseReason != meet.CloseBudget || !slices.Equal(m.Unsent[0].To, []string{"lead"}) {
		t.Errorf("the last message = closed for %q (open %v), owing %+v, %v; want the budget's close, owed to lead",
			m.CloseReason, m.Open(), m.Unsent, err)
	}
	if m, _, err := last.SendSaid("", nil, false, "", opened); err != nil || !m.Open() {
		t.Errorf("the engine's word at the last message: open %v, %v; want it open", m.Open(), err)
	}
	settles, _, err := outcome(t, last, "lead").SendSaid("eng", nil, false, "", opened)
	if err != nil || settles.CloseReason != meet.CloseBudget {
		t.Errorf("the last message, eng not done = closed for %q, %v; want the budget's", settles.CloseReason, err)
	}
	asked := done(t, said(t, outcome(t, last, "lead"), "", "eng"), "eng")
	if asked.Open() {
		t.Error("the engine's word to eng left lead's outcome in doubt")
	}
	weigh := outcome(t, last, "lead")
	weigh.Used--
	if weigh, _, err = weigh.SendSaid("eng", nil, false, "", opened); err != nil {
		t.Fatalf("eng speaks: %v", err)
	}
	if weigh, _, err = done(t, weigh, "eng").SendSaid("lead", nil, false, "", opened); err != nil ||
		weigh.CloseReason != meet.CloseOutcome {
		t.Errorf("the last message, which leaves everybody done = closed for %q, %v; want its outcome's",
			weigh.CloseReason, err)
	}
}

// NOBODY IS WAITED FOR ONCE IT IS OUT: the going of the last one a meet waited for closes
// it on its outcome, though two are left in it, and with one left it says that too.
//
// Mutation: ask of those out of the meet, or close a meet two are done with as one
// everybody left, and this goes red.
func TestTheGoingOfTheLastOneWaitedForClosesTheMeet(t *testing.T) {
	t.Parallel()
	m := done(t, outcome(t, threeIn(t), "lead"), "eng")
	left, row, err := m.LeaveSaid("ops", meet.ReasonEnded, opened.Add(time.Minute))
	if err != nil || row != nil || left.Open() || left.CloseReason != meet.CloseOutcome || left.NotDone() != nil {
		t.Errorf("ops's run ends: open %v, closed for %q, row %+v, %v; want the close on the outcome, its word saying both",
			left.Open(), left.CloseReason, row, err)
	}
	if p, out := left.LastOut(); !out || p.Key() != "ops" || !slices.Equal(left.Unsent[0].To, []string{"lead", "eng"}) {
		t.Errorf("the closing word is about %q (%v), owed to %v; want ops's going, told to the other two", p.Key(), out,
			left.Unsent[0].To)
	}
	called, _ := called(t) // lead joined, eng called
	declined, err := outcome(t, called, "lead").DeclineSaid("eng", meet.ReasonAtCapacity, opened)
	if err != nil || declined.CloseReason != meet.CloseOutcome {
		t.Errorf("the last one asked cannot join: closed for %q, %v; want its outcome", declined.CloseReason, err)
	}
}

// ONE THAT WAS DONE LEAVES A MEET THAT GOES ON WITHOUT A WORD: nobody waits for it, and
// the word would end every wait and carry on every parked run to say so. Its row is the
// caller's to publish. One that was not done, and one whose going leaves a single member,
// are said.
//
// Mutation: say every leave, or drop the row of one unsaid, and a case goes red.
func TestOneThatWasDoneLeavesWithoutAWord(t *testing.T) {
	t.Parallel()
	m := done(t, outcome(t, threeIn(t), "lead"), "eng")
	left, row, err := m.LeaveSaid("eng", meet.ReasonEnded, opened)
	if err != nil || !left.Open() || len(left.Unsent) != 0 || row == nil || row.Seat != "eng" || row.Reason != "ended" {
		t.Fatalf("eng, done, leaves: open %v, owing %+v, row %+v, %v; want it open, no word, and eng's row", left.Open(),
			left.Unsent, row, err)
	}
	alone, row, err := left.LeaveSaid("lead", meet.ReasonEnded, opened)
	if err != nil || row != nil || alone.CloseReason != meet.CloseEveryoneLeft {
		t.Errorf("lead, done, leaves ops alone: closed for %q, row %+v, %v; want everyone_left, its word saying it",
			alone.CloseReason, row, err)
	}
	owes, row, err := m.LeaveSaid("ops", meet.ReasonEnded, opened)
	if err != nil || row != nil || len(owes.Unsent) != 1 {
		t.Errorf("ops, not done, leaves: owing %+v, row %+v, %v; want its word", owes.Unsent, row, err)
	}
}

// ANYBODY IN A MEET CLOSES IT ON THE OUTCOME THAT STANDS WITHOUT THOSE NOT DONE, who are
// named; the one closing is done by it. Where that leaves nobody it is the engine's close
// like any other, since nobody is closed out.
//
// Mutation: drop who was not done, name the closer among them, or name a closer where
// nobody was closed out, and a case goes red.
func TestAnybodyClosesAMeetWithoutThoseNotDone(t *testing.T) {
	t.Parallel()
	m, err := outcome(t, threeIn(t), "lead").CloseNow("eng", opened)
	if err != nil || m.Open() || m.ClosedBy != "eng" || m.CloseReason != meet.CloseOutcome {
		t.Fatalf("eng closes without ops: open %v, by %q for %q, %v", m.Open(), m.ClosedBy, m.CloseReason, err)
	}
	if row := m.ClosedRow(); !slices.Equal(row.Without, []string{"ops"}) || row.ClosedBy != "eng" || row.OutcomeSeq != 1 {
		t.Errorf("its row is %+v, want it by eng, on message 1, without ops", row)
	}
	if to := m.Unsent[0].To; !slices.Equal(to, []string{"lead", "ops"}) {
		t.Errorf("the closing word is owed to %v, want lead and ops", to)
	}
	last, err := outcome(t, joined(t), "lead").CloseNow("eng", opened)
	if err != nil || last.ClosedBy != "" || last.ClosedRow().Without != nil {
		t.Errorf("eng, the last not done, closes: by %q, without %v, %v; want nobody closed out", last.ClosedBy,
			last.ClosedRow().Without, err)
	}
}

// WHERE EVERYBODY NOT DONE WAITS, THEY ARE TOLD THE MEET WAITS FOR THEM: nobody else has
// anything left to say, so they would wait for each other, or for nobody, until the meet
// went idle. Told once, by the write that made it so, and never while one is at work.
//
// Mutation: tell nobody, tell one at work, or tell them again once told, and a case goes
// red.
func TestThoseWhoWaitAreToldTheMeetWaitsForThem(t *testing.T) {
	t.Parallel()
	awaited := func(m meet.Meet) (to []string) {
		for _, w := range m.Unsent {
			if w.Kind == meet.WordAwaited {
				to = append(to, w.To...)
			}
		}
		return to
	}
	put := outcome(t, threeIn(t), "lead")
	working := done(t, put, "ops")
	if to := awaited(working); to != nil {
		t.Errorf("eng works on, and is told %v", to)
	}
	alone := done(t, parked(t, put, "eng"), "ops")
	if to := awaited(alone); !slices.Equal(to, []string{"eng"}) {
		t.Errorf("eng waits where the others are done: told are %v, want eng", to)
	}
	if again := done(t, said(t, alone, "eng"), "lead"); len(awaited(again)) != 1 {
		t.Errorf("eng, told already and at work, is told again: %v", awaited(again))
	}
	// Two that wait for each other, once the third says its outcome stands.
	spoke, _, err := put.SendSaid("ops", nil, false, "", opened)
	if err != nil {
		t.Fatalf("ops speaks: %v", err)
	}
	both := parked(t, parked(t, spoke, "eng"), "ops")
	if both = done(t, both, "lead"); !slices.Equal(awaited(both), []string{"eng", "ops"}) {
		t.Errorf("eng and ops wait for each other: told are %v, want both", awaited(both))
	}
	heard := parked(t, parked(t, spoke, "eng"), "ops")
	if heard, _, err = heard.SendSaid("lead", []string{"eng"}, false, "", opened); err != nil || awaited(heard) != nil {
		t.Errorf("lead answers eng, whose wait that ends: told are %v, %v; want nobody", awaited(heard), err)
	}
}

// ONE THAT COMES BACK IS DONE WITH NOTHING until it says so again: another run of the seat
// is in the meet now, which has weighed none of it.
//
// Mutation: keep the word of the run that left, and the meet closes without the one in it.
func TestOneThatComesBackIsDoneWithNothing(t *testing.T) {
	t.Parallel()
	m, _, err := done(t, outcome(t, threeIn(t), "lead"), "eng").Leave("eng", meet.ReasonEnded, opened)
	if err == nil {
		m, _, err = m.Join("eng", meet.HowRun, "job-again", "turn-again", opened)
	}
	if err != nil {
		t.Fatalf("eng comes back: %v", err)
	}
	if left := m.NotDone(); !slices.Equal(left, []string{"eng", "ops"}) {
		t.Errorf("not done: %v, want eng, back in another run, and ops", left)
	}
}

// WHOEVER PUT THE OUTCOME POSTS IT, and once it has left the first still in the meet
// does, so the outcome of a meet whose writer's run ended is somebody's to post; with
// none put, the caller posts what was settled.
//
// Mutation: name the caller whoever put it, or the writer though it left, and a case goes
// red.
func TestWhoeverPutTheOutcomePostsIt(t *testing.T) {
	t.Parallel()
	gone := func(m meet.Meet, key string) meet.Meet {
		t.Helper()
		m, _, err := m.Leave(key, meet.ReasonEnded, opened)
		if err != nil {
			t.Fatalf("%s leaves: %v", key, err)
		}
		return m
	}
	three := threeIn(t)
	for name, c := range map[string]struct {
		m    meet.Meet
		want string
	}{
		"none put":                        {three, "lead"},
		"none put, the caller gone":       {gone(three, "lead"), "eng"},
		"put by eng":                      {outcome(t, three, "eng"), "eng"},
		"put by eng, who left":            {gone(outcome(t, three, "eng"), "eng"), "lead"},
		"put by a run of the caller's":    {outcome(t, withRuns(t), "lead/turn-2"), "lead/turn-2"},
		"put by the caller, everyone out": {gone(gone(outcome(t, joined(t), "lead"), "lead"), "eng"), "lead"},
	} {
		if got := c.m.Poster(); got != c.want {
			t.Errorf("%s: %q posts it, want %q", name, got, c.want)
		}
	}
}
