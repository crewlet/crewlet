package executordomain

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/cron"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/statelog"
)

// The bounds on a seat's follow-ups, each with its reason (ADR-0212).
const (
	// MaxPendingFollowUps is the most follow-ups a seat may hold pending. A
	// seat works a few conversations at once and one turn in each, so more than
	// ten waiting is a backlog, not follow-ups; and the list fits one answer, as
	// internal/watch's MaxPerSeat does.
	MaxPendingFollowUps = 10

	// MaxFollowUpHorizon is how far out a one-shot may be, and how long a
	// recurrence may run (its until's default): a quarter, as
	// internal/worklet's MaxDeferral, which covers every outside wait the
	// integrations know. Further is a date to put on a work item.
	MaxFollowUpHorizon = 90 * 24 * time.Hour

	// MinFollowUpInterval is the shortest gap a recurrence's cron may leave
	// between two fires: a fire's wall-clock cap (org.DefaultScheduleTimeout).
	// A cadence below it only queues fires that supersede each other
	// (internal/engine's mergeScheduledFires), so nothing shorter does work.
	MinFollowUpInterval = org.DefaultScheduleTimeout

	// FollowUpTaskMaxBytes bounds a follow-up's task: a note to the seat's
	// own later turn, not a document, so four kibibytes, and ten of them
	// stay far inside one read's answer.
	FollowUpTaskMaxBytes = 4 << 10

	// FollowUpCronMaxBytes and FollowUpZoneMaxBytes bound a recurrence's
	// cron (five fields, ranges and lists) and its IANA zone name.
	FollowUpCronMaxBytes = 128
	FollowUpZoneMaxBytes = 64

	// FollowUpAskedMaxBytes bounds the order that a follow-up takes along: the
	// two texts of it that the check of an email reads, four kibibytes of each
	// (internal/email/mailcheck's Order), and room for the marks in them.
	FollowUpAskedMaxBytes = 9 << 10

	// FollowUpOnceLabel is a one-shot's fire label, beside a recurrence's
	// minute (internal/schedule's FireLabel).
	FollowUpOnceLabel = "once"
)

// ErrFollowUpCap reports a seat already holding [MaxPendingFollowUps].
var ErrFollowUpCap = errors.New("executordomain: the seat holds the most pending follow-ups it may")

// ErrNotOwnFollowUp reports a seat acting on another seat's follow-up.
var ErrNotOwnFollowUp = errors.New("executordomain: a seat acts on its own follow-ups alone")

// FollowUpSetOpID is the operation a seat's scheduling of one follow-up is
// published under: the seat and the follow-up's id, minted when it was asked,
// which every retry of that ask shares.
func FollowUpSetOpID(asked time.Time, handle string, id uuid.UUID) string {
	return statelog.DeriveOpID(asked, "executor-followup-set", "crewlet.executor", handle, id.String())
}

// FollowUpCancelOpID is the operation a cancel is published under: the seat,
// the follow-up, who asked and when.
func FollowUpCancelOpID(asked time.Time, handle string, id uuid.UUID, by iam.Actor) string {
	return statelog.DeriveOpID(asked, "executor-followup-cancel", "crewlet.executor", handle, id.String(),
		string(by.Kind), by.Name, asked.UTC().Format(time.RFC3339Nano))
}

// FollowUpFiredOpID is the operation the engine records one fire under: the
// seat, the follow-up and the fire's label, minted at minted (the fire's
// instant while the ledger vouches for it, statelog.MintAt). A repeat under
// another id is harmless: the record is weighed against the row's last fire.
func FollowUpFiredOpID(minted time.Time, handle string, id uuid.UUID, label string) string {
	return statelog.DeriveOpID(minted, "executor-followup-fired", "crewlet.executor", handle, id.String(), label)
}

// NewFollowUp is one follow-up a seat schedules of its own seat: a one-shot
// at At, or a recurrence on Cron in Timezone ("" is UTC) until Until (zero:
// [MaxFollowUpHorizon] on). WorkingFor is composed by the caller from the
// scheduling turn's bound ceiling, never from the seat's arguments
// (ADR-0109): always set, the nobody kind where that turn worked for nobody
// but its seat, and a seat requester with the grants that turn held for them.
// WorkItem is the one that turn was on, nil for none. Asked is who asked for that
// turn's work and for what, as the engine wrote it down, never the seat: Task is
// the seat's word, and the check of an email that a fire writes needs the order.
type NewFollowUp struct {
	ID              uuid.UUID
	Handle          string
	Turn            string
	ConversationKey string
	Task            string
	At              time.Time
	Cron            string
	Timezone        string
	Until           time.Time
	WorkingFor      *types.WorkingFor
	WorkItem        *types.WorkItem
	Asked           types.Asked
	// Emails is what that turn held of its agent's emails, which Task may say.
	Emails executorkeep.EmailHeld
}

