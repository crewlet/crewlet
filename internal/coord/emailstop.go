package coord

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/iam"
)

// THE STOP OF AGENTS' EMAIL (internal/email): one record for the whole company. While it
// stands no node takes, checks or sends an email, whatever the switch in the company's
// settings says, and lifting it turns nothing on.
//
// BESIDE THE SETTINGS, NEVER IN THEM, since it has to hold where a change of the settings
// can't be made (whatever runs the company writes them) or doesn't arrive (a node that
// can't apply the revision). In the positions register, which never ages a key: a stop
// that ran out would be a decision nobody took. The first stop stands until it is lifted,
// at the version whoever lifts it read, so nobody lifts one they haven't seen.

// EmailStop is the company's email, stopped.
//
// ONE THIS BUILD CAN'T READ IS A STOP ALL THE SAME, as a later build may write it: it stands,
// and its version lifts it. What could not be read of it is empty, its author included.
type EmailStop struct {
	// By, ByKind and OperatorID are who stopped it, as [SeatPause] records a pause's
	// author: the engine itself where a restore did.
	By         string        `json:"by"`
	ByKind     iam.ActorKind `json:"by_kind"`
	OperatorID string        `json:"operator_id,omitempty"`

	// Reason is why, in the words of whoever stopped it, for whoever wants to lift it.
	Reason string `json:"reason" untrusted:"fence"`

	// At is when email was stopped.
	At time.Time `json:"at"`

	// Lost is the newest loss of the log of emails that it stands for, zero for none, so that whoever finds the same one
	// puts no stop for it again. For the engine alone: nobody who reads the stop is told.
	Lost EmailLoss `json:"lost,omitzero"`

	// Version is the store's version of the record as read: OPAQUE, and passed back as
	// handed out. Not on the wire.
	Version uint64 `json:"-"`
}

// ErrInvalidEmailStop refuses a stop [EmailStop.Validate] refuses.
var ErrInvalidEmailStop = errors.New("coord: the stop of email was refused")

// MaxEmailStopReasonRunes bounds a stop's reason, in characters: a sentence or two on a
// screen, as a seat's pause has ([MaxSeatPauseReasonRunes]).
const MaxEmailStopReasonRunes = MaxSeatPauseReasonRunes

// Validate refuses a stop nobody could be asked about: one without its author, its reason
// or its instant.
func (s EmailStop) Validate() error {
	switch {
	case s.By == "":
		return fmt.Errorf("%w: it needs who stopped email", ErrInvalidEmailStop)
	case !s.ByKind.Valid():
		return fmt.Errorf("%w: it needs what sort of author stopped email (iam.ActorFor's kind)", ErrInvalidEmailStop)
	case strings.TrimSpace(s.Reason) == "":
		return fmt.Errorf("%w: it needs a reason", ErrInvalidEmailStop)
	case utf8.RuneCountInString(s.Reason) > MaxEmailStopReasonRunes:
		return fmt.Errorf("%w: its reason is past %d characters", ErrInvalidEmailStop, MaxEmailStopReasonRunes)
	case s.At.IsZero():
		return fmt.Errorf("%w: it needs when email was stopped", ErrInvalidEmailStop)
	}
	if err := checkActor("a stop of email", s.By, s.OperatorID); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidEmailStop, err)
	}
	return nil
}

// UTC is s with its instants in UTC, as the store keeps them.
func (s EmailStop) UTC() EmailStop {
	s.At, s.Lost = s.At.UTC(), s.Lost.utc()
	return s
}

// EmailStopClass is the record's class in the positions register.
const EmailStopClass = "email_stop"

// emailStopEntry is the stop's entry in the class.
const emailStopEntry = "company"

// EmailStopKey is the record's key.
func EmailStopKey() string { return EmailStopEntryKey(emailStopEntry) }

// EmailStopEntryKey spells an entry's key in the class: the stop's ([EmailStopKey]), or that of what the log lost
// ([EmailLossKey]).
func EmailStopEntryKey(entry string) string { return DocumentKey(EmailStopClass, entry) }

