package meet_test

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/meet"
)

// steered is m with a message to everyone in it from the person holding the seat name, at at.
func steered(t *testing.T, m meet.Meet, name string, at time.Time) meet.Meet {
	t.Helper()
	next, _, err := m.Steer(iam.ActorHuman, name, uuid.New(), at)
	if err != nil {
		t.Fatalf("%s speaks: %v", name, err)
	}
	return next
}

// asks is m with a message from the participant from asking whoever to names for an
// answer, at at.
func asks(t *testing.T, m meet.Meet, at time.Time, from string, to ...string) meet.Meet {
	t.Helper()
	next, _, err := m.Send(from, to, true, "", at)
	if err != nil {
		t.Fatalf("%s asks %v: %v", from, to, err)
	}
	return next
}

// A PERSON SPEAKS IN A MEET AND IS NEVER IN IT: their message has its number in the meet's
// one order, reaches everyone who joined and takes nothing off the members' budget, and
// they are no participant for it. SO THE MEET CLOSES WITHOUT THEM: asked something and
// gone, they hold up nobody, whoever posts the outcome is a member, and no clock runs.
//
// Mutation: count the message against the budget, leave a member's wait standing, or hold
// the close for a person who has not answered, and this goes red.
func TestAPersonSpeaksInAMeetAndIsNeverInIt(t *testing.T) {
	t.Parallel()
	at := opened.Add(time.Minute)
	m := said(t, threeIn(t), "lead")
	request := uuid.New()
	spoke, seq, err := m.Steer(iam.ActorHuman, "ada", request, at)
	if err != nil {
		t.Fatalf("Steer: %v", err)
	}
	if seq != 2 || spoke.Seq != 2 || spoke.Used != m.Used || spoke.Budget != m.Budget+3 || spoke.Steered != 1 ||
		!spoke.LastAt.Equal(at) {
		t.Errorf("ada's message is %d of %d, used %d of %d, %d from people, last at %s; want message 2, nothing "+
			"used and room for an answer from each of the three", seq, spoke.Seq, spoke.Used, spoke.Budget,
			spoke.Steered, spoke.LastAt)
	}
	for _, p := range spoke.Participants {
		if p.Unread != seq || p.Owes() {
			t.Errorf("%s has message %d unread and owes an answer: %v; want ada's, asking nothing of it", p.Key(),
				p.Unread, p.Owes())
		}
	}
	if _, in := spoke.Participant("ada"); in || spoke.Seated() != 3 {
		t.Errorf("ada is a participant: %v, of %d in the meet; want none and three", in, spoke.Seated())
	}
	want := meet.Person{Kind: iam.ActorHuman, Name: "ada", Spoke: 2, At: at, Request: request}
	if got, ok := spoke.Person("ada"); !ok || got != want {
		t.Errorf("the meet names ada as %+v (%v), want %+v", got, ok, want)
	}
	if len(m.People) != 0 || m.Seq != 1 || m.Participants[0].Unread == seq {
		t.Errorf("the meet ada spoke in changed under its reader: %+v", m)
	}

	closed := outcome(t, asks(t, spoke, at, "eng", "ada"), "lead")
	for _, key := range []string{"eng", "ops"} {
		closed = done(t, closed, key)
	}
	if closed.Open() || closed.CloseReason != meet.CloseOutcome || closed.Poster() != "lead" {
		t.Errorf("with ada asked and silent and everybody in it done, the meet is open: %v, closed for %q, posted by "+
			"%q; want it closed on lead's outcome", closed.Open(), closed.CloseReason, closed.Poster())
	}
}

