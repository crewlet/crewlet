package schedule

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// The dispatch ledger — what makes a fire at-most-once.
//
// `scheduled_runs` is a DISPATCH ledger, not a turn-outcome store: a row
// records that the scheduler fired (or deliberately skipped) one run, once.
// Whether the resulting turn finished, failed or timed out lives in the normal
// turn telemetry under the same trace, and keeping the two apart is what stops
// the scheduler from having to know anything about turn internals.

// Outcome is what the ledger recorded about a fire.
type Outcome string

const (
	// OutcomeFired is a run that was dispatched to a runner.
	OutcomeFired Outcome = "fired"

	// OutcomeSkippedCatchup is a missed run that was deliberately not
	// backfilled: it fell outside the catchup window, or its claim landed
	// unanswered and the scheduler restarted ([Run.LeftAs]). Recorded rather
	// than dropped so an operator asking "why did the 09:00 standup not run
	// after the restart" gets an answer instead of a silence.
	OutcomeSkippedCatchup Outcome = "skipped_catchup"

	// OutcomeSkippedPaused is a fire that came due while a person had its
	// runner seat paused, and was deliberately not dispatched. CLAIMED, like
	// a fire, so the resume does not replay it: a seat paused for a week
	// comes back to this morning's standup, not seven of them. Recorded
	// rather than dropped for the same reason as a catchup skip — "why did
	// the standup not run on Tuesday" has an answer.
	OutcomeSkippedPaused Outcome = "skipped_paused"

	// OutcomeSkippedHeld is a fire that came due while whatever runs the
	// engine held the whole company (ADR-0205), and was deliberately not
	// dispatched. Claimed and recorded as a pause skip is, for the same
	// reasons, and its own word: nobody paused the seat, and no reader may
	// say so.
	OutcomeSkippedHeld Outcome = "skipped_held"

	// OutcomeFiredManually is a run a person asked for now, off the
	// schedule's cron ([Manual]), dispatched to a runner. Its own word
	// rather than `fired`, so the schedule's history tells a run somebody
	// asked for from one its cron made: "why did the standup run at 14:12"
	// has an answer. It is claimed under the ask's own label
	// ([ManualFireLabel]), never a minute's, so it holds no minute the
	// catchup pass asks about.
	OutcomeFiredManually Outcome = "fired_manually"
)

// FireMinute is one schedule's fire at one local minute, whoever it was
// addressed to: a [FireKey] without its runner.
//
// It is what the first tick after a restart asks about before it records a
// missed fire ([Claimer.MinuteClaimed]), because a minute is missed only when
// NOBODY holds it. One a runner was fired for, or recorded paused, or that an
// earlier catchup pass already recorded, was not missed, and a skip written
// for it puts the same tick in the schedule's history twice: once as what
// happened and once as a miss that did not.
type FireMinute struct {
	// Scope is whether a role or a unit owns the schedule.
	Scope types.ScheduleScope
	// ScopeID is the owning scope's IDENTITY — see [Entry.ScopeID]. It is
	// what the at-most-once guarantee is keyed on, so it is never a display
	// name, which would split a schedule's history and reset its dedupe the
	// day somebody retyped one.
	ScopeID string
	// ScheduleName is the schedule's name within its scope. Renaming a
	// schedule therefore lets a fire at the same minute run once more,
	// which is the documented behaviour.
	ScheduleName string
	// FireLabel is the schedule's LOCAL wall-clock stamp (YYYYmmddTHHMM in
	// its own timezone), never the UTC instant.
	//
	// That is what makes the dedupe DST-correct: on a fall-back day one
	// local cron minute maps to two UTC instants, and both share a label,
	// so the run fires once rather than twice. See [FireLabel].
	FireLabel string
}

// FireKey is the identity of one dispatch, and the whole of the at-most-once
// guarantee: a [FireMinute] and the runner it was addressed to.
//
// It is a STRUCT rather than a joined string, and that is load-bearing in both
// backends: SQL keys the row on the column tuple, and Go's comparable structs
// let the memory twin use this value directly as a map key. A delimiter-joined
// identity collides the moment a delimiter appears in a name: a unit called
// "Q3:Launch" and a schedule called "Launch" would produce the same joined key
// as a unit "Q3" and a schedule ":Launch", and one of the two fires would then
// be silently suppressed by the other.
type FireKey struct {
	FireMinute
	// TargetHandle is the runner this fire was addressed to, and empty for
	// a skipped catchup, which resolved no runner. An `each` fan-out mints
	// one identity per member, so a slow or failing member cannot suppress
	// its siblings.
	TargetHandle string
}