// EmailStopEntryOf names the entry a key holds, false for any other key.
func EmailStopEntryOf(key string) (string, bool) {
	entry, ok := serverOf(EmailStopClass, key)
	return entry, ok && entry == emailStopEntry
}

// EmailLoss is one run of records that the log of the agents' emails lost after a node had read them, and that is
// answered: email was stopped for it, or there was none to stop.
//
// BY WHEN THE BROKER STORED THEM. Nodes had read differently far, so one of them is no name for a loss; the log gives
// their numbers out again; and one that is built anew counts from 1.
type EmailLoss struct {
	// After is when the newest record was stored that the log had kept below them, zero for none.
	After time.Time `json:"after,omitzero"`

	// Upto is when the newest of them was stored that a node had read.
	Upto time.Time `json:"upto"`

	// Stopped is whether email was stopped for it. False is the word of a node that has no email in its rows nor on
	// the log, which can't speak for one whose own rows hold what was lost.
	Stopped bool `json:"stopped"`
}

// covers is whether the record that the broker stored at at is in the run.
func (l EmailLoss) covers(at time.Time) bool { return at.After(l.After) && !at.After(l.Upto) }

// Holds is whether every record of more is in the run.
func (l EmailLoss) Holds(more EmailLoss) bool {
	return !more.After.Before(l.After) && !more.Upto.After(l.Upto)
}

// meets is whether nothing that the log kept lies between the two.
func (l EmailLoss) meets(more EmailLoss) bool {
	return !l.After.After(more.Upto) && !more.After.After(l.Upto)
}

// with is the one run from where the first of the two begins to where the last ends.
func (l EmailLoss) with(more EmailLoss) EmailLoss {
	if more.After.Before(l.After) {
		l.After = more.After
	}
	if more.Upto.After(l.Upto) {
		l.Upto = more.Upto
	}
	l.Stopped = l.Stopped || more.Stopped
	return l
}

// utc is l with its instants in UTC.
func (l EmailLoss) utc() EmailLoss {
	l.After, l.Upto = l.After.UTC(), l.Upto.UTC()
	return l
}

// EmailLosses is every loss of the log of emails that is answered. KEPT BESIDE THE STOP, WHICH IT OUTLASTS: every node
// finds a loss again on each of its beats and at each start, and a stop that somebody lifted has to stay lifted.
//
// EACH BY ITSELF, WITH ITS OWN ANSWER. That a later one had no email to stop says nothing of the ones before it, and what
// the log had kept between two of them it can still lose.
type EmailLosses struct {
	Runs []EmailLoss `json:"runs"`

	// Version is the store's version of the record as read, zero for none written. Not on the wire.
	Version uint64 `json:"-"`
}

// MaxEmailLosses bounds the runs. A broker comes back from an older copy a few times in a company's life, and past that
// the two oldest are one, with what the log had kept between them.
const MaxEmailLosses = 16

// ErrInvalidEmailLoss refuses losses that [EmailLosses.Validate] refuses.
var ErrInvalidEmailLoss = errors.New("coord: what the log of emails lost was refused")

// Validate refuses more runs than are kept, and one that holds no record.
func (l EmailLosses) Validate() error {
	if len(l.Runs) == 0 || len(l.Runs) > MaxEmailLosses {
		return fmt.Errorf("%w: there are %d runs of records, and it takes 1 to %d", ErrInvalidEmailLoss, len(l.Runs), MaxEmailLosses)
	}
	for _, run := range l.Runs {
		if !run.Upto.After(run.After) {
			return fmt.Errorf("%w: a run's last record was stored no later than the one before it", ErrInvalidEmailLoss)
		}
	}
	return nil
}

// Answered is what was said of the loss of the record that the broker stored at at: whether anything was, and whether it
// was that email is stopped, which counts where two runs hold the record.
func (l EmailLosses) Answered(at time.Time) (answered, stopped bool) {
	for _, run := range l.Runs {
		if run.covers(at) {
			answered, stopped = true, stopped || run.Stopped
		}
	}
	return answered, stopped
}