// WHAT A PERSON SAYS ASKS WHOEVER WAS DONE WITH THE OUTCOME AGAIN: the agents ended on
// words that did not have it, so each weighs it before the meet closes, and none has to
// where no outcome stands yet.
//
// Mutation: mark nobody, and the meet closes on ops alone; mark only the outcome's writer,
// and eng never weighs it.
func TestWhatAPersonSaysAsksThoseDoneWithTheOutcomeAgain(t *testing.T) {
	t.Parallel()
	m := steered(t, done(t, outcome(t, threeIn(t), "lead"), "eng"), "ada", opened)
	if left := m.NotDone(); !m.Open() || !slices.Equal(left, []string{"lead", "eng", "ops"}) {
		t.Fatalf("after ada spoke: open %v, not done %v; want all three asked again", m.Open(), left)
	}
	if awaits := m.Awaits("lead"); awaits.Seq != 1 || !awaits.Own {
		t.Errorf("lead is told the meet awaits %+v, want its word on its own outcome, message 1", awaits)
	}
	for _, key := range []string{"ops", "eng"} {
		if m = done(t, m, key); !m.Open() {
			t.Fatalf("the meet closed at %s's word, with lead still to weigh what ada said", key)
		}
	}
	if m = done(t, m, "lead"); m.Open() {
		t.Error("everybody said it is done again and the meet is open")
	}
}

// A PERSON'S REQUEST SENT AGAIN IS THE SAME MESSAGE, in a meet closed since too, since
// whoever retries was not told whether the first one landed. Another is refused once the
// meet is closed or nobody is in it any more, and once it has every message it takes from
// people, whoever sends it. One that names nobody, or somebody in the meet, is no person's.
//
// Mutation: number a repeated request again, look at the close before the request, take one
// nobody is left to read, or let each person send as many, and this goes red.
func TestAPersonsRequestIsOneMessage(t *testing.T) {
	t.Parallel()
	request := uuid.New()
	m, seq, err := joined(t).Steer(iam.ActorOperator, "ada.b", request, opened)
	if err != nil {
		t.Fatalf("Steer: %v", err)
	}
	closed, _, err := m.Close("", meet.CloseIdle, opened)
	if err != nil {
		t.Fatalf("Close: %v", err)
	}
	for name, m := range map[string]meet.Meet{"open": m, "closed since": closed} {
		if _, got, err := m.Steer(iam.ActorOperator, "ada.b", request, opened); !errors.Is(err, meet.ErrNoChange) ||
			got != seq {
			t.Errorf("the same request in the meet, %s = message %d, %v; want ErrNoChange for message %d", name, got,
				err, seq)
		}
	}
	if _, _, err := closed.Steer(iam.ActorOperator, "ada.b", uuid.New(), opened); !errors.Is(err, meet.ErrClosed) {
		t.Errorf("another message to the closed meet = %v, want ErrClosed", err)
	}
	left := m
	for _, key := range []string{"lead", "eng"} {
		if left, _, err = left.Leave(key, meet.ReasonEnded, opened); err != nil {
			t.Fatalf("%s leaves: %v", key, err)
		}
	}
	if _, _, err := left.Steer(iam.ActorOperator, "ada.b", uuid.New(), opened); !left.Open() ||
		!errors.Is(err, meet.ErrClosed) {
		t.Errorf("another message to the open meet everybody left = %v, want ErrClosed", err)
	}
	for i := m.Steered; i < meet.MaxSteers; i++ {
		m = steered(t, m, fmt.Sprintf("person-%d", i%2), opened)
	}
	if _, _, err := m.Steer(iam.ActorHuman, "cleo", uuid.New(), opened); !errors.Is(err, meet.ErrSteersSpent) {
		t.Errorf("message %d from people = %v, want ErrSteersSpent", meet.MaxSteers+1, err)
	}
	for name, c := range map[string]struct {
		kind    iam.ActorKind
		name    string
		request uuid.UUID
	}{
		"an agent":                   {iam.ActorAgent, "qa-dev", uuid.New()},
		"the engine":                 {iam.ActorSystem, "engine", uuid.New()},
		"nobody":                     {iam.ActorHuman, "", uuid.New()},
		"no request":                 {iam.ActorHuman, "ada", uuid.Nil},
		"somebody in the meet":       {iam.ActorHuman, "eng", uuid.New()},
		"somebody who declined it":   {iam.ActorHuman, "qa", uuid.New()},
		"the caller, by their login": {iam.ActorOperator, "lead", uuid.New()},
	} {
		if _, _, err := joined(t).Steer(c.kind, c.name, c.request, opened); err == nil ||
			errors.Is(err, meet.ErrNoChange) {
			t.Errorf("a message from %s = %v, want it refused", name, err)
		}
	}
}

