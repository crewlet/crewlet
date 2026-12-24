package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// meetWaited is what a wait in a meet answered ([Engine.waitInMeet]): the
// meet's messages it heard, in order, how it ended, and every seat in the
// meet asked since it last spoke ([meet.Meet.Owed]).
type meetWaited struct {
	Heard []types.MeetMessage
	Ended meetHold
	Owed  []string
}

// meetHoldParked is a wait that parked its run on the meet: its job ends,
// and the meet's next message carries the run on in its own session.
const meetHoldParked meetHold = "parked"

// errMeetLeft refuses a wait of a seat out of the meet: it declined or left,
// so nothing more is said to it there.
var errMeetLeft = errors.New("engine: this seat is out of the meet, so nothing more is said to it there")

// meetWaitMargin is how long past its bound a wait call's place on the meet
// stays live ([meet.Waiting.Until]): long enough for the call to clear it
// itself, so the expiry answers only for a node gone mid-call.
const meetWaitMargin = time.Minute

// waitInMeet is the wait tool's engine side: job of turn's run waits in meet id
// for its next messages, held for at most bound, or parked on it (park). The
// run's seat must be joined in the open meet through this run. Its refusals are
// errors to tell apart with errors.Is: [meet.ErrNoMeet], [meet.ErrNotParticipant],
// [errMeetLeft], [meet.ErrEveryoneWaits] and [errHoldCut] (the job moved on). A
// wait in a closed meet is none: it hears the closing word at once, and any wait
// that hears it takes the meet off the run's row.
func (e *Engine) waitInMeet(ctx context.Context, turn, job string, id uuid.UUID, park bool,
	bound time.Duration) (meetWaited, error) {

	run, found, err := e.runSteers.store.Get(ctx, turn)
	switch {
	case err != nil:
		return meetWaited{}, fmt.Errorf("engine: reading run %s for its wait in meet %s: %w", turn, id, err)
	case !found || run.Ending != nil || run.LaunchID != job:
		return meetWaited{}, errHoldCut
	}
	m, err := e.meets.Get(ctx, id)
	if err != nil {
		return meetWaited{}, err
	}
	key := meetSpeaker(m, run)
	p, in := m.Participant(key)
	switch {
	case !in:
		return meetWaited{}, meet.ErrNotParticipant
	case p.State == meet.StateDeclined || p.State == meet.StateLeft:
		return meetWaited{}, errMeetLeft
	case !m.Open():
		return e.waitedClosed(ctx, run, m, key), nil
	case p.State != meet.StateJoined || !runInMeet(run, m, key):
		return meetWaited{}, meet.ErrNotParticipant
	}
	switch m, err = e.placeMeetWait(ctx, m, key, job, park, bound); {
	case errors.Is(err, meet.ErrClosed):
		return e.waitedClosed(ctx, run, m, key), nil
	case err != nil:
		return meetWaited{}, err
	}
	if park {
		return e.parkInMeet(ctx, run, m, key)
	}
	return e.holdMeetWait(ctx, run, id, key, bound)
}

// waitedClosed is what a wait of run in m, which is over, answers: that it heard
// the closing word, as the participant key names ([Engine.toldClosed]).
func (e *Engine) waitedClosed(ctx context.Context, run sandbox.PendingRun, m meet.Meet, key string) meetWaited {
	return meetWaited{Heard: []types.MeetMessage{e.toldClosed(ctx, run, m, key)}, Ended: meetHeard}
}

// meetSpeaker is the key run speaks, waits and leaves in m as: the run
// participant its turn is, else its seat's own place, which a later message
// may have moved to another of the seat's runs (rule 4), so the seat's earlier
// run is still its seat's.
func meetSpeaker(m meet.Meet, run sandbox.PendingRun) string {
	if key := meetRunKey(run); slices.ContainsFunc(m.Participants, func(p meet.Participant) bool {
		return p.Key() == key
	}) {
		return key
	}
	return run.AgentHandle
}

// placeMeetWait records the wait for job of key's participant on m's record:
// until bound and its margin, or for good where park. Whether another may
// still speak is read off each joined participant's run row first
// ([Engine.runSpeaks]); the record's write decides the rest ([meet.Meet.Wait]).
// It answers the record as its write left it, or, refused, as it found it.
func (e *Engine) placeMeetWait(ctx context.Context, m meet.Meet, key, job string, park bool,
	bound time.Duration) (meet.Meet, error) {

	speaks := map[string]bool{}
	for _, q := range m.Participants {
		if q.Key() != key && q.State == meet.StateJoined {
			speaks[q.Key()] = e.runSpeaks(ctx, q)
		}
	}
	now := e.runSteers.now().UTC()
	var until time.Time
	if !park {
		until = now.Add(bound + meetWaitMargin)
	}
	found := m
	placed, err := e.meets.Update(ctx, m.ID, func(cur meet.Meet) (meet.Meet, error) {
		found = cur
		return cur.Wait(key, job, until, now, func(q meet.Participant) bool {
			said, read := speaks[q.Key()]
			return !read || said
		})
	})
	if err != nil {
		return found, err
	}
	return placed, nil
}