// plan is n checked at now: every fault at once (ADR-0059), or the record's
// payload with its first fire and its until, its task redacted as every
// excerpt a turn's words leave on the log is (executorkeep.Excerpt).
func (n NewFollowUp) plan(now time.Time) (FollowUpSet, []error) {
	var faults []error
	fault := func(format string, args ...any) { faults = append(faults, invalid(format, args...)) }
	if err := checkTurn(n.Handle, n.Turn, n.ConversationKey, ""); err != nil {
		faults = append(faults, err)
	}
	if n.ID == uuid.Nil {
		fault("a follow-up names its id")
	}
	if err := FollowUpTaskFault(n.Task); err != nil {
		faults = append(faults, err)
	}
	if err := FollowUpCarrierFault(n.WorkingFor); err != nil {
		faults = append(faults, err)
	}
	if n.WorkItem != nil && (n.WorkItem.Backend == "" || n.WorkItem.ID == "") {
		fault("a follow-up's work item names its backend and its id")
	}
	if size := len(n.Asked.Order) + len(n.Asked.Proposed); size > FollowUpAskedMaxBytes {
		fault("a follow-up takes along %d bytes of who asked for it, and the most is %d", size, FollowUpAskedMaxBytes)
	}
	p := FollowUpSet{Handle: n.Handle, ID: n.ID.String(), Turn: n.Turn,
		ConversationKey: n.ConversationKey, Task: redact.Secrets(n.Task), Cron: n.Cron, Timezone: n.Timezone,
		WorkingFor: n.WorkingFor, WorkItem: n.WorkItem, Asked: n.Asked, Emails: holding(n.ConversationKey, n.Emails)}
	horizon := now.Add(MaxFollowUpHorizon)
	switch {
	case n.At.IsZero() && n.Cron == "":
		fault("a follow-up names `at` or a `cron`, and this names neither")
	case !n.At.IsZero() && n.Cron != "":
		fault("a follow-up names `at` or a `cron`, and this names both")
	case !n.At.IsZero():
		p.At = n.At.UTC()
		switch {
		case !p.At.After(now):
			fault("at %s is not in the future", p.At.Format(time.RFC3339))
		case p.At.After(horizon):
			fault("at %s is more than %d days out; a later date belongs on a work item",
				p.At.Format(time.RFC3339), int(MaxFollowUpHorizon.Hours()/24))
		}
		if !n.Until.IsZero() {
			fault("until ends a recurrence, and a one-shot ends at its own `at`")
		}
		p.Next, p.Until, p.Timezone = p.At, p.At, ""
	default:
		p.Until = n.Until.UTC()
		switch {
		case p.Until.IsZero():
			p.Until = horizon
		case !p.Until.After(now):
			fault("until %s is not in the future", p.Until.Format(time.RFC3339))
		case p.Until.After(horizon):
			fault("until %s is more than %d days out; schedule again to go on",
				p.Until.Format(time.RFC3339), int(MaxFollowUpHorizon.Hours()/24))
		}
		next, err := firstCronFire(n.Cron, n.Timezone, now, p.Until)
		if err != nil {
			faults = append(faults, err)
		}
		p.Next = next
	}
	return p, faults
}

// FollowUpFires is when a follow-up fires first and when it ends.
type FollowUpFires struct {
	Next, Until time.Time
}

// Check is n's fires at now, or every fault of it: the writer's own check but
// for the seat's cap, which only its snapshot decides. A tool asks it first,
// so a refused request names every fault at once and writes nothing
// (ADR-0059).
func (n NewFollowUp) Check(now time.Time) (FollowUpFires, error) {
	p, faults := n.plan(now)
	if len(faults) > 0 {
		return FollowUpFires{}, errors.Join(faults...)
	}
	return FollowUpFires{Next: p.Next, Until: p.Until}, nil
}

