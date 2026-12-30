package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"

	"github.com/google/uuid"
)

// A RUN PARKED ON A MEET ([PendingRun.MeetWait]): its job waits in a meet past
// one held call, so it holds no slot and spends nothing until the next message
// in the meet for it carries it on, or other mail for it does. Put to nobody
// and carried on by the engine, as a wait on a run is (runs.go, waitover.go),
// never by the seat's watch: the message's own delivery, on the node holding
// the seat, writes it here ([PendingStore.HearInMeet]) and wakes the run. The
// message rides the row sealed by the engine, as a wake item's does
// ([SealedWake]), until the job carrying the run on opens. Why a wait is held
// or parked, and the delivery order: internal/engine's meetlisten.go.

// MeetWaitQuestion is the question a job parked on a meet is drawn under, as a
// parked question's title is: the engine's words, since the meet's own summary
// is its caller's.
const MeetWaitQuestion = "Waiting for the next message in a meet"

// MeetWait is the meet a job parked in ([PendingRun.MeetWait]) and what carries
// it on.
//
// A SECTION WITH AN EXTRA OF ITS OWN (wirekeys.go).
type MeetWait struct {
	// Meet is the meet the job waits in.
	Meet uuid.UUID `json:"meet"`

	// Job is the job that parked ([PendingRun.LaunchID]), written by the park
	// whatever the ask carried: a wait is its job's alone, so a build without
	// it carrying the section through its relaunch hands the new job none
	// ([PendingRun.forgetOtherJobs]).
	Job string `json:"job"`

	// Heard is the message that carries the run on, sealed by the engine and
	// bound to the turn, the job and its id as a wake is; nil until one comes.
	// Its words are somebody's, fenced when the resume opens the seal.
	Heard *SealedWake `json:"heard,omitempty"`

	// Mail is whether other mail for the run carried it on, no message having
	// come: the mail reaches the resumed job as wake items, filed once it runs.
	Mail bool `json:"mail,omitempty"`

	// Extra is every key of the section this build does not know: see
	// [RunSteer.Extra].
	Extra map[string]json.RawMessage `json:"-"`
}

// Over reports whether something carries the job on: a message heard or mail.
func (w *MeetWait) Over() bool { return w != nil && (w.Heard != nil || w.Mail) }

// validate is every fault of w as an ask carries it, before its job is
// written: a meet named, and nothing heard yet.
func (w MeetWait) validate() []error {
	var found []error
	if w.Meet == uuid.Nil {
		found = append(found, fieldRefusal("meet", "names no meet: give the meet's id"))
	}
	if w.Heard != nil || w.Mail {
		found = append(found, fieldRefusal("meet", "is already carried on, which only the delivery "+
			"of a message or mail decides"))
	}
	return found
}

// MarshalJSON writes the section with the keys a later build added to it.
func (w MeetWait) MarshalJSON() ([]byte, error) {
	type plain MeetWait
	return marshalCarrying(plain(w), wireKeys(reflect.TypeFor[MeetWait]()), w.Extra)
}

// UnmarshalJSON reads the section and keeps the keys this build does not know.
func (w *MeetWait) UnmarshalJSON(raw []byte) error {
	type plain MeetWait
	var p plain
	extra, err := unmarshalCarrying(raw, &p, wireKeys(reflect.TypeFor[MeetWait]()))
	if err != nil {
		return err
	}
	p.Extra = extra
	*w = MeetWait(p)
	return nil
}

// hearsInMeet reports whether run's job, having asked to wait in a meet, can
// still be carried on by what comes there: from its ask on, AT WORK, ENDED OR
// PARKED. A message before the park is kept for it, which the engine carries
// straight on, as a park on calls that returned is: filed as a note, it would be
// an item of a job that ends before reading it. One being carried on already
// ([WaitOver]) hears too, or its seat would leave the meet for the next message.
func hearsInMeet(run PendingRun) bool {
	return run.Answer == nil && run.Ending == nil && (run.Status == StatusRunning || run.EndedToWait())
}

// MeetHeard is what came for a run in a meet, as its resume is told it
// ([AskedRun.Meet]): the meet, and the message heard there, sealed by the engine
// to the job ([MeetWait.Job]) and opened by the resume, or, Heard nil, that other
// mail came (Mail), or, for a run beside its question, that its job ended with what
// was said there unread, which the next brief tells (Unread, [PendingRun.BriefWakes]).
type MeetHeard struct {
	Meet   uuid.UUID
	Job    string
	Heard  *SealedWake
	Mail   bool
	Unread bool
}

// Hearing is what carries a job parked on a meet on ([PendingStore.HearInMeet]):
// the job and the meet it parked in, and the message, sealed by the engine as
// a wake is; a nil Wake is other mail for the run. Closing is a message that
// closes the meet: the run carried on with it is no longer in the meet. With no Wake it
// says only that the meet is over for a run beside its question to a person. Join is a
// run that joins the meet as it hears it, in the one write: one waiting for a person
// ([PendingRun.HearsBesideQuestion]) that was not in it.
//
// NO SEQUENCE FLOOR: a message the job may have read is told again rather than
// one it never read acked unheard. The wake's id is the meet's delivery's, one
// per meet, place and recipient, so a delivery offered again is the one held.
type Hearing struct {
	Launch  string
	Meet    uuid.UUID
	Wake    *SealedWake
	Closing bool
	Join    bool
}