// A MEET NAMES THE PEOPLE WHO SPOKE IN IT LAST, as many as its record has room for:
// whoever spoke longest ago is let go, and is nobody a member can address any more. Each
// is named once, by their last message.
//
// Mutation: let go whoever came first though they spoke since, or keep a person twice, and
// this goes red.
func TestAMeetNamesThePeopleWhoSpokeInItLast(t *testing.T) {
	t.Parallel()
	m := joined(t)
	for _, step := range []struct {
		speaks string
		named  []string
	}{
		{"ana", []string{"ana"}},
		{"bo", []string{"ana", "bo"}},
		{"ana", []string{"bo", "ana"}},
		{"cy", []string{"bo", "ana", "cy"}},
		{"di", []string{"bo", "ana", "cy", "di"}},
		{"ed", []string{"ana", "cy", "di", "ed"}},
	} {
		m = steered(t, m, step.speaks, opened)
		var named []string
		for _, p := range m.People {
			named = append(named, p.Name)
		}
		if p, _ := m.Person(step.speaks); !slices.Equal(named, step.named) || p.Spoke != m.Seq {
			t.Fatalf("after message %d, %s's, the meet names %q and their last as %d; want %q", m.Seq, step.speaks,
				named, p.Spoke, step.named)
		}
	}
	for name, want := range map[string]error{"ana": nil, "bo": meet.ErrNotParticipant} {
		if _, _, err := m.Send("lead", []string{name}, true, "", opened); !errors.Is(err, want) {
			t.Errorf("lead's message to %s = %v, want %v", name, err, want)
		}
	}
}

// A MEMBER MAY ASK A PERSON WHO SPOKE IN THE MEET SOMETHING, by name: it reaches them on
// the meet's page alone, so no member has it unread or owes an answer to it, and they
// have not answered until they speak. A message to everyone asks no person, nor does one
// that asks for nothing.
//
// Mutation: take a message to everyone, or one that asks nothing, as asking them, or go on
// saying they have not answered once they spoke, and this goes red.
func TestAMemberMayAskAPersonSomething(t *testing.T) {
	t.Parallel()
	m := steered(t, joined(t), "ada", opened)
	for name, unasked := range map[string]meet.Meet{"a message to everyone": asks(t, m, opened, "lead"),
		"one that asks nothing": said(t, m, "lead", "ada")} {
		if got := unasked.Unanswered(); got != nil || !unasked.AnswerDue().IsZero() {
			t.Errorf("after %s: %+v has not answered, due %s; want nobody asked", name, got, unasked.AnswerDue())
		}
	}
	at := opened.Add(time.Minute)
	asked := asks(t, m, at, "lead", "ada")
	eng, _ := asked.Participant("eng")
	if got := asked.Unanswered(); len(got) != 1 || got[0].Name != "ada" || got[0].Asked != 2 || eng.Unread != 1 ||
		eng.Owes() || !asked.AnswerDue().Equal(at.Add(meet.AnswerWait)) {
		t.Errorf("after lead asked ada: %+v has not answered, due %s, eng has %d unread and owes one: %v; want ada, "+
			"message 2, by %s, and nothing of eng", got, asked.AnswerDue(), eng.Unread, eng.Owes(),
			at.Add(meet.AnswerWait))
	}
	if got := steered(t, asked, "ada", at).Unanswered(); got != nil {
		t.Errorf("after ada spoke %+v has not answered, want nobody", got)
	}
	both := asks(t, m, at, "lead", "ada", "eng")
	if eng, _ := both.Participant("eng"); eng.Unread != 2 || !eng.Owes() || len(both.Unanswered()) != 1 {
		t.Errorf("after lead asked ada and eng: eng has %d unread and owes one: %v, not answered: %+v; want both asked",
			eng.Unread, eng.Owes(), both.Unanswered())
	}
}

