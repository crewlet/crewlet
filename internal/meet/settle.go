package meet

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/named"
)

// Outcome is an outcome put to a meet: the seq of the message that says it, the
// key of the participant that wrote it, and when. Its words are that message's.
type Outcome struct {
	Seq int
	By  string
	At  time.Time
}

// IsDone reports whether p is done with the outcome standing in m: it said so
// after the outcome was put, and after the last message that asked it anything,
// or has spoken since that one ([Participant.Asked]). So another outcome asks
// everybody again, and what is said to the outcome's writer asks it whether the
// outcome stands: no meet closes on words its writer never weighed.
func (m Meet) IsDone(p Participant) bool {
	return m.Outcome != nil && p.Done >= m.Outcome.Seq && !p.Owes()
}

// NotDone is the key of every participant still in m that is not done with the
// outcome standing in it, a called one still to join among them; nil where none
// stands.
func (m Meet) NotDone() []string {
	var keys []string
	for _, p := range m.Participants {
		if m.Outcome != nil && p.State.in() && !m.IsDone(p) {
			keys = append(keys, p.Key())
		}
	}
	return keys
}

// Awaits is the outcome m waits for the participant key names to say something of:
// the zero value where it is out of m or done, m is closed or none stands.
func (m Meet) Awaits(key string) types.MeetAwaits {
	if p, in := m.Participant(key); !in || !p.State.in() || !m.Open() || m.Outcome == nil || m.IsDone(p) {
		return types.MeetAwaits{}
	}
	return types.MeetAwaits{Seq: m.Outcome.Seq, Own: m.Outcome.By == key}
}

// Settled reports whether everybody still in m is done with the outcome standing
// in it: what closes it.
func (m Meet) Settled() bool {
	return m.Outcome != nil && m.Seated() > 0 && len(m.NotDone()) == 0
}

// SayDone is m with the joined participant key names done with the outcome
// standing in it, with its row. One done already is [ErrNoChange].
func (m Meet) SayDone(key string, at time.Time) (Meet, types.MeetDone, error) {
	i := m.indexOf(key)
	switch {
	case !m.Open():
		return Meet{}, types.MeetDone{}, ErrClosed
	case i < 0 || m.Participants[i].State != StateJoined:
		return Meet{}, types.MeetDone{}, ErrNotParticipant
	case m.Outcome == nil:
		return Meet{}, types.MeetDone{}, ErrNoOutcome
	case m.IsDone(m.Participants[i]):
		return Meet{}, types.MeetDone{}, ErrNoChange
	}
	p := m.Participants[i]
	p.Done, p.At = m.Seq, at.UTC()
	m = m.with(i, p)
	return m, types.MeetDone{MeetID: m.ID, Seat: p.Seat, Run: p.Run, OutcomeSeq: m.Outcome.Seq}, nil
}

// SendSaid is [Meet.Send] with what a participant's message comes to in the same
// write: m closed where it leaves everybody in it done, answering what the last of
// them was asked, or, that not so, where it spends the budget, the closing word owed to
// all but from, whose own call tells it; otherwise the word owed to whom m then waits
// for, where they wait too ([Meet.askAwaited]).
func (m Meet) SendSaid(from string, to []string, asksAnswer bool, kind types.MeetMessageKind, at time.Time,
) (Meet, int, error) {

	next, seq, err := m.Send(from, to, asksAnswer, kind, at)
	switch {
	case err != nil:
		return Meet{}, 0, err
	case next.Settled():
		next, err = next.CloseSaid("", CloseOutcome, from, at)
	case next.Used >= next.Budget:
		next, err = next.CloseSaid("", CloseBudget, from, at)
	default:
		next, err = next.askAwaited(at)
	}
	return next, seq, err
}