// Run is one ledger row: an identity plus what was recorded about it.
type Run struct {
	FireKey

	// ClaimID names one claim of the fire, minted by whoever makes it and
	// kept while its answer is outstanding: a claim whose answer was lost may
	// have landed, and only its id tells it from somebody else's
	// ([Claimer.Claim]). No history row keeps it.
	ClaimID uuid.UUID

	// LeftAs is what the history says of the fire where the claim landed and
	// nobody is left to ask for its answer, most often after a restart
	// ([SharedClaimer.SettleLeft]). Empty leaves nothing to account for: a
	// follow-up stays due on its own row, and a person is told what their ask did.
	LeftAs Outcome

	// ScheduledAt is the UTC instant the fire was due — for a catchup run,
	// the tick being made up rather than the moment it ran.
	ScheduledAt time.Time

	// FiredAt is when the fire was claimed, stamped by the claimer on the
	// fleet's time ([Options.Fleet]), so a reader on any node never ages it
	// early: whether its turn has had time to finish is judged on it
	// (internal/api/queries). A ledger refuses a zero one ([Unstamped]).
	FiredAt fleettime.Started

	// Outcome is [OutcomeFired], [OutcomeFiredManually],
	// [OutcomeSkippedCatchup], [OutcomeSkippedPaused] or [OutcomeSkippedHeld]. A sent run its seat
	// later did not run, because a later fire of the schedule ran in its
	// place, stays as it was sent here: the
	// seat's node records that on the event log, and the schedule's history
	// reads it as types.ScheduleOutcomeSuperseded. The zero value
	// is empty rather than "fired": a caller that forgot to say what it
	// recorded should read back as unset, not as a dispatch.
	Outcome Outcome

	// TraceID links the row to the turn the fire caused. Each fire gets its
	// own trace, so the schedule's history can go from a fire to exactly
	// that turn's calls, and find a fire its seat did not run.
	TraceID string
}

// Claimer is the ledger surface the [Scheduler] itself needs: the claim made
// before every publish, and the one read the first tick after a restart makes
// before it records a missed fire.
//
// Declared separately from [Ledger] because that is all the scheduler uses,
// and a dispatcher that could also delete rows is a dispatcher whose blast
// radius nobody can see from its type.
type Claimer interface {
	// Claim atomically records a fire, reporting whether THIS claim holds
	// it. True means the caller owns the fire and dispatches it; false means
	// the identity was somebody else's (another node's tick, or a pre-restart
	// run) and the caller must not.
	//
	// An error is UNKNOWN, and callers fail CLOSED on it: "do not fire" is the
	// one safe answer. That is the opposite polarity of the completion
	// ledger's, which asks "has this work been done" and so re-runs; this asks
	// "may I start" and so asks again on the next tick, under the same
	// [Run.ClaimID]. An answered claim is never asked again: its id would be
	// granted a second time. A [Ledger] keeps no id and answers false there.
	Claim(ctx context.Context, run Run) (bool, error)

	// MinuteClaimed reports whether ANY identity of this minute is claimed:
	// a fire or a paused record for any runner, or a catchup skip.
	//
	// The skip's own identity names no runner, so that it never collides
	// with a runner's fire for the same minute ([Scheduler.recordSkip]).
	// That is exactly why claiming the skip cannot also answer whether the
	// minute ran: a claim on it succeeds beside a fire row, so only a read
	// across every runner tells a missed minute from one that was handled.
	//
	// An error is UNKNOWN, and the caller records nothing: a skip row
	// missing for a minute that really was missed is a gap in the history,
	// while one written on a guess is a miss that never happened.
	MinuteClaimed(ctx context.Context, minute FireMinute) (bool, error)
}

// LeftClaims accounts for the claims that landed and that nobody asks about any
// more. Apart from [Claimer], since only the tick settles them: a person's ask
// leaves none.
type LeftClaims interface {
	// SettleLeft settles every claim this node asked for that waits does not
	// name, stamping what it records at at. An error is a claim that stays
	// open, for the next call.
	SettleLeft(ctx context.Context, waits map[uuid.UUID]bool, at fleettime.Started) error
}

