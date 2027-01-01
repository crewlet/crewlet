package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// meetWaited is what a wait in a meet answered ([Engine.waitInMeet]): the
// meet's messages it heard, in order, how it ended, and how the meet then stood, with
// the others in it where nothing was heard.
type meetWaited struct {
	Heard  []meetHeardMsg
	Ended  meetHold
	Stands meetStanding
}

// meetHoldParked is a wait that parked its run on the meet: its job ends,
// and the meet's next message carries the run on in its own session.
const meetHoldParked meetHold = "parked"

// errMeetLeft refuses a wait of a seat out of the meet: it declined or left,
// so nothing more is said to it there.
var errMeetLeft = errors.New("engine: this seat is out of the meet, so nothing more is said to it there")

// outOfMeet is why nothing is said any more in m to the participant key names, nil for one
// joined in an open meet: [errMeetLeft] once it declined or left, [meet.ErrClosed] in a meet
// that is over, else [meet.ErrNotParticipant]. A SEAT ONLY CALLED HAS LEFT NOTHING, though it
// had joined: a record put back from an older copy holds no join made since.
func outOfMeet(m meet.Meet, key string) error {
	switch p, in := m.Participant(key); {
	case !in:
		return meet.ErrNotParticipant
	case p.State == meet.StateDeclined || p.State == meet.StateLeft:
		return errMeetLeft
	case !m.Open():
		return meet.ErrClosed
	case p.State != meet.StateJoined:
		return meet.ErrNotParticipant
	}
	return nil
}

// meetWaitMargin is how long past its bound a wait call's place on the meet
// stays live ([meet.Waiting.Until]): long enough for the call to clear it
// itself, so the expiry answers only for a node gone mid-call.
const meetWaitMargin = time.Minute

// waitInMeet is the wait tool's engine side: job of turn's run waits in meet id
// for its next messages, held for at most bound, or parked on it (park). The
// run's seat must be joined in the open meet through this run. Its refusals are
// errors to tell apart with errors.Is: [meet.ErrNoMeet], [meet.ErrNotParticipant],
// [errMeetLeft], [meet.ErrAwaited], [meet.ErrEveryoneWaits], answered with who the
// others are and what each is doing (the last two), and [errHoldCut] (the job moved on). A
// wait in a closed meet is none: it hears the closing word at once, and any wait
// that hears it takes the meet off the run's row. Nor is a wait begun with
// something still to be read ([Engine.meetRead]), whoever else waits: it ends with
// it, and is held even where park was asked, since what the run would be parked
// for is there or seconds away. Held too, for as long as their answer is not due, is a
// wait that rests on a person's answer alone ([meet.Meet.Wait]).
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
	switch out := outOfMeet(m, key); {
	case errors.Is(out, meet.ErrClosed):
		return e.waitedClosed(ctx, run, m, key), nil
	case out != nil:
		return meetWaited{}, out
	case !runInMeet(run, m, key):
		return meetWaited{}, meet.ErrNotParticipant
	}
	read, err := e.meetRead(ctx, run, m, key)
	if err != nil {
		return meetWaited{}, err
	}
	m, hold, err := e.placeMeetWait(ctx, m, key, job, read, park, bound)
	switch {
	case errors.Is(err, meet.ErrClosed):
		return e.waitedClosed(ctx, run, m, key), nil
	case errors.Is(err, meet.ErrEveryoneWaits), errors.Is(err, meet.ErrAwaited):
		return meetWaited{Stands: e.meetStands(ctx, m, key, true)}, err
	case err != nil:
		return meetWaited{}, err
	case hold == 0:
		return e.parkInMeet(ctx, run, m, key, bound)
	}
	return e.holdMeetWait(ctx, run, id, key, hold)
}