// parkInMeet parks run's job on meet m as an ask put to nobody
// ([sandbox.MeetWaitQuestion]): the job ends, and the meet's next message, or
// other mail for it, carries the run on ([Engine.heardInMeet]). A park the
// row refuses takes the wait off the record again.
func (e *Engine) parkInMeet(ctx context.Context, run sandbox.PendingRun, m meet.Meet, key string) (
	meetWaited, error) {

	outcome, err := e.runSteers.store.RecordAsk(ctx, run.TurnID, run.LaunchID,
		sandbox.Ask{Question: sandbox.MeetWaitQuestion, Meet: &sandbox.MeetWait{Meet: m.ID}})
	switch {
	case err != nil:
		e.unwaitMeet(ctx, m.ID, key, run.LaunchID)
		return meetWaited{}, fmt.Errorf("engine: parking run %s in meet %s: %w", run.TurnID, m.ID, err)
	case outcome != sandbox.AskRecorded:
		// ASKED ALREADY IN THIS LAUNCH, or no longer working in it: either
		// way this job parks on nothing new.
		e.unwaitMeet(ctx, m.ID, key, run.LaunchID)
		return meetWaited{}, errHoldCut
	}
	e.handBackWords(ctx, run.AgentHandle, run.TurnID)
	return meetWaited{Ended: meetHoldParked, Owed: m.Owed(key)}, nil
}

// holdMeetWait holds run's job, waiting as key's participant, in meet id for
// at most bound ([Engine.holdInMeet]), over a watch of the meet's record, then
// takes its wait off the record and answers what it heard, with who still
// owes an answer as the record stands while the meet is open.
func (e *Engine) holdMeetWait(ctx context.Context, run sandbox.PendingRun, id uuid.UUID, key string,
	bound time.Duration) (meetWaited, error) {

	seat := run.AgentHandle
	defer e.unwaitMeet(ctx, id, key, run.LaunchID)
	watch, stop := context.WithCancel(ctx)
	defer stop()
	states, err := e.meets.Watch(watch, id)
	if err != nil {
		// THE NOTES AND THE BOUND STILL END THE HOLD, and the closing word
		// still reaches it: the record's watch only tells it sooner.
		log.DebugContext(ctx, "meet_wait_unwatched", "seat", seat, "meet", id.String(), "error", err.Error())
		states = nil
	}
	heard, ended, err := e.holdInMeet(ctx, seat, key, run.TurnID, run.LaunchID, id, bound, states)
	if err != nil {
		return meetWaited{}, err
	}
	if ended == meetHoldLeft {
		return meetWaited{}, errMeetLeft
	}
	out := meetWaited{Ended: ended}
	closing := false
	for _, h := range heard {
		out.Heard = append(out.Heard, h.msg)
		closing = closing || h.msg.Closing
	}
	if closing {
		// NOBODY OWES AN ANSWER in a meet that is over.
		e.dropMeet(ctx, run, id)
		return out, nil
	}
	if m, err := e.meets.Get(ctx, id); err == nil {
		out.Owed = m.Owed(key)
	}
	return out, nil
}

// unwaitMeet takes the wait for job of key's participant off meet id's
// record, whatever ended it, the call's context included. A wait gone already is left as it stands;
// one this node could not clear lapses at its Until, or with the seat's leave.
func (e *Engine) unwaitMeet(ctx context.Context, id uuid.UUID, key, job string) {
	at := e.runSteers.now().UTC()
	_, err := e.meets.Update(context.WithoutCancel(ctx), id, func(m meet.Meet) (meet.Meet, error) {
		return m.Unwait(key, job, at)
	})
	if err != nil && !errors.Is(err, meet.ErrNoChange) && !errors.Is(err, meet.ErrNoMeet) {
		log.WarnContext(ctx, "meet_wait_uncleared", "seat", key, "meet", id.String(), "job", job,
			"error", err.Error())
	}
}

// unwaitRunInMeet is [Engine.unwaitMeet] for run's wait for job, as the
// participant it speaks as in the meet as the record stands ([meetSpeaker]).
func (e *Engine) unwaitRunInMeet(ctx context.Context, id uuid.UUID, run sandbox.PendingRun, job string) {
	at := e.runSteers.now().UTC()
	_, err := e.meets.Update(context.WithoutCancel(ctx), id, func(m meet.Meet) (meet.Meet, error) {
		return m.Unwait(meetSpeaker(m, run), job, at)
	})
	if err != nil && !errors.Is(err, meet.ErrNoChange) && !errors.Is(err, meet.ErrNoMeet) {
		log.WarnContext(ctx, "meet_wait_uncleared", "seat", run.AgentHandle, "turn_id", run.TurnID,
			"meet", id.String(), "job", job, "error", err.Error(),
			"detail", "the wait lapses at its Until, or with the leave")
	}
}

// dropMeet takes meet id off run's row ([sandbox.PendingStore.LeaveMeet]): the
// run heard the meet closed, so its seat's router reads at its usual pace
// again. Best effort: a row it could not write keeps the faster read until
// the run ends.
func (e *Engine) dropMeet(ctx context.Context, run sandbox.PendingRun, id uuid.UUID) {
	if _, err := e.runSteers.store.LeaveMeet(context.WithoutCancel(ctx), run.TurnID, id); err != nil {
		log.DebugContext(ctx, "meet_kept_on_run", "turn_id", run.TurnID, "meet", id.String(),
			"error", err.Error())
	}
}
