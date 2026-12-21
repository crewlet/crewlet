package meet

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/redact"
)

// Every transition is a pure method: m is never changed in place, and the
// answer shares nothing with it a later change could reach (package doc, "A
// transition returns the record and its row").

// Open is meet id as call c makes it at at, with its row. The caller is its
// first participant, joined in its own run; every seat c names is called,
// each with the claim of the holder that took its slot where one did. A seat
// that joins or declines at the call then takes [Meet.Join] or
// [Meet.Decline] on the value before [Store.Create]. The item, its basis and
// whom the caller works for are the caller's to set on it.
func Open(id uuid.UUID, c Call, participants []Participant, at time.Time) (Meet, types.MeetCalled, error) {
	switch {
	case id == uuid.Nil:
		return Meet{}, types.MeetCalled{}, errors.New("meet: a meet needs an id")
	case c.Caller.Seat == "":
		return Meet{}, types.MeetCalled{}, errors.New("meet: a call needs the seat that makes it")
	case c.Work != (Ref{}) && (!c.Work.Kind.Valid() || c.Work.ID == ""):
		return Meet{}, types.MeetCalled{}, fmt.Errorf("meet: the call's work names no object this build "+
			"links (%q %q): leave it out, or name a kind of internal/named with its id", c.Work.Kind, c.Work.ID)
	case len(participants) == 0:
		return Meet{}, types.MeetCalled{}, errors.New("meet: a call names at least one seat to meet")
	case len(participants) > MaxColleagues:
		return Meet{}, types.MeetCalled{}, fmt.Errorf("meet: a call names at most %d seats beside the caller, "+
			"and this one names %d: call fewer, or write where the work lives", MaxColleagues, len(participants))
	}
	summary, err := title(c.Summary)
	if err != nil {
		return Meet{}, types.MeetCalled{}, err
	}
	at = at.UTC()
	m := Meet{ID: id, Work: c.Work, Summary: summary, Conversation: c.Conversation, Caller: c.Caller,
		Depth: c.Depth, Budget: MessageBudget, OpenedAt: at, LastAt: at}
	if m.Conversation == "" {
		m.Conversation = "meet:" + id.String()
	}
	m.Participants = []Participant{{Seat: c.Caller.Seat, State: StateJoined, How: HowRun,
		LaunchID: c.Caller.LaunchID, TurnID: c.Caller.TurnID, At: at}}
	seats := make([]string, 0, len(participants))
	for _, p := range participants {
		switch {
		case p.Seat == "":
			return Meet{}, types.MeetCalled{}, errors.New("meet: a called seat needs its handle")
		case m.indexOf(p.Seat) >= 0:
			return Meet{}, types.MeetCalled{}, fmt.Errorf("meet: the call names %q twice, or names its caller",
				p.Seat)
		case p.State != StateCalled:
			return Meet{}, types.MeetCalled{}, fmt.Errorf("meet: %q opens %q, not called: join or decline it "+
				"on the opened meet", p.Seat, p.State)
		}
		var claim *Claim
		if p.ClaimedBy != nil {
			claim = &Claim{Node: p.ClaimedBy.Node, Epoch: p.ClaimedBy.Epoch}
		}
		m.Participants = append(m.Participants, Participant{Seat: p.Seat, Needed: p.Needed, State: StateCalled,
			ClaimedBy: claim, At: at})
		seats = append(seats, p.Seat)
	}
	return m, types.MeetCalled{MeetID: id, Caller: c.Caller.Seat, Seats: seats, Work: types.MeetRef(c.Work),
		Summary: summary, Depth: c.Depth, TurnID: c.Caller.TurnID}, nil
}

// title is the caller's summary as the record holds it: redacted, and refused
// past [MaxSummaryRunes] before it is, so the caller learns the bound.
func title(summary string) (string, error) {
	summary = strings.TrimSpace(summary)
	if summary == "" {
		return "", errors.New("meet: a call needs a title saying what the meet is for")
	}
	if n := utf8.RuneCountInString(summary); n > MaxSummaryRunes {
		return "", fmt.Errorf("meet: a title of %d characters, past the %d a meet's title holds: put the "+
			"rest in the first message", n, MaxSummaryRunes)
	}
	redacted := redact.Secrets(summary)
	if utf8.RuneCountInString(redacted) > MaxSummaryRunes {
		redacted = string([]rune(redacted)[:MaxSummaryRunes])
	}
	return redacted, nil
}

