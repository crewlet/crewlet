package meet

import (
	"errors"
	"slices"
	"time"
)

// ErrEveryoneWaits refuses a wait that would leave every seat still in the
// meet waiting on it: nobody would be left to say the message each waits for.
// Say what the others need, or leave the meet.
var ErrEveryoneWaits = errors.New("meet: everyone else in the meet waits already; say what they need, " +
	"or leave the meet")

// Wait is m with the run of the participant key names, handed what was said to it
// up to message read, waiting on m for job until until, a zero until being a run
// parked on it. A wait changes no audit row, so none is answered.
//
// A meet wait ends at ANY message, so the meet is stuck only once every seat
// in it waits with nothing on its way to it: Wait is [ErrEveryoneWaits] unless a
// message past read was said to it, which ends this wait, or another seat may
// still speak. One may when it is called (its turn is starting) or joined with no
// live wait and its run able to speak, which speaks reports from what only
// the run's row says (nil for every run). Run inside [Store.Update], the
// record's revision makes it exact within one meet: of the last two seats to
// wait at once, one is refused.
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
		case q.State != StateJoined || q.waits(now):
			return false
		}
		return speaks == nil || speaks(q)
	})
	if !another && p.Unread == 0 {
		return Meet{}, ErrEveryoneWaits
	}
	p.Waiting, p.At = &Waiting{Job: job, Until: until.UTC()}, now
	return m.with(i, p), nil
}

// HoldClose is m left open where the participant key names closes it over
// something said to it past message read, the last its run has been handed: its
// outcome was written without it. It is unread no longer, as the close's answer
// tells of it, so each message holds up one close at most. [ErrNoChange] is a
// participant handed everything, whose close may go on.
func (m Meet) HoldClose(key string, read int, at time.Time) (Meet, error) {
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

// Owed is the key of every participant still in the meet, key aside, asked
// after it last spoke: who a wait that heard nothing names as not answering.
func (m Meet) Owed(key string) []string {
	var owed []string
	for _, p := range m.Participants {
		if p.Key() != key && p.State.in() && p.Asked > p.Spoke {
			owed = append(owed, p.Key())
		}
	}
	return owed
}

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

// waits reports whether p's wait is live at now: a parked run's has no end, and
// a wait call's ends at its Until, so one that never cleared its own blocks
// nobody. A MESSAGE SAID TO p SINCE IT BEGAN HAS ENDED IT, returned or not: read as
// live until it does, it would have the wait of whoever spoke refused for as long
// as the message takes to arrive.
func (p Participant) waits(now time.Time) bool {
	return p.Waiting != nil && p.Unread == 0 && (p.Waiting.Until.IsZero() || now.Before(p.Waiting.Until))
}