// LeaveMeet records that run turnID is no longer in meet id. See the contract
// on [PendingStore].
func (s *CoordStore) LeaveMeet(ctx context.Context, turnID string, id uuid.UUID) (bool, error) {
	_, wrote, err := s.mutate(ctx, turnID, func(run *PendingRun) bool { return run.LeaveMeet(id) })
	if err != nil {
		return false, fmt.Errorf("sandbox: run %s leaves meet %s: %w", turnID, id, err)
	}
	return wrote, nil
}

// HeardOutcome is what [PendingStore.HearInMeet] decided.
type HeardOutcome string

const (
	// HeardNow is a message or mail the row took: the run is to be carried on
	// with it.
	HeardNow HeardOutcome = "heard"
	// HeardBefore is the message the row holds already, or mail beside one:
	// the run has it, and nothing is written.
	HeardBefore HeardOutcome = "heard_before"
	// HeardNotParked is a row with no job waiting in that meet now: the
	// message is the delivery order's to place elsewhere.
	HeardNotParked HeardOutcome = "not_parked"
)

// ErrHeardPending is a message for a job something else carries on already
// (its row holds another message, or mail, not yet taken): kept for the job that
// opens, which it reaches as a note.
var ErrHeardPending = errors.New("sandbox: the run is being carried on with another message")

// waitIn is the wait run hears meet id by, as the section it is recorded in: its
// job's own, asked to be held there ([PendingRun.MeetWait]), or the one beside its
// question to a person ([PendingRun.MeetBeside]), empty until something came. ok false is
// a run nothing in that meet carries on now.
func (r *PendingRun) waitIn(id uuid.UUID) (wait MeetWait, section **MeetWait, ok bool) {
	switch {
	case r.MeetWait != nil:
		return *r.MeetWait, &r.MeetWait, r.MeetWait.Meet == id && r.MeetWait.Job == r.LaunchID && hearsInMeet(*r)
	case !r.hearsBeside(id):
		return MeetWait{}, nil, false
	case r.MeetBeside != nil:
		return *r.MeetBeside, &r.MeetBeside, true
	}
	return MeetWait{Meet: id, Job: r.LaunchID}, &r.MeetBeside, true
}

// HearInMeet records what carries a job parked on a meet on, or one of the meet
// that waits for a person. See the contract on [PendingStore].
//
// ONE LIVE WRITE, pinned to the job, its meet and its waiting ([PendingRun.waitIn]):
// a row that moved on hears nothing, and the delivery is placed by the order's
// later rules.
func (s *CoordStore) HearInMeet(ctx context.Context, turnID string, h Hearing) (HeardOutcome, error) {
	if h.Wake != nil {
		if !validWakeID(h.Wake.ID) {
			return "", fmt.Errorf("sandbox: hearing run %s: a message's id is %q, outside the id charset or "+
				"past %d bytes", turnID, h.Wake.ID, MaxWakeIDBytes)
		}
		if len(h.Wake.Sealed) > MaxWakeItemBytes {
			return "", fmt.Errorf("sandbox: hearing run %s: %w", turnID, ErrWakeTooLarge)
		}
	}
	outcome := HeardNotParked
	var full error
	_, won, err := s.mutateLive(ctx, turnID, func(run *PendingRun) bool {
		outcome, full = HeardNotParked, nil
		if h.Join {
			if _, full = run.JoinMeet(h.Meet); full != nil {
				return false
			}
		}
		wait, section, ok := run.waitIn(h.Meet)
		switch {
		case run.LaunchID != h.Launch || !ok:
			return false
		case h.Closing && h.Wake == nil && section == &run.MeetBeside:
			// THE MEET IS OVER FOR IT: what was agreed is on the work, for its next job
			// to read, and what it heard there and has not gone on with is worth no job
			// now.
			outcome = HeardNow
			if wait.Meet == h.Meet && !claimedWaitOver(*run) {
				run.MeetBeside = nil
			}
			return run.LeaveMeet(h.Meet)
		case wait.Over():
			if h.Wake != nil && wait.Heard != nil && wait.Heard.ID == h.Wake.ID {
				outcome = HeardBefore
				return false
			}
			if h.Wake == nil {
				// MAIL BESIDE A MESSAGE ALREADY HEARD changes nothing: the
				// mail reaches the run the message carries on.
				outcome = HeardBefore
				return false
			}
			outcome = ""
			return false
		}
		if h.Wake != nil {
			heard := *h.Wake
			heard.At = s.clock()
			wait.Heard = &heard
			if h.Closing {
				run.LeaveMeet(h.Meet)
			}
		} else {
			wait.Mail = true
		}
		*section = &wait
		outcome = HeardNow
		return true
	})
	switch {
	case errors.Is(err, ErrRunEnding):
		return HeardNotParked, nil
	case err != nil:
		return "", err
	case full != nil:
		return "", fmt.Errorf("sandbox: hearing run %s: %w", turnID, full)
	case outcome == "":
		return "", fmt.Errorf("sandbox: hearing run %s: %w", turnID, ErrHeardPending)
	case won:
		return HeardNow, nil
	case outcome == HeardNow:
		// DECIDED, NOT WON: the store refused the write after the decision.
		return HeardNotParked, nil
	}
	return outcome, nil
}
