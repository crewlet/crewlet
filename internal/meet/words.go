package meet

import (
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// WordKind is what a word of the engine's says. Its text is read off the
// record, which holds none.
type WordKind string

// The words the record owes.
const (
	// WordLeft: a participant left, and why.
	WordLeft WordKind = "left"
	// WordDeclined: a called participant cannot join, and why.
	WordDeclined WordKind = "declined"
	// WordFreshSession: a participant's run goes on in a fresh session.
	WordFreshSession WordKind = "fresh_session"
	// WordClosing: the meet closed, its last word.
	WordClosing WordKind = "closing"
)

// Word is a word of the engine's numbered in the meet and still owed to
// somebody (package doc, "A word is owed until it is sent").
type Word struct {
	Seq  int
	Kind WordKind
	// About is the key of the participant it is about and Reason why it left or
	// declined, both empty for the closing word.
	About  string
	Reason Reason
	// To is the key of every participant still to be told.
	To []string
	// Recorded is whether its audit rows are published.
	Recorded bool
	// At is the instant of the change it tells of.
	At time.Time
}

// LeaveSaid is m with the participant key names left ([Meet.Leave]) and the
// word that says so owed to the rest. Fewer than two left in it closes the meet
// in the same write, everyone_left, and its one word is the closing word.
func (m Meet) LeaveSaid(key string, why Reason, at time.Time) (Meet, error) {
	next, _, err := m.Leave(key, why, at)
	if err != nil {
		return Meet{}, err
	}
	return next.outSaid(WordLeft, key, why, at)
}

// DeclineSaid is [Meet.LeaveSaid] for a called participant that cannot join
// ([Meet.Decline]).
func (m Meet) DeclineSaid(key string, why Reason, at time.Time) (Meet, error) {
	next, _, err := m.Decline(key, why, at)
	if err != nil {
		return Meet{}, err
	}
	return next.outSaid(WordDeclined, key, why, at)
}

// outSaid is m, which key is just out of for why, with the word kind owed, or closed.
func (m Meet) outSaid(kind WordKind, key string, why Reason, at time.Time) (Meet, error) {
	if m.Seated() < 2 {
		return m.CloseSaid("", CloseEveryoneLeft, at)
	}
	return m.say(Word{Kind: kind, About: key, Reason: why}, at)
}

// Out is the participant w says is out of the meet, as w has it: the one a left or
// declined word is about, which may have moved since, or the one whose going closed
// the meet ([Meet.LastOut]). false for a word about nobody going.
func (m Meet) Out(w Word) (Participant, bool) {
	if w.Kind == WordClosing {
		return m.LastOut()
	}
	p, in := m.Participant(w.About)
	switch w.Kind {
	case WordLeft:
		p.State = StateLeft
	case WordDeclined:
		p.State = StateDeclined
	default:
		return Participant{}, false
	}
	p.Reason = w.Reason
	return p, in
}

// LastOut is the participant whose going closed m, everyone_left: THE ONE OUT AT
// THE CLOSE'S OWN INSTANT, the two being one write.
func (m Meet) LastOut() (Participant, bool) {
	if m.CloseReason == CloseEveryoneLeft {
		for _, p := range m.Participants {
			if !p.State.in() && p.At.Equal(m.ClosedAt) {
				return p, true
			}
		}
	}
	return Participant{}, false
}

// FreshSessionSaid is m with the word owed that the run of the joined participant
// key names goes on in a fresh session.
func (m Meet) FreshSessionSaid(key string, at time.Time) (Meet, error) {
	if p, in := m.Participant(key); !in || p.State != StateJoined {
		return Meet{}, ErrNotParticipant
	}
	return m.say(Word{Kind: WordFreshSession, About: key}, at)
}

// CloseSaid is m closed ([Meet.Close]) with the closing word, its last, owed to
// everybody joined but by.
func (m Meet) CloseSaid(by string, why CloseReason, at time.Time) (Meet, error) {
	next, err := m.say(Word{Kind: WordClosing}, at)
	if err != nil {
		return Meet{}, err
	}
	last := &next.Unsent[len(next.Unsent)-1]
	last.To = slices.DeleteFunc(last.To, func(key string) bool { return key == by })
	next, _, err = next.Close(by, why, at)
	return next, err
}

// say is m with w numbered, owed to everybody joined.
func (m Meet) say(w Word, at time.Time) (Meet, error) {
	next, seq, err := m.Send("", nil, false, w.Kind == WordClosing, at)
	if err != nil {
		return Meet{}, err
	}
	w.Seq, w.At = seq, at.UTC()
	for _, p := range next.Participants {
		if p.State == StateJoined {
			w.To = append(w.To, p.Key())
		}
	}
	next.Unsent = slices.Clone(next.Unsent)
	if len(next.Unsent) >= coord.MaxMeetUnsent {
		drop := leastOwed(next.Unsent)
		next.Unsent = slices.Delete(next.Unsent, drop, drop+1)
	}
	next.Unsent = append(next.Unsent, w)
	return next, nil
}

// leastOwed is the place in unsent, a full list of an open meet, of the word let go
// for room: the oldest that a run goes on in a fresh session, which read_meet says
// too, else the oldest that a participant is out where a newer one says so again (it
// came back and went, [Meet.Join]). NOBODY'S ONLY WORD THAT THEY ARE OUT IS LET GO: a
// full list holds more words than a meet has participants ([coord.MaxMeetUnsent]), so
// one of the two is there. The oldest of all goes only among a later build's words.
func leastOwed(unsent []Word) int {
	if i := slices.IndexFunc(unsent, func(w Word) bool { return w.Kind == WordFreshSession }); i >= 0 {
		return i
	}
	for i, w := range unsent {
		if w.out() && slices.ContainsFunc(unsent[i+1:], func(o Word) bool { return o.out() && o.About == w.About }) {
			return i
		}
	}
	return 0
}

// out reports whether w says a participant is out of the meet.
func (w Word) out() bool { return w.Kind == WordLeft || w.Kind == WordDeclined }

// Sent is what became of one word: whom it was sent to, and whether its audit rows
// are published.
type Sent struct {
	Seq      int
	To       []string
	Recorded bool
}

// Told is m with what sent says off the words it names BY THEIR NUMBER, so a node
// that sent an older word never clears a newer one; a word told to everybody and
// recorded is owed no more. [ErrNoChange] where that changes nothing.
func (m Meet) Told(sent []Sent) (Meet, error) {
	unsent, changed := make([]Word, 0, len(m.Unsent)), false
	for _, w := range m.Unsent {
		for _, s := range sent {
			if s.Seq != w.Seq {
				continue
			}
			rest := slices.DeleteFunc(slices.Clone(w.To), func(key string) bool { return slices.Contains(s.To, key) })
			changed = changed || len(rest) != len(w.To) || (s.Recorded && !w.Recorded)
			w.To, w.Recorded = rest, w.Recorded || s.Recorded
		}
		if len(w.To) > 0 || !w.Recorded {
			unsent = append(unsent, w)
		}
	}
	if !changed {
		return Meet{}, ErrNoChange
	}
	m.Unsent = unsent
	return m, nil
}

// wordRecord is w as the fleet stores it: each participant by its place in m.
func (m Meet) wordRecord(w Word) (coord.MeetWord, error) {
	rec := coord.MeetWord{Seq: w.Seq, Kind: string(w.Kind), Reason: string(w.Reason), Recorded: w.Recorded, At: w.At}
	if w.About != "" {
		if rec.About = m.indexOf(w.About); rec.About < 0 {
			return coord.MeetWord{}, fmt.Errorf("meet: word %d is about %q: %w", w.Seq, w.About, ErrNotParticipant)
		}
	}
	for _, key := range w.To {
		i := m.indexOf(key)
		if i < 0 {
			return coord.MeetWord{}, fmt.Errorf("meet: word %d is for %q: %w", w.Seq, key, ErrNotParticipant)
		}
		rec.To |= 1 << i
	}
	return rec, nil
}

// wordOf is rec with each place read as the key of m's participant there.
func (m Meet) wordOf(rec coord.MeetWord) Word {
	w := Word{Seq: rec.Seq, Kind: WordKind(rec.Kind), Reason: Reason(rec.Reason), Recorded: rec.Recorded, At: rec.At}
	for i, p := range m.Participants {
		if i == rec.About && w.Kind != WordClosing {
			w.About = p.Key()
		}
		if rec.To&(1<<i) != 0 {
			w.To = append(w.To, p.Key())
		}
	}
	return w
}