// DoneSaid is [Meet.SayDone] with what it comes to in the same write: m closed
// where that leaves everybody in it done, the closing word owed to all but key,
// whose own call tells it; otherwise the word owed to whom m then waits for, where
// they wait too ([Meet.askAwaited]).
func (m Meet) DoneSaid(key string, at time.Time) (Meet, types.MeetDone, error) {
	next, row, err := m.SayDone(key, at)
	if err != nil {
		return Meet{}, types.MeetDone{}, err
	}
	if next.Settled() {
		next, err = next.CloseSaid("", CloseOutcome, key, at)
	} else {
		next, err = next.askAwaited(at)
	}
	return next, row, err
}

// CloseNow is m closed on the outcome standing in it by the joined participant
// key names, done by that, whoever else is not: the record goes on naming them
// ([Meet.NotDone]), and the closing word is owed to all but key. [ErrNoOutcome]
// where none stands, since nobody has been asked whether they are done.
func (m Meet) CloseNow(key string, at time.Time) (Meet, error) {
	next, _, err := m.SayDone(key, at)
	if errors.Is(err, ErrNoChange) {
		next, err = m, nil
	}
	if err != nil {
		return Meet{}, err
	}
	by := key
	if next.Settled() {
		by = "" // NOBODY IS CLOSED OUT: the engine's close, as at anybody's last word.
	}
	return next.CloseSaid(by, CloseOutcome, key, at)
}

// HoldUnread is m left as it stands where the participant key names would put its
// outcome, say it is done or close it over something said to it past message read,
// the last its run has been handed. It is unread no longer, as the held call's
// answer tells of it, so each message holds up one call at most. [ErrNoChange] is a
// participant handed everything, whose call goes on.
func (m Meet) HoldUnread(key string, read int, at time.Time) (Meet, error) {
	i := m.indexOf(key)
	switch {
	case !m.Open():
		return Meet{}, ErrClosed
	case i < 0 || m.Participants[i].State != StateJoined:
		return Meet{}, ErrNotParticipant
	}
	p := m.Participants[i]
	if p.Unread <= read {
		return Meet{}, ErrNoChange
	}
	p.Unread, p.At = 0, at.UTC()
	return m.with(i, p), nil
}

// Poster is the key of the participant that posts m's outcome where the work
// lives: the one that put it, or, where none was put, the caller; where that one is
// no longer in the meet, the first that is, in the record's order.
func (m Meet) Poster() string {
	poster := m.Caller.Seat
	if m.Outcome != nil {
		poster = m.Outcome.By
	}
	if p, _ := m.Participant(poster); p.State == StateJoined {
		return poster
	}
	for _, p := range m.Participants {
		if p.State == StateJoined {
			return p.Key()
		}
	}
	return poster
}

// PostOutcome records that seat posted m's outcome on on, with its row: the seat
// that put it, or that posts it for them ([Meet.Poster]). An open meet has one to
// post once somebody put it ([ErrNoOutcome]). The first place stands, until the
// outcome is posted on the work the meet is about, where it belongs: a post that
// changes neither, or that is another seat's, is [ErrNoChange].
func (m Meet) PostOutcome(seat string, on named.Ref) (Meet, types.MeetOutcomePosted, error) {
	if !on.Valid() {
		return Meet{}, types.MeetOutcomePosted{}, fmt.Errorf("meet: %q %q is no place an outcome is posted on: "+
			"name a kind of internal/named, its id and its words", on.Kind, on.ID)
	}
	posters := []string{types.MeetSeatOf(m.Poster())}
	switch {
	case m.Outcome != nil:
		posters = append(posters, types.MeetSeatOf(m.Outcome.By))
	case m.Open():
		return Meet{}, types.MeetOutcomePosted{}, ErrNoOutcome
	}
	place := Ref{Kind: on.Kind, ID: on.ID}
	if !slices.Contains(posters, seat) ||
		(m.OutcomePosted != nil && (place != m.Work || place == *m.OutcomePosted)) {
		return Meet{}, types.MeetOutcomePosted{}, ErrNoChange
	}
	m.OutcomePosted = &place
	return m, types.MeetOutcomePosted{MeetID: m.ID, Seat: seat, On: on}, nil
}