// Join puts seat in the meet, in the run launchID and turnID name, with its
// row: a called seat at its launch (a started turn's launch may not be known
// yet, so launchID may be empty), a joined one moving to another run on the
// work, or one that declined or left coming back. A seat already in it in
// that run is [ErrNoChange].
func (m Meet) Join(seat string, how How, launchID, turnID string, at time.Time) (Meet, types.MeetJoined, error) {
	if !how.Valid() {
		return Meet{}, types.MeetJoined{}, fmt.Errorf("meet: no way of joining %q", how)
	}
	if !m.Open() {
		return Meet{}, types.MeetJoined{}, ErrClosed
	}
	i := m.indexOf(seat)
	if i < 0 {
		return Meet{}, types.MeetJoined{}, ErrNotParticipant
	}
	p := m.Participants[i]
	if p.State == StateJoined && p.How == how && p.LaunchID == launchID && p.TurnID == turnID {
		return Meet{}, types.MeetJoined{}, ErrNoChange
	}
	if p.State != StateJoined {
		p.Since, p.Waiting = m.Seq, nil
	}
	p.State, p.How, p.LaunchID, p.TurnID, p.Reason, p.ClaimedBy, p.At = StateJoined, how, launchID, turnID, "",
		nil, at.UTC()
	m = m.with(i, p)
	return m, types.MeetJoined{MeetID: m.ID, Seat: seat, How: string(how), LaunchID: launchID, TurnID: turnID}, nil
}

// Decline records that a called seat could not be in the meet, for any
// reason this build knows, with its row. Only a called seat declines: any
// other is [ErrNoChange].
func (m Meet) Decline(seat string, why Reason, at time.Time) (Meet, types.MeetDeclined, error) {
	if !why.Valid() {
		return Meet{}, types.MeetDeclined{}, fmt.Errorf("meet: no reason %q to decline for", why)
	}
	if !m.Open() {
		return Meet{}, types.MeetDeclined{}, ErrClosed
	}
	i := m.indexOf(seat)
	if i < 0 {
		return Meet{}, types.MeetDeclined{}, ErrNotParticipant
	}
	p := m.Participants[i]
	if p.State != StateCalled {
		return Meet{}, types.MeetDeclined{}, ErrNoChange
	}
	p.State, p.Reason, p.ClaimedBy, p.At = StateDeclined, why, nil, at.UTC()
	m = m.with(i, p)
	return m, types.MeetDeclined{MeetID: m.ID, Seat: seat, Reason: string(why)}, nil
}

// Leave records that seat is no longer in the meet, and why, with its row. A
// seat that declined or left already, or any seat of a closed meet, is
// [ErrNoChange]: a closed meet's seats are past leaving it.
func (m Meet) Leave(seat string, why Reason, at time.Time) (Meet, types.MeetLeft, error) {
	if !why.Valid() {
		return Meet{}, types.MeetLeft{}, fmt.Errorf("meet: no reason %q to leave for", why)
	}
	i := m.indexOf(seat)
	if i < 0 {
		return Meet{}, types.MeetLeft{}, ErrNotParticipant
	}
	p := m.Participants[i]
	if !m.Open() || !p.State.in() {
		return Meet{}, types.MeetLeft{}, ErrNoChange
	}
	p.State, p.Reason, p.ClaimedBy, p.Waiting, p.At = StateLeft, why, nil, nil, at.UTC()
	m = m.with(i, p)
	return m, types.MeetLeft{MeetID: m.ID, Seat: seat, Reason: string(why)}, nil
}

