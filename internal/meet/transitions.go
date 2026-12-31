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
// each with the claim of the holder that took its slot where one did and the
// session it is met in, and so is every run of the caller's own seat it names
// ([Participant.Run]), which no holder claims and which is met in itself. A
// participant that joins or declines at the call then takes [Meet.Join] or
// [Meet.Decline] on the value before [Store.Create]. The item, its basis and
// whom the caller works for are the caller's to set.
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
		return Meet{}, types.MeetCalled{}, errors.New("meet: a call names at least one seat or run to meet")
	case len(participants) > MaxColleagues:
		return Meet{}, types.MeetCalled{}, fmt.Errorf("meet: a call names at most %d seats and runs beside the "+
			"caller, and this one names %d: call fewer, or write where the work lives", MaxColleagues,
			len(participants))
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
	var seats, runs []string
	for _, p := range participants {
		if err := m.callable(p); err != nil {
			return Meet{}, types.MeetCalled{}, err
		}
		var claim *Claim
		if p.ClaimedBy != nil && p.Run == "" {
			claim = &Claim{Node: p.ClaimedBy.Node, Epoch: p.ClaimedBy.Epoch}
		}
		m.Participants = append(m.Participants, Participant{Seat: p.Seat, Run: p.Run, Needed: p.Needed,
			State: StateCalled, Session: p.Session, ClaimedBy: claim, At: at})
		if p.Run != "" {
			runs = append(runs, p.Run)
		} else {
			seats = append(seats, p.Seat)
		}
	}
	return m, types.MeetCalled{MeetID: id, Caller: c.Caller.Seat, Seats: seats, Runs: runs,
		Work: types.MeetRef(c.Work), Summary: summary, Depth: c.Depth, TurnID: c.Caller.TurnID}, nil
}

