package meet

import (
	"errors"
	"slices"
	"time"
)

// ErrEveryoneWaits refuses a wait that would leave every seat still in the
// meet waiting on it: nobody would be left to say the message each waits for, but a
// person who is not in it and may be gone. Say what the others need, or leave the meet.
var ErrEveryoneWaits = errors.New("meet: everyone else in the meet waits already; say what they need, " +
	"or leave the meet")

// ErrAwaited refuses the wait of a participant its meet waits for: everybody else
// still in it is done with the outcome, or waits too, so nobody is left to say
// anything to it. Say whether you are done with the outcome, or what is missing.
var ErrAwaited = errors.New("meet: everyone else in the meet is done with its outcome, or waits; say whether " +
	"you are done with it, or what is missing")

// Wait is m with key's run, handed what was said up to message read, waiting on it in
// job: held up to the instant until, or parked for a zero one. No audit row changes.
//
// ANY message ends a wait, so a meet is stuck only once every seat in it waits: Wait is
// refused unless a message past read is on its way to key, or another seat may still
// speak: one called, or joined with no live wait and a run that can, as speaks reports
// (nil for every run). ONE DONE WITH THE OUTCOME HAS NOTHING LEFT TO SAY. A seat not
// done itself is refused [ErrAwaited], else [ErrEveryoneWaits].
//
// WHERE ONLY A PERSON ASKED FOR AN ANSWER MAY STILL SPEAK, the wait never parks and lasts
// until the answer is due at most ([Meet.AnswerDue]): they may be gone, and nothing would
// carry on the run.
func (m Meet) Wait(key, job string, until, now time.Time, read int, speaks func(Participant) bool) (Meet, error) {
	if job == "" {
		return Meet{}, errors.New("meet: a wait needs the job that waits")
	}
	if !m.Open() {
		return Meet{}, ErrClosed
	}
	i := m.indexOf(key)
	if i < 0 || m.Participants[i].State != StateJoined {
		return Meet{}, ErrNotParticipant
	}
	now = now.UTC()
	p := m.Participants[i]
	if p.Unread <= read {
		p.Unread = 0
	}
	another := slices.ContainsFunc(m.Participants, func(q Participant) bool {
		switch {
		case q.Key() == key:
			return false
		case q.State == StateCalled:
			return true
		case q.State != StateJoined || q.Waits(now) || m.IsDone(q):
			return false
		}
		return speaks == nil || speaks(q)
	})
	switch due := m.AnswerDue(); {
	case another || p.Unread > 0:
	case now.Before(due):
		if until.IsZero() || until.After(due) {
			until = due
		}
	case m.Outcome != nil && !m.IsDone(p):
		return Meet{}, ErrAwaited
	default:
		return Meet{}, ErrEveryoneWaits
	}
	p.Waiting, p.At = &Waiting{Job: job, Until: until.UTC()}, now
	return m.with(i, p), nil
}

// Unwait is m with the wait for job of the participant key names over: the wait call returned, or the
// run parked on it was carried on. A seat not waiting for job is
// [ErrNoChange], so a wait cleared already (by a close, a leave or a later
// wait of the seat's) is left as it stands.
func (m Meet) Unwait(key, job string, at time.Time) (Meet, error) {
	i := m.indexOf(key)
	if i < 0 {
		return Meet{}, ErrNotParticipant
	}
	p := m.Participants[i]
	if p.Waiting == nil || p.Waiting.Job != job {
		return Meet{}, ErrNoChange
	}
	p.Waiting, p.At = nil, at.UTC()
	return m.with(i, p), nil
}

// Owes reports whether p was asked something it has not answered since, by a message
// or by saying it is done.
func (p Participant) Owes() bool { return p.State.in() && p.Asked > max(p.Spoke, p.Done) }

// Seated is how many participants are still in m: called or joined. Below two, a
// meet has nobody left to answer anybody, and the engine closes it.
func (m Meet) Seated() int {
	n := 0
	for _, p := range m.Participants {
		if p.State.in() {
			n++
		}
	}
	return n
}

// Waits reports whether p's wait is live at now: a parked run's has no end, and
// a wait call's ends at its Until, so one that never cleared its own blocks
// nobody. A MESSAGE SAID TO p SINCE IT BEGAN HAS ENDED IT, returned or not: read as
// live until it does, it would have the wait of whoever spoke refused for as long
// as the message takes to arrive.
func (p Participant) Waits(now time.Time) bool {
	return p.Waiting != nil && p.Unread == 0 && (p.Waiting.Until.IsZero() || now.Before(p.Waiting.Until))
}