// Ledger is the full contract a scheduled-run store must satisfy, and the one
// certified by internal/schedule/scheduletest.
//
// It is wider than [Claimer] by Purge, which the retention sweep calls, and by
// the open claims, which are [SharedClaimer]'s. Nothing reads a schedule's HISTORY
// through this contract: [Claimer.MinuteClaimed] answers one yes or no for the
// catchup pass, and the history is the usage domain's fires (internal/usage), every
// data node's, derived from this node's `scheduled_runs` rows by the store and
// joined there with what became of each fire, which this ledger cannot know:
// it records `fired` when the scheduler sends a fire, and the seat's node
// decides later whether a later fire runs in its place. A backend the contract
// suite has not certified does not exist as far as the engine is concerned.
type Ledger interface {
	Claimer

	// Purge drops rows whose FiredAt, as shown, is strictly before `before`,
	// returning how many went.
	//
	// The cutoff is an INSTANT because the caller owns the policy, which has a
	// floor: the ledger is a claim table first and an audit record second, so
	// nothing may go while a tick could still evaluate the fire it records. That
	// floor is the catchup window's upper clamp ([Scheduler.RetentionFloor]);
	// sweeping inside it lets that fire run a second time.
	//
	// Dropping a row MUST drop its claim key with it, or the purge refuses a
	// fire it has no evidence of. An open claim whose fire was due before the
	// cutoff goes too, counted: the fleet has forgotten whether it landed.
	Purge(ctx context.Context, before time.Time) (int, error)

	// OpenClaim keeps run, by its ClaimID, as a claim about to be asked for.
	// Kept already, it takes run's LeftAs. It is no claim: it refuses nobody.
	OpenClaim(ctx context.Context, run Run) error

	// OpenClaims is every claim kept and not closed, oldest fire first: its
	// identity, ClaimID, ScheduledAt and LeftAs.
	OpenClaims(ctx context.Context) ([]Run, error)

	// CloseClaim forgets an open claim. One that is not open is no error.
	CloseClaim(ctx context.Context, claim uuid.UUID) error
}

// FireLabel renders the identity stamp for a fire: the local wall-clock
// minute, in the schedule's own timezone.
//
// Local, not UTC, and that is the whole of the DST story on the ledger side.
// A fall-back day repeats a local hour, so a 02:30 schedule has two UTC
// instants that day; both render to one label, so the second one loses the
// claim and the schedule fires once. The evaluator deliberately reports both
// instants (see internal/cron's Expr.FireTimes) — collapsing them is this
// function's job, and splitting the responsibility that way is what keeps each
// half testable.
func FireLabel(fireUTC time.Time, loc *time.Location) string {
	return fireUTC.In(loc).Format("20060102T1504")
}

// ErrUnstamped is a [Run] handed to a ledger with no FiredAt.
var ErrUnstamped = errors.New("schedule: a fire reached the dispatch ledger with no fired_at; " +
	"the claimer stamps it on the fleet's time (Options.Fleet)")

// Unstamped refuses a Run with no FiredAt, and is what every [Ledger] backend
// calls before writing, so the twin and the SQL ledger cannot disagree: a
// zero let through would put its row in year 1, below every retention cutoff
// and at the wrong end of every listing.
func Unstamped(run Run) error {
	if run.FiredAt.IsZero() {
		return ErrUnstamped
	}
	return nil
}

// ErrUnopenable is a claim that cannot be kept open.
var ErrUnopenable = errors.New("schedule: an open claim needs its id (Run.ClaimID) and what is " +
	"recorded where it is left (Run.LeftAs)")

// Unopenable refuses a claim nobody could account for later, and is what every
// [Ledger] backend calls before keeping one, as [Unstamped].
func Unopenable(run Run) error {
	if run.ClaimID == uuid.Nil || run.LeftAs == "" {
		return ErrUnopenable
	}
	return nil
}

// now is the ONE place this package reads the wall clock.
//
// Everything else takes its time as a parameter — the tick takes `now`, a Run
// carries its own FiredAt, stamped on the fleet's time the claimer was handed
// — so a test that injects an instant is not quietly racing a second clock
// somewhere below it. TestOnlyOneClockReadsTheWallTime holds that on the
// syntax tree.
func now() time.Time { return time.Now().UTC() }