// firstCronFire is a recurrence's first fire after now, refused where its cron
// or zone does not parse, it fires nowhere before until, or two of its fires
// up to until are closer than [MinFollowUpInterval]. The gap is checked over
// the recurrence's whole life, not a sample: a cron dense on one weekday only
// is caught wherever that day falls.
func firstCronFire(spec, zone string, now, until time.Time) (time.Time, error) {
	var faults []error
	if len(spec) > FollowUpCronMaxBytes {
		faults = append(faults, invalid("cron is %d bytes and the most is %d", len(spec), FollowUpCronMaxBytes))
	}
	if len(zone) > FollowUpZoneMaxBytes {
		faults = append(faults, invalid("timezone is %d bytes and the most is %d", len(zone), FollowUpZoneMaxBytes))
	}
	if len(faults) > 0 {
		return time.Time{}, errors.Join(faults...)
	}
	expr, err := cron.Parse(spec)
	if err != nil {
		faults = append(faults, fmt.Errorf("%w: cron: %w", ErrInvalid, err))
	}
	loc, err := FollowUpZone(zone)
	if err != nil {
		faults = append(faults, fmt.Errorf("%w: timezone: %w", ErrInvalid, err))
	}
	if len(faults) > 0 {
		return time.Time{}, errors.Join(faults...)
	}
	first, ok := expr.Next(now, loc)
	if !ok || first.After(until) {
		return time.Time{}, invalid("cron %q fires nowhere before until %s", spec, until.Format(time.RFC3339))
	}
	for at := first; ; {
		next, more := expr.Next(at, loc)
		if !more || next.After(until) {
			return first, nil
		}
		if gap := next.Sub(at); gap < MinFollowUpInterval {
			return time.Time{}, invalid("cron %q fires %s apart at %s, and a follow-up recurs at most every "+
				"%s: a fire's wall-clock cap, below which fires only queue behind each other",
				spec, gap, at.In(loc).Format(time.RFC3339), MinFollowUpInterval)
		}
		at = next
	}
}

// FollowUpTaskFault is what is wrong with a follow-up's task, nil where it may
// be kept: the writer's check, which a tool asks beside its arguments' own so
// every fault of a request comes back at once (ADR-0059).
func FollowUpTaskFault(task string) error {
	switch {
	case strings.TrimSpace(task) == "":
		return invalid("task is blank: say what the later turn should do")
	case !utf8.ValidString(task):
		return invalid("task is not valid UTF-8")
	case len(task) > FollowUpTaskMaxBytes:
		return invalid("task is %d bytes and the most is %d: a follow-up is a note to your later turn, "+
			"not a document", len(task), FollowUpTaskMaxBytes)
	}
	return nil
}

// FollowUpCarrierFault is what is wrong with a follow-up's carrier, nil where
// it may be kept: a follow-up always names whom it works for, by a kind this
// build knows, and a seat requester with the grants its scheduling turn held
// for them ([types.WorkingFor.Grants]).
func FollowUpCarrierFault(w *types.WorkingFor) error {
	switch {
	case w == nil:
		return invalid("working_for is not set: a follow-up always names whom it works for")
	case !w.Kind.Valid():
		return invalid("working_for kind %q is not one this build knows", w.Kind)
	case w.Kind == types.WorkingForSeat && w.Grants == nil:
		return invalid("working_for names the seat %q and not the grants the scheduling turn held for it",
			w.Seat)
	case w.PinFault() != nil:
		return invalid("working_for: %v", w.PinFault())
	}
	return nil
}

// FollowUpZone is the clock a recurrence fires on: its zone by name, or UTC
// for "", read through period.LoadZone as every schedule's zone is.
func FollowUpZone(name string) (*time.Location, error) {
	if name == "" {
		return time.UTC, nil
	}
	return period.LoadZone(name)
}

// NextFollowUpFire is the fire after fire of f: zero where f is done (a
// one-shot, or a recurrence with no fire left by its until).
func NextFollowUpFire(f FollowUp, fire time.Time) time.Time {
	if !f.Recurring() {
		return time.Time{}
	}
	expr, err := cron.Parse(f.Cron)
	if err != nil {
		return time.Time{}
	}
	loc, err := FollowUpZone(f.Timezone)
	if err != nil {
		return time.Time{}
	}
	next, ok := expr.Next(fire, loc)
	if !ok || next.After(f.Until) {
		return time.Time{}
	}
	return next
}

// FollowUpResult is a scheduling's answer: the write's, and the follow-up as
// the writer's node read it back once the record applied.
type FollowUpResult struct {
	statelog.Result

	// FollowUp is the row read back, and Recorded whether it is this
	// record's: false on an applied result means the apply wrote nothing.
	FollowUp FollowUp
	Recorded bool
}