// Send numbers one message, answering the new seq: from a joined seat, or the
// engine's own word where from is empty (only it may be closing). A seat's
// message counts against the budget ([ErrBudgetSpent] once it is spent) and
// marks what it spoke; asksAnswer marks each addressee asked, every other seat
// still in it where to is empty. The caller builds the row with
// [MessageSent], which carries the words.
func (m Meet) Send(from string, to []string, asksAnswer, closing bool, at time.Time) (Meet, int, error) {
	if !m.Open() {
		return Meet{}, 0, ErrClosed
	}
	sender := -1
	if from != "" {
		sender = m.indexOf(from)
		switch {
		case sender < 0 || m.Participants[sender].State != StateJoined:
			return Meet{}, 0, ErrNotParticipant
		case closing:
			return Meet{}, 0, errors.New("meet: only the engine's word closes a meet")
		case m.Used >= m.Budget:
			return Meet{}, 0, ErrBudgetSpent
		}
	}
	for _, seat := range to {
		if seat == from {
			return Meet{}, 0, fmt.Errorf("meet: %q addressed a message to itself", seat)
		}
		if m.indexOf(seat) < 0 {
			return Meet{}, 0, fmt.Errorf("%w: %q", ErrNotParticipant, seat)
		}
	}
	m.Participants = slices.Clone(m.Participants)
	m.Seq++
	if sender >= 0 {
		m.Used++
		m.Participants[sender].Spoke = m.Seq
	}
	if asksAnswer {
		for i, p := range m.Participants {
			addressed := slices.Contains(to, p.Seat) || (len(to) == 0 && p.Seat != from && p.State.in())
			if addressed {
				m.Participants[i].Asked = m.Seq
			}
		}
	}
	m.LastAt = at.UTC()
	return m, m.Seq, nil
}

// MessageSent is the row of message seq, said by from (empty for the engine)
// to to (empty for everyone): its words redacted, as every meet row's are
// before it is published. The caller adds the turn that wrote it.
func MessageSent(id uuid.UUID, seq int, from string, to []string, text string, asksAnswer, closing bool,
) types.MeetMessageSent {
	return types.MeetMessageSent{MeetID: id, Seq: seq, Sender: from, To: slices.Clone(to),
		Content: redact.Secrets(text), AsksAnswer: asksAnswer, Closing: closing}
}

// Close closes the meet, by a seat in it or by the engine where by is empty,
// with its row; the caller adds the outcome, redacted, and the turn. Every wait
// on it ends. A meet closed already is [ErrNoChange].
func (m Meet) Close(by string, why CloseReason, at time.Time) (Meet, types.MeetClosed, error) {
	if !why.Valid() {
		return Meet{}, types.MeetClosed{}, fmt.Errorf("meet: no reason %q to close for", why)
	}
	if !m.Open() {
		return Meet{}, types.MeetClosed{}, ErrNoChange
	}
	if by != "" && m.indexOf(by) < 0 {
		return Meet{}, types.MeetClosed{}, ErrNotParticipant
	}
	at = at.UTC()
	m.Participants = slices.Clone(m.Participants)
	for i := range m.Participants {
		m.Participants[i].Waiting = nil
	}
	m.ClosedAt, m.ClosedBy, m.CloseReason = at, by, why
	return m, types.MeetClosed{MeetID: m.ID, ClosedBy: by, CloseReason: string(why), MessageCount: m.Seq,
		DurationMS: at.Sub(m.OpenedAt).Milliseconds()}, nil
}

// Answer records seat's word on the closed meet's outcome, with its row; the
// caller adds an objection's reason, redacted, and the turn.
func (m Meet) Answer(seat string, v Verdict, at time.Time) (Meet, types.MeetConfirmed, error) {
	if !v.Valid() {
		return Meet{}, types.MeetConfirmed{}, fmt.Errorf("meet: no verdict %q", v)
	}
	if m.Open() {
		return Meet{}, types.MeetConfirmed{}, ErrNotClosed
	}
	if m.indexOf(seat) < 0 {
		return Meet{}, types.MeetConfirmed{}, ErrNotParticipant
	}
	if slices.ContainsFunc(m.Confirmations, func(c Confirmation) bool { return c.Seat == seat }) {
		return Meet{}, types.MeetConfirmed{}, ErrAlreadyConfirmed
	}
	m.Confirmations = append(slices.Clone(m.Confirmations), Confirmation{Seat: seat, Verdict: v, At: at.UTC()})
	return m, types.MeetConfirmed{MeetID: m.ID, Seat: seat, Verdict: string(v)}, nil
}

// with is m with participant i replaced by p, the participants copied first.
func (m Meet) with(i int, p Participant) Meet {
	m.Participants = slices.Clone(m.Participants)
	m.Participants[i] = p
	return m
}
