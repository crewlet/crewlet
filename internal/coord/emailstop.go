package coord

import (
	"context"
	"errors"
	"fmt"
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

// UTC is s with its instant in UTC, as the store keeps it.
func (s EmailStop) UTC() EmailStop {
	s.At = s.At.UTC()
	return s
}

// EmailStopClass is the record's class in the positions register.
const EmailStopClass = "email_stop"

// emailStopEntry is the one entry the class holds.
const emailStopEntry = "company"

// EmailStopKey is the record's key.
func EmailStopKey() string { return EmailStopEntryKey(emailStopEntry) }

// EmailStopEntryKey spells an entry's key in the class, whose one entry [EmailStopKey]
// names.
func EmailStopEntryKey(entry string) string { return DocumentKey(EmailStopClass, entry) }

// EmailStopEntryOf names the entry a key holds, false for any other key.
func EmailStopEntryOf(key string) (string, bool) {
	entry, ok := serverOf(EmailStopClass, key)
	return entry, ok && entry == emailStopEntry
}

// EmailStops is the company's one record of its email being stopped.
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
}

// EmailStopUpdate is one answer of [EmailStops.WatchEmailStop].
type EmailStopUpdate struct {
	// Stop is the stop that stands, nil where none does (or on the marker).
	Stop *EmailStop

	// Current marks the end of what stood when the watch started; every update after it
	// is a change. Before it, no stop means that none stands.
	Current bool
}