// waitedClosed is what a wait of run in m, which is over, answers: that it heard
// the closing word, as the participant key names ([Engine.toldClosed]).
func (e *Engine) waitedClosed(ctx context.Context, run sandbox.PendingRun, m meet.Meet, key string) meetWaited {
	return meetWaited{Heard: []meetHeardMsg{{msg: e.toldClosed(ctx, run, m, key)}}, Ended: meetHeard}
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

// meetRead is the number of the last message of m up to which run, there as its
// participant key, has been handed all that was said to it. That is m's last, unless
// the one marked unread ([meet.Participant.Unread]) is still on its way, its delivery
// not settled ([Engine.settleMeet]), or a step of the run is still to hand one over
// ([waitMail.owes]). THE LEDGER BEFORE THE ROW: a delivery is settled once its
// note is filed, so a row read after it was found settled holds the note.
func (e *Engine) meetRead(ctx context.Context, run sandbox.PendingRun, m meet.Meet, key string) (int, error) {
	p, _ := m.Participant(key)
	if p.Unread == 0 {
		return m.Seq, nil
	}
	read := m.Seq
	if e.runSteers.completions != nil && !e.meetSettled(ctx, run.AgentHandle,
		&events.Event{ID: meetDeliveryID(m, p.Unread, key)}) {
		read = p.Unread - 1
	}
	now, found, err := e.runSteers.store.Get(ctx, run.TurnID)
	switch {
	case err != nil:
		return 0, fmt.Errorf("engine: reading what run %s was handed of meet %s: %w", run.TurnID, m.ID, err)
	case !found || now.LaunchID != run.LaunchID:
		return 0, errHoldCut
	}
	for _, seq := range e.runSteers.mailFor(run.TurnID, run.LaunchID).owes(m.ID, now.Steer) {
		read = min(read, seq-1)
	}
	return read, nil
}

// placeMeetWait records the wait for job of key's participant, handed what was
// said to it up to message read, on m's record: until bound and its margin, or for
// good where it parks, which park asks for and something unread refuses. Whether
// another may still speak is read off each joined participant's run row first
// ([Engine.runSpeaks]), one parked in m among them, which the record's write asks
// after only where nothing keeps it waiting; that write decides the rest
// ([meet.Meet.Wait]). It answers the record as its write left it, or, refused, as it
// found it, and how long the wait is held, at most bound: 0 for one that parks.
func (e *Engine) placeMeetWait(ctx context.Context, m meet.Meet, key, job string, read int, park bool,
	bound time.Duration) (placed meet.Meet, hold time.Duration, err error) {

	speaks := map[string]bool{}
	for _, q := range m.Participants {
		if q.Key() != key && q.State == meet.StateJoined {
			speaks[q.Key()] = e.runSpeaks(ctx, m.ID, q)
		}
	}
	now := e.runSteers.now().UTC()
	found := m
	placed, err = e.meets.Update(ctx, m.ID, func(cur meet.Meet) (meet.Meet, error) {
		found = cur
		until := now.Add(bound + meetWaitMargin)
		if p, _ := cur.Participant(key); park && p.Unread <= read {
			until = time.Time{}
		}
		return cur.Wait(key, job, until, now, read, func(q meet.Participant) bool {
			said, asked := speaks[q.Key()]
			return !asked || said
		})
	})
	if err != nil {
		return found, 0, err
	}
	// AS THE RECORD HAS IT, which may be shorter than asked for, and held where parking was.
	if p, _ := placed.Participant(key); !p.Waiting.Until.IsZero() {
		hold = min(bound, p.Waiting.Until.Sub(now))
	}
	return placed, hold, nil
}

// parkInMeet parks run's job on meet m as an ask put to nobody
// ([sandbox.MeetWaitQuestion]): the job ends, and the meet's next message, or
// other mail for it, carries the run on ([Engine.heardInMeet]). A park the
// row refuses takes the wait off the record again, one refused for a message of
// the meet's once that is heard ([Engine.holdMeetWait], for at most bound).
//
// ONE THAT ASKED A PERSON ASKS NOTHING MORE: it parks on that question, beside which the
// meet's next message carries it on ([sandbox.PendingRun.HearsBesideQuestion]). The
// record then says it waits for no message, since the answer may come first.
func (e *Engine) parkInMeet(ctx context.Context, run sandbox.PendingRun, m meet.Meet, key string,
	bound time.Duration) (meetWaited, error) {

	if run.AsksInWords() && run.Answer == nil {
		e.unwaitMeet(ctx, m.ID, key, run.LaunchID)
		return meetWaited{Ended: meetHoldParked}, nil
	}
	mail := e.runSteers.mailFor(run.TurnID, run.LaunchID)
	outcome, err := e.runSteers.store.RecordAsk(ctx, run.TurnID, run.LaunchID, sandbox.Ask{
		Question: sandbox.MeetWaitQuestion, Meet: &sandbox.MeetWait{Meet: m.ID},
		Unless: func(steer sandbox.RunSteer) bool { return len(mail.owes(m.ID, steer)) > 0 }})
	switch {
	case err != nil:
		e.unwaitMeet(ctx, m.ID, key, run.LaunchID)
		return meetWaited{}, fmt.Errorf("engine: parking run %s in meet %s: %w", run.TurnID, m.ID, err)
	case outcome == sandbox.AskMailWaits:
		// FILED AS IT PARKED: a parked run is carried on by what reaches it
		// parked, never by a note filed before, and a held wait ends with either.
		return e.holdMeetWait(ctx, run, m.ID, key, bound)
	case outcome != sandbox.AskRecorded:
		// ASKED ALREADY IN THIS LAUNCH, or no longer working in it: either
		// way this job parks on nothing new.
		e.unwaitMeet(ctx, m.ID, key, run.LaunchID)
		return meetWaited{}, errHoldCut
	}
	e.handBackWords(ctx, run.AgentHandle, run.TurnID)
	return meetWaited{Ended: meetHoldParked}, nil
}

// holdMeetWait is [Engine.hearMeet] for a wait placed on the meet's record, which
// it takes off once it is over.
func (e *Engine) holdMeetWait(ctx context.Context, run sandbox.PendingRun, id uuid.UUID, key string,
	bound time.Duration) (meetWaited, error) {

	defer e.unwaitMeet(ctx, id, key, run.LaunchID)
	return e.hearMeet(ctx, run, id, key, bound)
}

// hearMeet holds run's job, as key's participant, in meet id for at most bound
// ([Engine.holdInMeet]), and answers what it heard and how the meet stands by then.
func (e *Engine) hearMeet(ctx context.Context, run sandbox.PendingRun, id uuid.UUID, key string,
	bound time.Duration) (meetWaited, error) {

	seat := run.AgentHandle
	heard, ended, err := e.holdInMeet(ctx, seat, key, run.TurnID, run.LaunchID, id, bound)
	if err != nil {
		return meetWaited{}, err
	}
	switch ended {
	case meetHoldLeft:
		return meetWaited{}, errMeetLeft
	case meetHoldNotIn:
		return meetWaited{}, meet.ErrNotParticipant
	}
	out := meetWaited{Heard: heard, Ended: ended}
	if slices.ContainsFunc(heard, func(h meetHeardMsg) bool { return h.msg.Kind == types.MeetKindClosing }) {
		e.dropMeet(ctx, run, id)
		return out, nil
	}
	m, err := e.meets.Get(ctx, id)
	if err != nil {
		log.DebugContext(ctx, "meet_standing_unread", "seat", seat, "meet", id.String(), "error", err.Error())
		return out, nil
	}
	out.Stands = e.meetStands(ctx, m, key, ended == meetNothingYet)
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
