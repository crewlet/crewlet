package meet

import (
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
)

// Person is somebody who spoke in a meet from outside it (package doc, "A person
// speaks in it and is never in it").
type Person struct {
	// Kind is [iam.ActorHuman] for one named by their seat's handle, and
	// [iam.ActorOperator] for one who holds no seat, named by their login. Name is
	// that handle or login, which is no participant's key.
	Kind iam.ActorKind
	Name string
	// Spoke is the seq of their last message, At when they sent it and Request the
	// request that did.
	Spoke   int
	At      time.Time
	Request uuid.UUID
	// Asked is the seq of the last message since that asked them for an answer, 0 for
	// none, and AskedAt when it was sent.
	Asked   int
	AskedAt time.Time
}

// Person is who spoke in m under name, and whether the record still names them.
func (m Meet) Person(name string) (Person, bool) {
	i := m.personAt(name)
	if i < 0 {
		return Person{}, false
	}
	return m.People[i], true
}

// personAt is name's index among the people, -1 for none.
func (m Meet) personAt(name string) int {
	return slices.IndexFunc(m.People, func(p Person) bool { return p.Name == name })
}

// Steer numbers a message the person kind and name make sends everyone in m with
// request, answering its seq. It ends the wait of every joined participant
// ([Participant.Unread]) and, while an outcome stands, asks each whether it is still
// done ([Meet.IsDone]). It counts against [MaxSteers] ([ErrSteersSpent] once they are
// sent) and never against the budget, to which it adds one message for each participant
// still in m, so that each can answer it. Their last request sent again is
// [ErrNoChange], with the seq its message has, in a meet closed since too. One nobody is
// in any more is [ErrClosed] as a closed one is: no agent is left to read it.
func (m Meet) Steer(kind iam.ActorKind, name string, request uuid.UUID, at time.Time) (Meet, int, error) {
	i := m.personAt(name)
	switch {
	case kind != iam.ActorHuman && kind != iam.ActorOperator, name == "", request == uuid.Nil:
		return Meet{}, 0, fmt.Errorf("meet: %s %q is no person's message to a meet: name their seat or login, and "+
			"the request that sends it", kind, name)
	case m.indexOf(name) >= 0:
		return Meet{}, 0, fmt.Errorf("meet: %q is in the meet, and speaks there as its participant", name)
	case i >= 0 && m.People[i].Request == request:
		return Meet{}, m.People[i].Spoke, ErrNoChange
	case !m.Open(), m.Seated() == 0:
		return Meet{}, 0, ErrClosed
	case m.Steered >= MaxSteers:
		return Meet{}, 0, ErrSteersSpent
	}
	at = at.UTC()
	m.Seq++
	m.Steered++
	m.Budget += m.Seated()
	m.LastAt = at
	m.Participants = slices.Clone(m.Participants)
	for i, p := range m.Participants {
		if m.Outcome != nil && p.State.in() {
			m.Participants[i].Asked = m.Seq
		}
		if p.State == StateJoined {
			m.Participants[i].Unread = m.Seq
		}
	}
	// WHO SPOKE LAST STANDS LAST, so the one let go for room is who spoke longest ago.
	m.People = slices.DeleteFunc(slices.Clone(m.People), func(p Person) bool { return p.Name == name })
	if len(m.People) >= coord.MaxMeetPeople {
		m.People = slices.Delete(m.People, 0, 1)
	}
	m.People = append(m.People, Person{Kind: kind, Name: name, Spoke: m.Seq, At: at, Request: request})
	return m, m.Seq, nil
}

// asking is m with whoever of its people to names asked for an answer by its latest
// message, sent at at.
func (m Meet) asking(to []string, at time.Time) Meet {
	m.People = slices.Clone(m.People)
	for i, p := range m.People {
		if slices.Contains(to, p.Name) {
			m.People[i].Asked, m.People[i].AskedAt = m.Seq, at
		}
	}
	return m
}

// Unanswered is everyone a message asked for an answer who has not spoken since.
func (m Meet) Unanswered() []Person {
	var asked []Person
	for _, p := range m.People {
		if p.Asked > p.Spoke {
			asked = append(asked, p)
		}
	}
	return asked
}

// Due is until when a wait in the meet may rest on p's answer: [AnswerWait] past the
// last message that asked for it.
func (p Person) Due() time.Time { return p.AskedAt.Add(AnswerWait) }

// AnswerDue is until when a wait in m may rest on a person's answer: when the last of
// those [Meet.Unanswered] is due, the zero time for none.
func (m Meet) AnswerDue() time.Time {
	var due time.Time
	for _, p := range m.Unanswered() {
		if by := p.Due(); by.After(due) {
			due = by
		}
	}
	return due
}

// PersonMessage is the wake of p's last message to everyone in m ([Meet.Message]), and
// PersonMessageSent its row ([MessageSent]), which names operator, the credential p sent
// it through. Both are read off p, so a request sent again sends the same two.
func (m Meet) PersonMessage(p Person, text string) types.MeetMessage {
	msg := m.Message(p.Spoke, p.Name, "", nil, text, false, "")
	msg.FromKind = p.Kind
	return msg
}

// PersonMessageSent is documented on [Meet.PersonMessage].
func (m Meet) PersonMessageSent(p Person, operator, text string) types.MeetMessageSent {
	row := MessageSent(m.ID, p.Spoke, p.Name, nil, text, false, "")
	row.SenderKind, row.OperatorID = p.Kind, operator
	return row
}