// callable refuses p as a participant [Open] adds to m: one with no seat,
// named twice or naming the caller, not called, or a run that is not another
// run of the caller's own seat ([Participant.Run]) or names a session.
func (m Meet) callable(p Participant) error {
	switch {
	case p.Seat == "":
		return errors.New("meet: a called seat needs its handle")
	case m.indexOf(p.Key()) >= 0:
		return fmt.Errorf("meet: the call names %q twice, or names its caller", p.Key())
	case p.State != StateCalled:
		return fmt.Errorf("meet: %q opens %q, not called: join or decline it on the opened meet", p.Key(), p.State)
	case p.Run == "":
		return nil
	case p.Seat != m.Caller.Seat:
		return fmt.Errorf("meet: run %s is %s's, and a call names only its own seat's runs: call %s instead",
			p.Run, p.Seat, p.Seat)
	case p.Run == m.Caller.TurnID:
		return fmt.Errorf("meet: run %s is the caller's own, already in the meet it calls", p.Run)
	case p.Session != "":
		return fmt.Errorf("meet: run %s is met in itself, never in the session of turn %s", p.Run, p.Session)
	}
	return nil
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

// Join puts the participant key names in the meet, in the run launchID and
// turnID name, with its row: a called seat at its launch (a started turn's
// launch may not be known yet, so launchID may be empty), a joined one moving
// to another run on the work, or one that declined or left coming back, which is
// done with nothing until it says so again. A run participant joins only in its own
// run, never started. A participant already in it in that run is [ErrNoChange].
func (m Meet) Join(key string, how How, launchID, turnID string, at time.Time) (Meet, types.MeetJoined, error) {
	if !how.Valid() {
		return Meet{}, types.MeetJoined{}, fmt.Errorf("meet: no way of joining %q", how)
	}
	if !m.Open() {
		return Meet{}, types.MeetJoined{}, ErrClosed
	}
	i := m.indexOf(key)
	if i < 0 {
		return Meet{}, types.MeetJoined{}, ErrNotParticipant
	}
	p := m.Participants[i]
	if p.Run != "" && (how != HowRun || turnID != p.Run) {
		return Meet{}, types.MeetJoined{}, fmt.Errorf("meet: %q joins in its own run %s alone, never %s in %q",
			key, p.Run, how, turnID)
	}
	if p.State == StateJoined && p.How == how && p.LaunchID == launchID && p.TurnID == turnID {
		return Meet{}, types.MeetJoined{}, ErrNoChange
	}
	if p.State != StateJoined {
		p.Since, p.Done, p.Unread, p.Waiting = m.Seq, 0, 0, nil
	}
	p.State, p.How, p.LaunchID, p.TurnID, p.Reason, p.ClaimedBy, p.At = StateJoined, how, launchID, turnID, "",
		nil, at.UTC()
	m = m.with(i, p)
	return m, types.MeetJoined{MeetID: m.ID, Seat: p.Seat, Run: p.Run, How: string(how), LaunchID: launchID,
		TurnID: turnID}, nil
}

// Decline records that the called participant key names could not be in the
// meet, for any reason this build knows, with its row. Only a called one
// declines: any other is [ErrNoChange].
func (m Meet) Decline(key string, why Reason, at time.Time) (Meet, types.MeetDeclined, error) {
	if !why.Valid() {
		return Meet{}, types.MeetDeclined{}, fmt.Errorf("meet: no reason %q to decline for", why)
	}
	if !m.Open() {
		return Meet{}, types.MeetDeclined{}, ErrClosed
	}
	i := m.indexOf(key)
	if i < 0 {
		return Meet{}, types.MeetDeclined{}, ErrNotParticipant
	}
	p := m.Participants[i]
	if p.State != StateCalled {
		return Meet{}, types.MeetDeclined{}, ErrNoChange
	}
	p.State, p.Reason, p.ClaimedBy, p.At = StateDeclined, why, nil, at.UTC()
	m = m.with(i, p)
	return m, types.MeetDeclined{MeetID: m.ID, Seat: p.Seat, Run: p.Run, Reason: string(why)}, nil
}

// Leave records that the participant key names is no longer in the meet, and
// why, with its row. One that declined or left already, or any of a closed
// meet, is [ErrNoChange]: a closed meet's participants are past leaving it.
func (m Meet) Leave(key string, why Reason, at time.Time) (Meet, types.MeetLeft, error) {
	if !why.Valid() {
		return Meet{}, types.MeetLeft{}, fmt.Errorf("meet: no reason %q to leave for", why)
	}
	i := m.indexOf(key)
	if i < 0 {
		return Meet{}, types.MeetLeft{}, ErrNotParticipant
	}
	p := m.Participants[i]
	if !m.Open() || !p.State.in() {
		return Meet{}, types.MeetLeft{}, ErrNoChange
	}
	p.State, p.Reason, p.ClaimedBy, p.Waiting, p.At = StateLeft, why, nil, nil, at.UTC()
	m = m.with(i, p)
	return m, types.MeetLeft{MeetID: m.ID, Seat: p.Seat, Run: p.Run, Reason: string(why)}, nil
}

// Send numbers one message of kind, answering the new seq: from a joined
// participant, by its key, or the engine's own word where from is empty. A person's
// is [Meet.Steer]'s. A participant's message marks what it spoke and counts against the
// budget ([ErrBudgetSpent] once it is spent), but for the meet's first outcome, so that
// one can always be put. Its addressees are to's keys, every other participant
// still in it where to is empty: it is sent to each joined one, whose wait it ends
// ([Participant.Unread]), and marks each it asks: all of them where asksAnswer or an
// outcome does, and the standing outcome's writer whatever it says ([Meet.IsDone]).
// to may name a person who has spoken in it too ([Person.Name]), whom asksAnswer asks.
// The caller builds the row with [MessageSent].
func (m Meet) Send(from string, to []string, asksAnswer bool, kind types.MeetMessageKind, at time.Time,
) (Meet, int, error) {

	if !m.Open() {
		return Meet{}, 0, ErrClosed
	}
	sender := -1
	if from != "" {
		if sender = m.indexOf(from); sender < 0 || m.Participants[sender].State != StateJoined {
			return Meet{}, 0, ErrNotParticipant
		}
	}
	if err := m.takes(from, to, kind); err != nil {
		return Meet{}, 0, err
	}
	puts := kind == types.MeetKindOutcome
	counts := sender >= 0 && (!puts || m.Outcome != nil)
	if counts && m.Used >= m.Budget {
		return Meet{}, 0, ErrBudgetSpent
	}
	for _, key := range to {
		if key == from {
			return Meet{}, 0, fmt.Errorf("meet: %q addressed a message to itself", key)
		}
		if m.indexOf(key) < 0 && m.personAt(key) < 0 {
			return Meet{}, 0, fmt.Errorf("%w: %q", ErrNotParticipant, key)
		}
	}
	at = at.UTC()
	m.Participants = slices.Clone(m.Participants)
	m.Seq++
	if counts {
		m.Used++
	}
	if sender >= 0 {
		m.Participants[sender].Spoke = m.Seq
	}
	for i, p := range m.Participants {
		if !slices.Contains(to, p.Key()) && (len(to) > 0 || p.Key() == from || !p.State.in()) {
			continue
		}
		if asksAnswer || puts || sender >= 0 && m.Outcome != nil && m.Outcome.By == p.Key() {
			m.Participants[i].Asked = m.Seq
		}
		if p.State == StateJoined {
			m.Participants[i].Unread = m.Seq
		}
	}
	if asksAnswer {
		m = m.asking(to, at)
	}
	switch kind {
	case types.MeetKindOutcome:
		m.Outcome, m.Participants[sender].Done = &Outcome{Seq: m.Seq, By: from, At: at}, m.Seq
	case types.MeetKindMissing:
		m.Participants[sender].Done = 0
	}
	m.LastAt = at
	return m, m.Seq, nil
}

// takes refuses a message of kind, from from (empty for the engine) to to, that m
// has no place for: a close is the engine's alone, an outcome and what is missing in
// one a participant's, to everybody; and an outcome is put while another stands by
// its own writer alone, unless that one is out of the meet.
func (m Meet) takes(from string, to []string, kind types.MeetMessageKind) error {
	switch {
	case !kind.Valid():
		return fmt.Errorf("meet: no kind of message %q", kind)
	case kind == types.MeetKindClosing && from != "":
		return errors.New("meet: only the engine's word closes a meet")
	case kind != types.MeetKindOutcome && kind != types.MeetKindMissing:
		return nil
	case from == "" || len(to) > 0:
		return errors.New("meet: an outcome, or what is missing in one, is a participant's to say to everyone in " +
			"the meet")
	case m.Outcome == nil && kind == types.MeetKindMissing:
		return ErrNoOutcome
	case m.Outcome == nil || kind == types.MeetKindMissing || m.Outcome.By == from:
		return nil
	}
	if p, _ := m.Participant(m.Outcome.By); p.State.in() {
		return ErrOutcomeStands
	}
	return nil
}

// MessageSent is the row of message seq, said by from (a key, empty for the
// engine) to to (keys, empty for everyone): its words redacted, as every meet row's are
// before it is published. The caller adds the turn that wrote it.
func MessageSent(id uuid.UUID, seq int, from string, to []string, text string, asksAnswer bool,
	kind types.MeetMessageKind) types.MeetMessageSent {

	return types.MeetMessageSent{MeetID: id, Seq: seq, Sender: from, To: slices.Clone(to),
		Content: redact.Secrets(text), AsksAnswer: asksAnswer, Kind: kind}
}

// Close closes the meet, by the participant whose key is by or by the engine
// where by is empty, with its row; the caller adds the turn. Every wait on it
// ends. A meet closed already is [ErrNoChange].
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
	return m, m.ClosedRow(), nil
}

// ClosedRow is the row of the closed meet's close, off its record.
func (m Meet) ClosedRow() types.MeetClosed {
	row := types.MeetClosed{MeetID: m.ID, ClosedBy: m.ClosedBy, CloseReason: string(m.CloseReason),
		Without: m.NotDone(), MessageCount: m.Seq, DurationMS: m.ClosedAt.Sub(m.OpenedAt).Milliseconds()}
	if m.Outcome != nil {
		row.OutcomeSeq = m.Outcome.Seq
	}
	return row
}

// with is m with participant i replaced by p, the participants copied first.
func (m Meet) with(i int, p Participant) Meet {
	m.Participants = slices.Clone(m.Participants)
	m.Participants[i] = p
	return m
}