// With is l and more beside what it holds, at l's version and the oldest first. One that meets a run with the same answer
// makes one run with it.
func (l EmailLosses) With(more EmailLoss) EmailLosses {
	more = more.utc()
	runs := make([]EmailLoss, 0, len(l.Runs)+1)
	for _, run := range l.Runs {
		if run.Stopped == more.Stopped && run.meets(more) {
			more = more.with(run)
		} else {
			runs = append(runs, run)
		}
	}
	l.Runs = append(runs, more)
	slices.SortStableFunc(l.Runs, func(a, b EmailLoss) int { return a.Upto.Compare(b.Upto) })
	if len(l.Runs) > MaxEmailLosses {
		l.Runs[1] = l.Runs[0].with(l.Runs[1])
		l.Runs = l.Runs[1:]
	}
	return l
}

// UTC is l with its instants in UTC, as the store keeps them, over runs of its own.
func (l EmailLosses) UTC() EmailLosses {
	runs := make([]EmailLoss, len(l.Runs))
	for i, run := range l.Runs {
		runs[i] = run.utc()
	}
	l.Runs = runs
	return l
}

// emailLossEntry is what the class holds beside the stop, which no reader of the stop takes for one
// ([EmailStopEntryOf]).
const emailLossEntry = "loss"

// EmailLossKey is that record's key.
func EmailLossKey() string { return EmailStopEntryKey(emailLossEntry) }

// EmailLossEntryOf names the entry that key holds, false for any other key.
func EmailLossEntryOf(key string) (string, bool) {
	entry, ok := serverOf(EmailStopClass, key)
	return entry, ok && entry == emailLossEntry
}

// EmailStops is the company's one record of its email being stopped, and beside it which losses of its log are
// answered.
//
// Every read RAISES rather than answering empty: "not stopped" and "could not read it" are
// two facts, and only the first lets an email through.
type EmailStops interface {
	// EmailStop reads the stop, false where none stands.
	EmailStop(ctx context.Context) (EmailStop, bool, error)

	// CreateEmailStop stops email where nobody has, answering the stop as stored, and
	// reports false, writing nothing, where one stands.
	CreateEmailStop(ctx context.Context, s EmailStop) (EmailStop, bool, error)

	// ReplaceEmailStop puts s where the stop read at version stands, in one step: a stop that is
	// lifted and set anew lets an email through in between. It answers the stop as stored, and
	// reports false, writing nothing, where that one stands no more. A version of zero never holds.
	ReplaceEmailStop(ctx context.Context, s EmailStop, version uint64) (EmailStop, bool, error)

	// DeleteEmailStop lifts the stop read at version, and reports false, lifting
	// nothing, where that one stands no more. A version of zero never holds.
	DeleteEmailStop(ctx context.Context, version uint64) (bool, error)

	// WatchEmailStop streams the stop that stands, the marker, then every change. The
	// channel closes when ctx ends or the watch stops hearing the store, which lifts
	// nothing: a holder keeps what it last read and watches again.
	WatchEmailStop(ctx context.Context) (<-chan EmailStopUpdate, error)

	// EmailLosses reads which losses of the log of emails are answered, version zero for none.
	EmailLosses(ctx context.Context) (EmailLosses, error)

	// SetEmailLosses writes l at the version it was read at, zero where there was none, and reports false, writing
	// nothing, where another was written since.
	SetEmailLosses(ctx context.Context, l EmailLosses) (bool, error)
}

// EmailStopUpdate is one answer of [EmailStops.WatchEmailStop].
type EmailStopUpdate struct {
	// Stop is the stop that stands, nil where none does (or on the marker).
	Stop *EmailStop

	// Current marks the end of what stood when the watch started; every update after it
	// is a change. Before it, no stop means that none stands.
	Current bool
}