// SetFollowUp records a follow-up a seat schedules of its own seat, AS the
// seat (package doc, "A seat's follow-ups"). Refused with every fault at once
// ([ErrInvalid]: the task, the instant or the cron, the floor and the
// horizon), and with [ErrFollowUpCap] where the seat holds
// [MaxPendingFollowUps] already, decided inside the seat's snapshot so two
// racing sets cannot pass it. A call naming anyone but the seat is refused.
func (w *Writer) SetFollowUp(ctx context.Context, c Call, n NewFollowUp) (FollowUpResult, error) {
	if err := c.validate(); err != nil {
		return FollowUpResult{}, err
	}
	if c.By.Kind != iam.ActorAgent || c.By.Name != n.Handle {
		return FollowUpResult{}, fmt.Errorf("%w: %s %q schedules a follow-up of %s", ErrNotOwnFollowUp,
			c.By.Kind, c.By.Name, n.Handle)
	}
	now := w.now()
	subject, scope := SeatSubject(n.Handle), seatScope(n.Handle)
	res, err := publish(ctx, w.publisher, request(subject, scope, c.OpID,
		func(tx *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
			p, faults := n.plan(now)
			if iam.ValidSeatHandle(n.Handle) {
				held, countErr := pendingFollowUps(ctx, tx, n.Handle)
				if countErr != nil {
					return statelog.Decision{}, countErr
				}
				if held >= MaxPendingFollowUps {
					faults = append(faults, fmt.Errorf("%w: %s holds %d pending, the most a seat may; "+
						"cancel one first", ErrFollowUpCap, n.Handle, held))
				}
			}
			if len(faults) > 0 {
				return statelog.Decision{}, errors.Join(faults...)
			}
			return decision(stamp, c.By, subject, OpFollowUpSet, scope, c.OpID, p, now)
		}))
	out := FollowUpResult{Result: res}
	if err != nil || res.Outcome != statelog.OutcomeApplied {
		return out, err
	}
	err = w.db.Read(ctx, func(tx *sql.Tx) (readErr error) {
		out.FollowUp, out.Recorded, readErr = readFollowUp(ctx, tx, n.Handle, n.ID)
		return readErr
	})
	out.Recorded = out.Recorded && out.FollowUp.Position.Packed() == res.Position.Packed()
	return out, err
}

// CancelFollowUp takes one of handle's pending follow-ups off, by the seat
// itself or by a person ([iam.ActorHuman], [iam.ActorOperator]). A seat naming
// another seat's is [ErrNotOwnFollowUp]; one not pending (never set,
// cancelled or done) is [ErrNotFound].
func (w *Writer) CancelFollowUp(ctx context.Context, c Call, handle string, id uuid.UUID) (statelog.Result, error) {
	if err := c.validate(); err != nil {
		return statelog.Result{}, err
	}
	switch c.By.Kind {
	case iam.ActorAgent:
		if c.By.Name != handle {
			return statelog.Result{}, fmt.Errorf("%w: %s cancels a follow-up of %s", ErrNotOwnFollowUp,
				c.By.Name, handle)
		}
	case iam.ActorHuman, iam.ActorOperator:
	default:
		return statelog.Result{}, invalid("a follow-up is cancelled by its seat or a person, and the call "+
			"names %s %q", c.By.Kind, c.By.Name)
	}
	if !iam.ValidSeatHandle(handle) {
		return statelog.Result{}, invalid("%q is not a seat's handle", handle)
	}
	subject, scope := SeatSubject(handle), seatScope(handle)
	return publish(ctx, w.publisher, request(subject, scope, c.OpID,
		func(tx *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
			switch _, found, err := readFollowUp(ctx, tx, handle, id); {
			case err != nil:
				return statelog.Decision{}, err
			case !found:
				return statelog.Decision{}, fmt.Errorf("%w: %s holds no pending follow-up %s",
					ErrNotFound, handle, id)
			}
			return decision(stamp, c.By, subject, OpFollowUpCancel, scope, c.OpID,
				FollowUpCancel{Handle: handle, ID: id.String()}, w.now())
		}))
}

// FollowUpFired records the engine's fire of one follow-up at fire under
// label: a one-shot is done, a recurrence moves to its next fire. A fire not
// newer than the row's next (already recorded, or a stale duty's), or of a
// follow-up no longer pending, publishes nothing and is no error.
func (w *Writer) FollowUpFired(ctx context.Context, c Call, handle string, id uuid.UUID, fire time.Time,
	label string) (statelog.Result, error) {

	if err := c.validate(); err != nil {
		return statelog.Result{}, err
	}
	if c.By.Kind != iam.ActorSystem {
		return statelog.Result{}, invalid("a follow-up's fire is the engine's, and the call names %s %q",
			c.By.Kind, c.By.Name)
	}
	if !iam.ValidSeatHandle(handle) || fire.IsZero() || label == "" {
		return statelog.Result{}, invalid("a fire names its seat, its instant and its label")
	}
	fire = fire.UTC()
	subject, scope := SeatSubject(handle), seatScope(handle)
	return publish(ctx, w.publisher, request(subject, scope, c.OpID,
		func(tx *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
			f, found, err := readFollowUp(ctx, tx, handle, id)
			switch {
			case err != nil:
				return statelog.Decision{}, err
			case !found || fire.Before(f.Next) || !fire.After(f.LastFire):
				return statelog.Decision{}, nil
			}
			return decision(stamp, c.By, subject, OpFollowUpFired, scope, c.OpID,
				FollowUpFired{Handle: handle, ID: id.String(), Fire: fire, Label: label,
					Next: NextFollowUpFire(f, fire)}, w.now())
		}))
}
