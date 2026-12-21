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

// Wait is m with seat's run waiting on it for job until until, a zero until
// being a run parked on it. A wait changes no audit row, so none is answered.
//
// A meet wait ends at ANY message, so the meet is stuck only once every seat
// in it waits: Wait is [ErrEveryoneWaits] unless another seat may still speak
// in it. One may when it is called (its turn is starting) or joined with no
// live wait and its run able to speak, which speaks reports from what only
// the run's row says (nil for every run). Run inside [Store.Update], the
// record's revision makes it exact within one meet: of the last two seats to
// wait at once, one is refused. A wait whose until has passed is no longer
// live, so a wait call that ended without clearing its own blocks nobody.
func (m Meet) Wait(seat, job string, until, now time.Time, speaks func(Participant) bool) (Meet, error) {
	if job == "" {
		return Meet{}, errors.New("meet: a wait needs the job that waits")
	}
	if !m.Open() {
		return Meet{}, ErrClosed
	}
	i := m.indexOf(seat)
	if i < 0 || m.Participants[i].State != StateJoined {
		return Meet{}, ErrNotParticipant
	}
	now = now.UTC()
	another := slices.ContainsFunc(m.Participants, func(q Participant) bool {
		switch {
		case q.Seat == seat:
			return false
		case q.State == StateCalled:
			return true
		case q.State != StateJoined || q.waits(now):
			return false
		}
		return speaks == nil || speaks(q)
	})
	if !another {
		return Meet{}, ErrEveryoneWaits
	}
	p := m.Participants[i]
	p.Waiting, p.At = &Waiting{Job: job, Until: until.UTC()}, now
	return m.with(i, p), nil
}

// Unwait is m with seat's wait for job over: the wait call returned, or the
// run parked on it was carried on. A seat not waiting for job is
// [ErrNoChange], so a wait cleared already (by a close, a leave or a later
// wait of the seat's) is left as it stands.
func (m Meet) Unwait(seat, job string, at time.Time) (Meet, error) {
	i := m.indexOf(seat)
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

// Owed is every seat still in the meet, seat aside, asked after it last
// spoke: who a wait that heard nothing names as not having answered.
func (m Meet) Owed(seat string) []string {
	var owed []string
	for _, p := range m.Participants {
		if p.Seat != seat && p.State.in() && p.Asked > p.Spoke {
			owed = append(owed, p.Seat)
		}
	}
	return owed
}

// Seated is how many seats are still in m: called or joined. Below two, a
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

// waits reports whether p's wait is live at now: a parked run's has no end,
// and a wait call's ends at its Until.
func (p Participant) waits(now time.Time) bool {
	return p.Waiting != nil && (p.Waiting.Until.IsZero() || now.Before(p.Waiting.Until))
}