// A WAIT MAY REST ON A PERSON'S ANSWER WHERE NOBODY ELSE COULD SPEAK, AND ONLY UNTIL IT
// IS DUE: they may be gone, so it ends by then, whatever was asked for, and never parks,
// since nothing would carry on a parked run. After that it is refused as any that nobody
// would end. Where a member may still speak a wait is as long as it was asked to be.
//
// Mutation: park it, take the bound as asked, wait for a person nobody asked, or wait past
// the time, and a verdict flips.
func TestAWaitRestsOnAPersonsAnswerOnlyUntilItIsDue(t *testing.T) {
	t.Parallel()
	spoke := steered(t, joined(t), "ada", opened)
	wait := func(m meet.Meet, key string, until, now time.Time) (time.Time, error) {
		next, err := m.Wait(key, "job-"+key, until, now, m.Seq, nil)
		if err != nil {
			return time.Time{}, err
		}
		p, _ := next.Participant(key)
		return p.Waiting.Until, nil
	}
	asked := asks(t, spoke, opened, "lead", "ada")
	if until, err := wait(asked, "lead", time.Time{}, opened); err != nil || !until.IsZero() {
		t.Errorf("lead's wait with eng free to speak = until %s, %v; want it parked, for good", until, err)
	}
	alone := parked(t, asked, "eng")
	due, soon := opened.Add(meet.AnswerWait), opened.Add(time.Minute)
	for name, c := range map[string]struct{ until, now, want time.Time }{
		"to park":              {time.Time{}, soon, due},
		"for a whole call":     {soon.Add(waitCall), soon, due},
		"for less than is due": {soon.Add(time.Minute), soon, soon.Add(time.Minute)},
	} {
		if until, err := wait(alone, "lead", c.until, c.now); err != nil || !until.Equal(c.want) {
			t.Errorf("lead's wait beside a waiting eng, %s = until %s, %v; want until %s", name, until, err, c.want)
		}
	}
	if _, err := wait(alone, "lead", time.Time{}, due); !errors.Is(err, meet.ErrEveryoneWaits) {
		t.Errorf("lead's wait once ada's answer is due = %v, want ErrEveryoneWaits", err)
	}
	if _, err := wait(parked(t, spoke, "eng"), "lead", time.Time{}, soon); !errors.Is(err, meet.ErrEveryoneWaits) {
		t.Errorf("lead's wait for ada, whom nobody asked = %v, want ErrEveryoneWaits", err)
	}

	put := asks(t, outcome(t, spoke, "eng"), opened, "lead", "ada")
	if until, err := wait(put, "lead", time.Time{}, soon); err != nil || !until.Equal(due) {
		t.Errorf("lead's wait with eng done with its outcome = until %s, %v; want until %s", until, err, due)
	}
	if _, err := wait(put, "lead", time.Time{}, due); !errors.Is(err, meet.ErrAwaited) {
		t.Errorf("lead's wait once ada's answer is due, eng done with its outcome = %v, want ErrAwaited", err)
	}
}

// WHAT A PERSON SAID IS TOLD AS THEIRS: the wake and the row name them by kind, the row
// the credential it came through as well, and the wake carries the meet's work as any
// other does. The words are as written on the wake and redacted on the row.
//
// Mutation: leave the kind off either, or redact the wake, and this goes red.
func TestAPersonsMessageNamesThem(t *testing.T) {
	t.Parallel()
	m := steered(t, joined(t), "ada", opened)
	p, _ := m.Person("ada")
	msg, row := m.PersonMessage(p, "use "+token), m.PersonMessageSent(p, "ada.b", "use "+token)
	if msg.MeetID != m.ID || msg.Seq != 1 || msg.From != "ada" || msg.FromKind != iam.ActorHuman || msg.To != nil ||
		msg.AsksAnswer || msg.Text != "use "+token || msg.Conversation != m.Conversation {
		t.Errorf("the wake is %+v, want ada's message 1 to everyone, as written", msg)
	}
	if row.MeetID != m.ID || row.Seq != 1 || row.Sender != "ada" || row.SenderKind != iam.ActorHuman ||
		row.OperatorID != "ada.b" || row.AsksAnswer || row.Content == "use "+token || row.Actor() != "ada" {
		t.Errorf("the row is %+v, want ada's message 1 through ada.b, redacted", row)
	}
}
