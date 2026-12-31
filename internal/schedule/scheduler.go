// Package schedule is the scheduler: role- and unit-scoped cron-style
// recurring work.
//
// A seat — or a whole unit — owns recurring work without an external cron
// emitting webhooks into the engine. A QA engineer runs a smoke suite every
// morning, a team holds an async standup at 09:30, a knowledge agent audits
// the wiki weekly, all declared in the org config beside everything else about
// that seat.
//
// # The shape
//
// One loop ticks on a short interval. Each tick reads the LIVE org, works out
// which schedules became due since the previous tick, resolves each due fire's
// runner seats, CLAIMS the fire in the dispatch ledger, and publishes an
// ordinary TaskAssigned into the runner's inbox. Nothing about the agent
// runtime path differs from work that arrived any other way: a scheduled turn
// runs its executor and reviewer like any other.
//
// # The three things that carry the correctness
//
//  1. AT-MOST-ONCE, and it lives in the ledger, not here. Every fire is
//     claimed before it is published, on an identity whose fire label is its
//     minute in UTC, whatever clock it came due on. See [Claimer] and [FireLabel].
//
//  2. NO FIRE GOES MISSING BETWEEN TWO HOLDERS. How far the schedules are
//     settled is the fleet's ("The mark" below), and it never passes a fire
//     that is not sent or recorded, so whoever ticks next finds it.
//
//  3. FAILURE IS PER-FIRE. One unparseable cron, one decommissioned runner,
//     one broker refusal must not stop the other nineteen schedules. Every
//     error path in a tick logs and continues.
//
// # A fire that cannot be settled yet waits
//
// A tick evaluates its window once and settles each fire it found: sent,
// refused because somebody else holds it, or recorded as skipped. One it can do
// none of these for stays with this scheduler, and every later tick tries it
// again: its seat's mailbox is not confirmed, or the claim store or the seat's
// inbox did not answer.
//
// THE FIRE WAITS, NOT THE WINDOW. A window held open claims every fire in it
// again on each tick, for one that waits.
//
// A CLAIM NOBODY ANSWERED MAY HAVE LANDED, so a fire keeps one claim id for as
// long as it waits ([Run.ClaimID]) and the claim that finds its own id sends the
// fire.
//
// A PUBLISH NOBODY ANSWERED MAY HAVE LANDED TOO, so every send of a fire carries
// its claim's id as the event's, and the completion ledger runs one turn for all
// of them. The history gets its row once the fire is settled ([Claimer.Record]).
//
// For at most the catchup ceiling, the bound on how late a fire may run: older,
// it is recorded as missed, once the store can. A node that lost the duty drops
// what waits, which the next holder finds from the mark.
//
// ONE SEAT HOLDS UP NO OTHER. A tick has a bound on what it waits for in all
// ([claimBudget]), asks each seat's mailbox once, and takes the seats whose fires
// had to wait last, the one that waited longest ago first.
//
// # A claim is open until its fire is settled
//
// A claim says what it was made for ([Run.Open]) until its fire is sent, or
// skipped, and in the history ([Scheduler.end]); a second write then ends it
// ([Claimer.Finish]). The mark passes one only where an edit took its fire from the
// schedules ("The mark" below), so whoever judges from the mark meets every other
// fire a lost process had claimed and not finished, and TAKES IT OVER
// ([dueFire.takeOver]): under the claim's own id and trace, whatever became of the
// first send.
//
//   - TWO SENDS ARE ONE TURN only while the completion ledger remembers the first.
//     A fire is sent no later than the catchup ceiling ([Scheduler.lateMax]), and
//     never once its claim is forgotten (coord.FireRetention), which is no longer
//     than a completion is remembered (coord.LedgerRetention). Older, it is recorded
//     as missed, under the trace its turn has if it ran.
//   - A skip is taken over as the skip its maker decided on, never sent.
//   - Its maker may still be alive, and send it too: one id, so one turn.
//   - A claim that says nothing is finished. So is one for something this build does
//     not know, which only a newer one can finish.
//
// # Each schedule is a conversation of each seat that runs it
//
// A fire is stamped with its schedule's conversation ([FirePartition]), so one
// seat's fires of one schedule are one conversation on that seat's executor
// log: the next fire continues the session the last one left, told how the
// earlier fires ended, as a conversation's next turn continues its last
// turn's. The schedule's identity keys it — its scope, the scope's id and its
// name — so renaming a schedule starts it afresh, and editing its task or its
// cron does not. The partition is both of a fire's keys, so the fires waiting
// in one inbox run once and in order. org.ScheduleNameMaxBytes holds every key
// under the log's bound (TestTheLongestScheduleNameFitsTheLogsKey).
//
// # The mark
//
// The coordination store keeps the instant every fire due up to is settled by,
// and which schedules it stands for ([coord.FireMark]). A node that ticked last
// itself goes by its own memory; one that did not starts at the mark and judges
// every fire since ([Scheduler.due]).
//
//   - It stands before the oldest fire that waits, whatever held that up.
//   - A schedule it does not name was added or changed since ([scheduleID]), or
//     still owes a fire from before it ([Scheduler.listed]), and is judged from its
//     activation: it was never due before. A node that judged
//     the old definition judges that one up to there ([Scheduler.open]); to any
//     other its fires of just before the edit are in no history. The two may both
//     find a minute they share, on another clock too: it has one name
//     ([FireLabel]), so the second claim is refused.
//   - No mark is no past but a handover's. A company that switches its schedules off drops it.
//   - It is written in the holder's clock and never goes back. A holder behind it
//     judges nothing, and the store holds one written ahead to its own time.
//   - It is moved at the revision read, so of two nodes that both think they hold
//     the duty one is refused and reads again. Presence plays no part.
//
// Moving it late costs a second look, never a second turn: the claims refuse
// every fire that was settled. A MISS IS ASKED OF THE FLEET
// ([Claimer.MinuteClaims]) before it is recorded, since the runner-less skip
// collides with no runner's fire, and a node's own ledger lacks its
// predecessor's.
//
// # A run a person asks for is not a tick
//
// A manual run evaluates no window and is not the duty's, so whichever node
// the person reached claims it on the fleet under [ManualFireLabel], derived
// from the request and never a minute: it neither takes nor is refused a
// tick's claim and never answers MinuteClaims. It goes through the tick's own
// dispatch (claim before publish, conversation, record) and is recorded
// fired_manually. A schedule switched off is refused, not overruled.
//
// # A seat's follow-ups fire on the same tick
//
// A follow-up a seat scheduled of itself (ADR-0212) is a row on the executor
// log, read due on every tick ([FollowUps]) and sent through the same checks
// and dispatch as a schedule's fire, claimed under scope `followup`. It keeps
// no window: its row stays due until its fire is recorded, which moves it on
// every node, so a restart reads the record, never memory. A recurrence
// missed for a while fires its latest tick once.
//
// # What it is NOT
//
// Not a job runner: the scheduler always dispatches to an agent turn, and a
// cheap monitor is a low-budget seat rather than a script here. Not a delivery
// router either — the runner already owns its outbound surfaces, so where the
// result goes is the agent's business.
package schedule

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/cron"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/tracing"
)

var log = logging.Get("schedule.scheduler")

// Defaults, and the argument for each.
const (
	// DefaultTick is the poll interval.
	//
	// Cron fires at minute granularity, so any interval under a minute
	// catches every fire; what the value buys is how LATE a fire can be,
	// and at 10 s that is seconds rather than a minute. It is also the
	// claim rate for the fleet-singleton duty, which is one lease call per
	// node per tick — cheap enough that the latency argument wins.
	DefaultTick = 10 * time.Second

	// MaxTick is the ceiling config validation enforces, restated here
	// because a Scheduler can be built programmatically. At or above a
	// minute a tick can step over a whole cron minute, which turns "a fire
	// is late" into "a fire never happened".
	MaxTick = time.Minute

	// DefaultCatchupMin and DefaultCatchupMax clamp the missed-tick window.
	//
	// Two minutes to two hours. The floor keeps a restart from re-firing
	// something that has only just run; the ceiling is what stops a morning
	// restart from replaying the whole night. Between them the window is
	// half the schedule's own period, so a five-minute schedule catches up
	// a fire missed by two minutes and a daily one does not catch up
	// yesterday's. The ceiling is also how late a fire that had to wait may
	// still be sent (lateMax).
	DefaultCatchupMin = 2 * time.Minute
	DefaultCatchupMax = 2 * time.Hour

	// claimBudget is how long one tick waits in all for its schedules' fires
	// (mailboxes, claims and publishes), and again for its follow-ups. A store
	// that has lost its quorum takes seconds to fail each claim, and a tick
	// with fifty fires due would hold the next for minutes; past the budget
	// what is left waits for the next tick. The default interval, and twice it
	// is within [dutyTTLFloor], so no tick outlasts its duty. BY TIME, not at
	// the first claim that fails: one record the store cannot read fails at
	// once and on every tick, and must not stand in front of every other.
	claimBudget = DefaultTick

	// recordBudget is how long a settled fire's history row and the end of its
	// claim are waited for together. Each takes milliseconds, so three seconds
	// rides out a slow disk, and a claim not ended is ended by a later tick; and
	// as a tick's budget ends inside one such pair at most, both budgets with one
	// each stay within [dutyTTLFloor].
	recordBudget = 3 * time.Second

	// DutyName is the singleton duty the fleet claims through
	// coord.WorkerResource.
	DutyName = "scheduler"
)

// Publisher is the queue surface the scheduler needs: one call.
//
// Consumer-defined and deliberately tiny. The scheduler publishes and never
// subscribes, acks, pauses or detaches, and a dispatcher holding the whole
// EventQueue is a dispatcher whose blast radius nobody can see from its type.
type Publisher interface {
	Publish(ctx context.Context, topic string, ev *events.Event) error
}

// Mailboxes is the one question the scheduler asks of the node that holds the
// seats' mailboxes: is this seat's complete? An error means not yet, and the
// fire waits for the next tick rather than being claimed into a mailbox that
// would drop it.
type Mailboxes interface {
	ConfirmMailbox(ctx context.Context, seat uuid.UUID) error
}

// DutyFunc reports whether this node holds the scheduler duty for this tick.
//
// It is CLAIMED PER TICK rather than held, so a node that dies between ticks
// releases the duty by lapsing and needs no failure detector. Nil means no
// fleet: the single node always holds it.
//
// (true, nil) holds, (false, nil) is a peer holding it, and any error is
// UNKNOWN. A tick treats unknown as "do not fire" (fail closed): an unreadable
// lease store says nothing about who holds it, and firing on that puts every
// node back to racing the ledger claim, the duplicated work the duty removes.
type DutyFunc func(ctx context.Context) (bool, error)

// Options configures a [Scheduler]. Everything but the first three,
// ClaimRetention and Fleet has a working default.
type Options struct {
	// Publisher is where fires go. Required.
	Publisher Publisher

	// Fleet is the fleet's time each claim's [Run.FiredAt] is stamped on, so
	// a fire's age reads alike on every node (ADR-0203). Required.
	Fleet fleettime.Clock

	// Org reads the LIVE company, called fresh on every tick so hot reload
	// costs nothing. Required.
	//
	// A function rather than a value because the org is swapped, never
	// edited: holding the pointer would pin a Scheduler to the company that
	// existed when it was built.
	Org func() *org.Organization

	// Ledger is the at-most-once claim. Required — there is no memory
	// default here on purpose: silently accepting no ledger is how a fleet
	// ends up firing every schedule once per node.
	Ledger Claimer

	// ClaimRetention is how long Ledger remembers a claim: in the engine,
	// the fleet's fire retention (coord.FireRetention). Required, and
	// refused when not positive.
	//
	// It bounds which fires a tick judges at all ([Claimer.MinuteClaims]): one
	// older than the ledger's memory reads unclaimed whether it ran or not, so
	// it is not recorded as missed. No default: a guessed retention longer than
	// the real one writes those misses back.
	ClaimRetention time.Duration

	// Marks is where how far the fleet's schedules are settled is kept.
	// Required: with none, a duty that moves loses what its last holder had not
	// settled.
	Marks Marks

	// Activated is when the company [Options.Org] answers was activated, which a
	// schedule this node did not know is judged from. Nil, or a zero instant, is
	// a company nothing dates: a new schedule of it has no past.
	Activated func() time.Time

	// Armed is when the apply that armed this loop was activated: until then the
	// company's schedules were off, so none is judged from before it, whatever a
	// mark lists. Zero is a loop a starting node armed.
	Armed time.Time

	// Zone is the company's clock (ADR-0018), which a schedule that names
	// no zone of its own is evaluated in. Nil is UTC.
	//
	// A function rather than a value for the reason [Options.Org] is one:
	// an apply can move the company's clock, and a zone captured when the
	// loop was armed kept firing the standups on the old one until the
	// loop happened to be re-armed.
	Zone func() *time.Location

	// Tick is the poll interval; zero takes [DefaultTick] and anything at
	// or above [MaxTick] is refused.
	Tick time.Duration

	// Jitter spreads schedules that share a popular cron minute — everyone
	// writes `0 9 * * *`. Each schedule gets a DETERMINISTIC offset in
	// [0, Jitter] derived from its scope and name, so the 9am wave fans out
	// instead of arriving at once.
	//
	// Quantised to whole seconds, because the canonical fire MINUTE is what
	// forms the identity and sub-second spread buys nothing a queue does not
	// already absorb. Zero fires exactly on the minute, which is the
	// default: the concurrency controller already queues a burst fairly, so
	// this is smoothing, not correctness.
	Jitter time.Duration

	// CatchupMin and CatchupMax clamp the missed-tick window.
	CatchupMin time.Duration
	CatchupMax time.Duration

	// Admits gates the tick on config posture — a node that cannot apply
	// the current epoch must not fire the previous company's schedules.
	// Nil always admits.
	//
	// A schedule's fire identity comes from the ORG: its name, its cron, its
	// target seat. A node serving a stale epoch would fire crons that were
	// edited, seats that were deleted, schedules that were removed outright.
	// Unlike a delivery there is no queued copy to fall back on, which is
	// why a shedding tick skips WHOLE rather than firing something and
	// letting a peer sort it out.
	Admits func() bool

	// Duty is the fleet-singleton claim; nil means single-node. See
	// [DutyFunc] and [ClaimDuty].
	Duty DutyFunc

	// Paused reports whether a person has paused a runner seat, named by
	// its derived agent id, so its fire is recorded [OutcomeSkippedPaused]
	// instead of dispatched. Nil pauses nothing.
	//
	// By the agent id derived from the seat's handle (ADR-0013). SKIPPED, not
	// dispatched into the held inbox: a parked fire runs whenever somebody
	// resumes the seat, days late, one per day paused.
	//
	// An ERROR IS UNKNOWN and the fire is DISPATCHED, the opposite of the
	// duty's polarity: a fire reaching a paused seat waits in its held inbox,
	// while one skipped on a failed read is a standup lost for a seat nobody
	// paused.
	Paused func(seat uuid.UUID) (bool, error)

	// Held reports whether whatever runs the engine holds the whole company
	// (ADR-0205), so every fire is recorded [OutcomeSkippedHeld] instead of
	// dispatched, for the reason a paused seat's is. Nil holds nothing. An
	// ERROR IS UNKNOWN and the fire is dispatched, as for [Options.Paused]:
	// a held company's inbox holds it.
	Held func() (bool, error)

	// Mailboxes confirms a runner seat's mailbox before a fire for it is
	// claimed. Nil confirms nothing, and every fire is claimed as before.
	//
	// BEFORE THE CLAIM, because the claim is spent the moment it is
	// written: a fire claimed and then refused at the publish is one no
	// later tick will send. A fire whose seat's mailbox cannot be
	// confirmed is not claimed, and waits for the next tick ([dueFire]).
	Mailboxes Mailboxes

	// FollowUps is the seats' follow-ups, fired on the tick beside the
	// company's schedules through the same checks and dispatch (ADR-0212).
	// Nil fires none.
	FollowUps FollowUps

	// Trace mints the trace context each fire runs under; nil uses a
	// built-in W3C-shaped random minter.
	//
	// A seam rather than a hard dependency because this build has no
	// telemetry package yet. Whatever provides one later wires it here, and
	// nothing else in the scheduler changes.
	Trace func(ctx context.Context) events.TraceContext
}

// Scheduler dispatches role- and unit-scoped recurring work, and the seats'
// follow-ups.
type Scheduler struct {
	pub    Publisher
	fleet  fleettime.Clock
	org    func() *org.Organization
	ledger Claimer
	zone   func() *time.Location
	tick   time.Duration
	jitter time.Duration

	// claimRetention is how long the ledger remembers a claim; see
	// [Options.ClaimRetention].
	claimRetention time.Duration

	catchupMin time.Duration
	catchupMax time.Duration

	// lateMax is how late a fire may be sent: catchupMax, and no less than a
	// handover, since a fire found that late is not a missed one.
	lateMax time.Duration

	admits func() bool
	duty   DutyFunc
	paused func(seat uuid.UUID) (bool, error)
	held   func() (bool, error)
	trace  func(context.Context) events.TraceContext

	mailboxes Mailboxes
	followUps FollowUps

	marks     Marks
	activated func() time.Time
	armed     time.Time

	// handover is how late a fire may be found and still be no missed one: what a
	// duty takes to move, its lease and the tick that then wins it.
	handover time.Duration

	// mu serialises ticks and guards lastTick.
	//
	// Two overlapping ticks would evaluate one window twice; the ledger
	// would absorb the duplicate fires, but the second tick would then
	// advance the window past what the first was still working on. Holding
	// the lock for the whole tick is also what makes Tick safe to call from
	// a test while Run is going.
	mu sync.Mutex

	// lastTick is the last tick that judged, zero before the first and once a
	// peer held the duty.
	lastTick time.Time

	// seen is the activation the last judged tick read.
	seen time.Time

	// standings is how far each schedule is judged, by its id, nil where this node
	// has to read the mark first; mark is the mark as this node last read or wrote
	// it, and unmarked whether it settled a fire since.
	standings map[string]standing
	// judged is the schedules the last judged tick read.
	judged   []judged
	mark     coord.FireMark
	unmarked bool

	// waiting is every fire a tick found due and could not settle, each
	// runner's in the order they were found.
	waiting []dueFire

	// missed is every fire found too late to send and not recorded yet.
	missed []missed

	// behind is the runners whose last fire had to wait, by the tick it did,
	// which each tick takes after the others ([Scheduler.note]).
	behind map[string]time.Time

	// confirmed is each seat's mailbox as this tick was told of it.
	confirmed map[uuid.UUID]error

	// stuck is a settled fire this tick tried to end and could not ([Scheduler.end]).
	stuck bool
}

// Errors from [New]. Each names a wiring mistake that would otherwise present
// as a company whose schedules quietly never run.
var (
	ErrNoPublisher = errors.New("schedule: no publisher")
	ErrNoOrg       = errors.New("schedule: no org provider")
	ErrNoLedger    = errors.New("schedule: no dispatch ledger")
	ErrNoMarks     = errors.New("schedule: no store for how far the schedules are settled")
	ErrTickTooLong = errors.New("schedule: tick interval is a minute or more")

	ErrNoClaimRetention = errors.New("schedule: no claim retention for the dispatch ledger")
	// ErrNoFleetTime is a scheduler or a [Manual] built with no fleet time to
	// stamp its claims on.
	ErrNoFleetTime = errors.New("schedule: no fleet time to stamp the dispatch ledger's fires on")
)

// New builds a Scheduler, applying defaults and refusing an unusable wiring.
func New(opts Options) (*Scheduler, error) {
	switch {
	case opts.Publisher == nil:
		return nil, ErrNoPublisher
	case opts.Org == nil:
		return nil, ErrNoOrg
	case opts.Ledger == nil:
		// Refused rather than defaulted to the memory twin. A scheduler
		// with a process-local claim looks identical to a correct one until
		// there are two nodes, and then every company gets two standups.
		return nil, ErrNoLedger
	case opts.Marks == nil:
		return nil, ErrNoMarks
	case opts.ClaimRetention <= 0:
		return nil, fmt.Errorf("%w: got %v; set Options.ClaimRetention to how long the ledger "+
			"keeps a claim (the engine passes coord.FireRetention)", ErrNoClaimRetention, opts.ClaimRetention)
	case opts.Fleet.IsZero():
		return nil, fmt.Errorf("%w: set Options.Fleet (the engine passes its FleetTime)", ErrNoFleetTime)
	case opts.Tick >= MaxTick:
		return nil, fmt.Errorf("%w: %v — cron fires at minute granularity, so a tick that "+
			"long steps over fires rather than delaying them", ErrTickTooLong, opts.Tick)
	}

	s := &Scheduler{
		pub:        opts.Publisher,
		fleet:      opts.Fleet,
		org:        opts.Org,
		ledger:     opts.Ledger,
		zone:       opts.Zone,
		tick:       durOr(opts.Tick, DefaultTick),
		jitter:     max(opts.Jitter, 0),
		catchupMin: durOr(opts.CatchupMin, DefaultCatchupMin),
		catchupMax: durOr(opts.CatchupMax, DefaultCatchupMax),
		admits:     opts.Admits,
		duty:       opts.Duty,
		paused:     opts.Paused,
		held:       opts.Held,
		trace:      cmpOrFunc(opts.Trace, newTrace),
		mailboxes:  opts.Mailboxes,
		followUps:  opts.FollowUps,
		marks:      opts.Marks,
		activated:  opts.Activated,
		armed:      opts.Armed,
		behind:     map[string]time.Time{},
		confirmed:  map[uuid.UUID]error{},

		claimRetention: opts.ClaimRetention,
	}
	// A max below the min is a config the operator did not mean; taking the
	// min is the conservative reading, since it can only shorten the window
	// in which a missed fire is replayed.
	s.catchupMax = max(s.catchupMax, s.catchupMin)
	s.handover = DutyTTL(s.tick) + s.tick
	s.lateMax = max(s.catchupMax, s.handover)
	return s, nil
}

// Run ticks until ctx is done.
//
// It has no failure mode of its own and so returns nothing: every failure a
// tick can have belongs to ONE schedule and is logged there, because one
// broken cron must not stop the other nineteen. A caller wanting an errgroup
// signature wraps it.
//
// The first tick lands one interval in, not immediately. That is deliberate:
// the first tick is the one that evaluates missed-tick catchup, and running it
// before the rest of the engine has come up would dispatch into a queue whose
// subscriptions do not exist yet.
func (s *Scheduler) Run(ctx context.Context) {
	log.InfoContext(ctx, "scheduler_started",
		"tick_seconds", s.tick.Seconds(),
		"company_timezone", s.companyZone().String(),
		"jitter_seconds", s.jitter.Seconds(),
		"fleet_singleton", s.duty != nil)
	ticker := time.NewTicker(s.tick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			log.InfoContext(ctx, "scheduler_stopped")
			return
		case <-ticker.C:
			s.Tick(ctx, time.Time{})
		}
	}
}

// RetentionFloor is the shortest retention the dispatch ledger may be swept
// with, and exists so a sweeper can ask rather than assume.
//
// It is how late a fire may be sent. Anything a tick could still evaluate must
// still have its row: deleting one inside the window does not merely lose
// history, it lets that fire run a second time.
func (s *Scheduler) RetentionFloor() time.Duration { return s.lateMax }

// Tick evaluates every schedule once, and every follow-up a seat scheduled of
// itself, and dispatches what is due, returning how many fires were
// published.
//
// A zero `now` reads the clock. Exposed so a caller can drive a tick without
// waiting on the interval, and so tests do not have to sleep through one.
func (s *Scheduler) Tick(ctx context.Context, at time.Time) int {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.admits != nil && !s.admits() {
		// Deliberately WITHOUT advancing lastTick or the mark: the skipped
		// window stays open, so once this node converges it judges it. Anything
		// a peer already fired is absorbed by the ledger claim.
		log.InfoContext(ctx, "scheduler_tick_shed")
		return 0
	}

	held, err := s.holdsDuty(ctx)
	if err != nil {
		log.ErrorContext(ctx, "scheduler_duty_claim_failed", "error", err)
		return 0
	}
	if !held {
		// A PEER JUDGES FROM HERE, starting at the mark, which stands before
		// every fire this node had not settled, and takes over what it claimed.
		// So it keeps only a fire it has dealt with, whose claim is still to be
		// ended: left open, the peer would deal with it again.
		s.lastTick, s.standings = time.Time{}, nil
		s.waiting = slices.DeleteFunc(s.waiting, dueFire.pending)
		s.dropPendingMisses()
		if len(s.waiting)+len(s.missed) == 0 {
			log.DebugContext(ctx, "scheduler_tick_not_this_node")
			return 0
		}
	}

	if at.IsZero() {
		at = now()
	} else {
		at = at.UTC()
	}

	clear(s.confirmed)
	s.stuck = false
	maps.DeleteFunc(s.behind, func(_ string, since time.Time) bool { return at.Sub(since) > s.lateMax })

	// THE COMPANY, THEN WHEN IT WAS ACTIVATED: an apply between the two dates it
	// late, which records too little, never a miss a schedule did not have.
	company := s.org()
	activated := s.activation()
	entries := Entries(company)
	s.refreshWaiting(company, entries)
	asking, cancel := context.WithTimeout(ctx, claimBudget)
	defer cancel()
	var schedules []judged
	judging := false
	if held {
		// THE CLOCK IS READ ONCE PER TICK, beside the org: every schedule one
		// tick evaluates is evaluated against the same company, so an apply
		// landing mid-tick cannot put half of them on one clock and half on
		// the next.
		schedules = s.judge(ctx, company, s.companyZone(), entries)
		if judging = s.open(asking, schedules, activated, at); judging {
			s.evaluate(ctx, company, schedules, at)
			s.lastTick, s.seen = at, activated
		}
	}

	fired := s.settleWaiting(asking, company, at)
	if judging {
		s.moveMark(ctx, schedules, at)
	}
	if held {
		// A FOLLOW-UP WAITS IN ITS OWN ROW, which stays due until its fire is
		// recorded, so one this tick could not send is read again by the next.
		fired += s.fireFollowUps(ctx, company, at)
	}
	return fired
}

// dueFire is a fire a tick found due and has not settled (package doc, "A fire
// that cannot be settled yet waits").
type dueFire struct {
	entry Entry
	// handle is the runner, empty for one to record as missed ([missed]).
	handle string
	at     time.Time
	// claim is the id every claim of this fire is made under ([Run.ClaimID])
	// and every send of it carries ([dispatch.eventID]).
	claim uuid.UUID
	// claimed is a claim this node was granted, or took over, so only the
	// publish or the record is left.
	claimed bool
	// waited is a fire an earlier tick left, which a peer may have dealt with since.
	waited bool
	// tried is a publish made of it, here or by whoever this node took it over
	// from, so the seat may have run it.
	tried bool
	// decided is the skip a claim taken over was made for.
	decided Outcome
	// done is what became of it where only its row or its claim's end is still to be
	// written, and ending the tick that first tried again ([Scheduler.end]).
	done   *Run
	ending time.Time
	// trace is what every send of it runs under, minted for the first: the one
	// that landed is not known to be the last, and the history finds the turn
	// by it.
	trace events.TraceContext
	// unhandled is the skips a fire found too late is still to be recorded as, one
	// for each runner it names or one of none for them all, nil until the minute
	// is asked, and again once a claim of one is not known to have landed.
	unhandled []dueFire
}

// takeOver makes f the fire an open claim was made for: its id, its trace and,
// where its maker had decided on a skip, that skip.
func (f *dueFire) takeOver(open Run) {
	f.claim, f.claimed = open.ClaimID, true
	f.trace, f.tried = events.TraceContext{TraceID: open.TraceID, SpanID: open.SpanID}, open.TraceID != ""
	if open.Outcome != OutcomeFired {
		f.decided = open.Outcome
	}
}

// unfinished reports whether held is a claim to take over: open, and for
// something this build does. One for anything else is said, since the mark goes
// past it here.
func unfinished(ctx context.Context, held Run) bool {
	switch held.Outcome {
	case OutcomeFired, OutcomeSkippedCatchup, OutcomeSkippedPaused, OutcomeSkippedHeld:
		return held.Open
	}
	if held.Open {
		log.WarnContext(ctx, "schedule_claim_not_known", "schedule", held.ScheduleName, "scope_id", held.ScopeID,
			"handle", held.TargetHandle, "fire_label", held.FireLabel, "outcome", string(held.Outcome),
			"detail", "a newer build claimed this fire for something this one does not do and did not finish it, "+
				"so it is left as it is")
	}
	return false
}

// missed is a stretch of one schedule's fires found too late to send, each still
// to be recorded.
//
// HELD AS A STRETCH, its oldest fire alone worked out: a week's outage of a few
// hundred busy schedules is most of a million fires, and holding each took a tick
// most of its budget before it settled one.
type missed struct {
	// head is the oldest, naming no runner.
	head dueFire
	// expr on loc's clock finds the ones after it, up to until.
	expr  cron.Expr
	loc   *time.Location
	until time.Time
}

// next moves the head to the first fire after at, reporting whether there is one.
func (m *missed) next(at time.Time) bool {
	first, ok := m.expr.First(at, m.until, m.loc)
	m.head = dueFire{entry: m.head.entry, at: first, claim: uuid.New()}
	return ok
}

// pending reports whether f is still to be dealt with, not only its claim to end.
func (f dueFire) pending() bool { return f.done == nil }

// rank puts what is still to be sent before what is only to be ended.
func (f dueFire) rank() int {
	if f.pending() {
		return 0
	}
	return 1
}

// dropPendingMisses leaves of what was missed only the skips this node recorded and
// whose claim is still to be ended. Every other lies past the mark, for whoever
// judges from there.
func (s *Scheduler) dropPendingMisses() {
	kept := s.missed[:0]
	for _, m := range s.missed {
		if m.dropPending() {
			kept = append(kept, m)
		}
	}
	s.missed = kept
}

// dropPending is [Scheduler.dropPendingMisses] of one stretch, reporting whether
// anything of it is left.
func (m *missed) dropPending() bool {
	m.head.unhandled, m.until = slices.DeleteFunc(m.head.unhandled, dueFire.pending), m.head.at
	return len(m.head.unhandled) > 0
}

// fireOutcome is what one runner's fire came to.
type fireOutcome int

const (
	// fireNotSent is a fire that was not dispatched and needs nothing more:
	// claimed elsewhere, recorded skipped or unresolvable.
	fireNotSent fireOutcome = iota
	// fireSent is a fire claimed and published.
	fireSent
	// fireWaits is a fire the next tick tries again: its seat's mailbox could
	// not be confirmed, or its claim or its publish went unanswered.
	fireWaits
)

// refreshWaiting reads each waiting fire's schedule again from the live company,
// as a tick reads every schedule: one that was removed or switched off, or that
// the runner no longer runs, does not fire. What is dealt with stays until its row
// is written and its claim ended: no edit undoes a fire that was sent.
func (s *Scheduler) refreshWaiting(company *org.Organization, entries []Entry) {
	if len(s.waiting)+len(s.missed) == 0 {
		return
	}
	live := make(map[FireMinute]Entry, len(entries))
	for _, e := range entries {
		live[e.fireKey("", "").FireMinute] = e
	}
	kept := s.waiting[:0]
	for _, f := range s.waiting {
		if f.pending() {
			e, declared := live[f.entry.fireKey("", "").FireMinute]
			if !declared || !e.Schedule.IsEnabled() || !slices.Contains(e.Runners(company), f.handle) {
				continue
			}
			f.entry = e
		}
		kept = append(kept, f)
	}
	s.waiting = kept
	stretches := s.missed[:0]
	for _, m := range s.missed {
		if e, declared := live[m.head.entry.fireKey("", "").FireMinute]; declared && e.Schedule.IsEnabled() {
			m.head.entry = e
		} else if !m.dropPending() {
			continue
		}
		stretches = append(stretches, m)
	}
	s.missed = stretches
}

// settleWaiting settles every waiting fire it can within ctx, returning
// how many it published; the rest wait for the next tick. Waiting fires of one
// schedule reach the seat together and run once, the rest superseded
// ([FirePartition]).
//
// WHAT IS SENT COMES FIRST: a week's gap of a schedule due every minute is ten
// thousand rows to record, and no seat waits behind them ([Scheduler.settleMissed]),
// nor behind a fire that is only to be ended.
func (s *Scheduler) settleWaiting(ctx context.Context, company *org.Organization, at time.Time) int {
	slices.SortStableFunc(s.waiting, func(a, b dueFire) int {
		return cmp.Or(a.rank()-b.rank(), s.order(a.handle, b.handle))
	})
	fired := 0
	var kept []dueFire
	unsettled := map[FireMinute]bool{}
	for i, f := range s.waiting {
		if ctx.Err() != nil {
			kept = append(kept, s.waiting[i:]...)
			break
		}
		minute := f.entry.fireKey(FireLabel(f.at), "").FireMinute
		out := s.note(f.handle, at, s.settle(ctx, company, &f, at))
		if out == fireSent {
			fired++
		}
		if out == fireWaits || f.done != nil {
			kept, unsettled[minute] = append(kept, f), true
		}
	}
	for i := range kept {
		kept[i].waited = true
	}
	s.waiting = kept
	if len(kept) > 0 {
		log.InfoContext(ctx, "schedule_fires_wait", "waiting", len(kept),
			"detail", "a runner seat's mailbox could not be confirmed, or the coordination store or the "+
				"seat's inbox did not answer; the next tick tries these fires again")
	}
	s.settleMissed(ctx, company, at, unsettled)
	return fired
}

// settleMissed records the fires that were missed, the oldest of every schedule's
// first, so the mark moves with them, as many as ctx leaves time for and none once a
// settled one could not be ended. unsettled is the minutes a runner's own fire still
// waits on: who missed one of those is known once that fire is settled, so its
// schedule waits too.
func (s *Scheduler) settleMissed(ctx context.Context, company *org.Organization, at time.Time,
	unsettled map[FireMinute]bool) {

	var waits []missed
	for len(s.missed) > 0 && ctx.Err() == nil && !s.stuck {
		oldest := 0
		for i := range s.missed {
			if s.missed[i].head.at.Before(s.missed[oldest].head.at) {
				oldest = i
			}
		}
		m := &s.missed[oldest]
		f := &m.head
		// PAST WHAT THE LEDGER REMEMBERS a fire reads unclaimed whether it ran or
		// not, so it is not judged.
		forgotten := at.Add(-s.jitterFor(f.entry.ScopeID, f.entry.Schedule.Name) - s.claimRetention)
		more := false
		switch {
		case !f.at.After(forgotten):
			more = m.next(forgotten)
		case unsettled[f.entry.fireKey(FireLabel(f.at), "").FireMinute],
			s.recordMissed(ctx, company, f, at) == fireWaits:
			waits = append(waits, *m)
		default:
			more = m.next(f.at)
		}
		if !more {
			s.missed = slices.Delete(s.missed, oldest, oldest+1)
		}
	}
	s.missed = append(waits, s.missed...)
	if len(s.missed) > 0 {
		log.InfoContext(ctx, "schedule_misses_wait", "schedules", len(s.missed),
			"oldest", slices.MinFunc(s.missed, func(a, b missed) int { return a.head.at.Compare(b.head.at) }).head.at,
			"detail", "fires these schedules missed are not in the history yet: there were more than one tick "+
				"records, or the coordination store or this node's history did not take one; the next tick goes on with the oldest")
	}
}

// note marks a runner whose fire had to wait on the tick at at, which puts it
// behind the others on the next, until a tick that sends its fires and holds up
// none.
func (s *Scheduler) note(handle string, at time.Time, out fireOutcome) fireOutcome {
	switch {
	case out == fireWaits:
		s.behind[handle] = at
	case out == fireSent && !s.behind[handle].Equal(at):
		delete(s.behind, handle)
	}
	return out
}

// order compares two runners by whose turn it is: one with nothing waiting
// first, then by the tick each last had to wait on, so what takes one tick's
// whole budget is the last thing the next one tries.
func (s *Scheduler) order(a, b string) int { return s.behind[a].Compare(s.behind[b]) }

// confirmMailbox confirms a runner seat's mailbox, asked ONCE A TICK: one whose
// check hangs would take the budget again for each of the seat's fires.
func (s *Scheduler) confirmMailbox(ctx context.Context, seat uuid.UUID, handle string) error {
	if s.mailboxes == nil {
		return nil
	}
	answer, asked := s.confirmed[seat]
	if !asked {
		if answer = s.mailboxes.ConfirmMailbox(ctx, seat); answer != nil {
			log.WarnContext(ctx, "schedule_fire_deferred", "handle", handle, "error", answer,
				"detail", "the runner seat's mailbox could not be confirmed, so none of its fires was "+
					"claimed; the next tick tries them again")
		}
		s.confirmed[seat] = answer
	}
	return answer
}

// settle sends one runner's fire, or records it missed where it is older than a
// fire may run late: asked before its seat's mailbox, which recording needs none of.
func (s *Scheduler) settle(ctx context.Context, company *org.Organization, f *dueFire, at time.Time) fireOutcome {
	// ON THE EFFECTIVE INSTANT, as [Scheduler.due]: a jitter is not lateness.
	switch late := at.Sub(f.at) - s.jitterFor(f.entry.ScopeID, f.entry.Schedule.Name); {
	case late >= s.claimRetention:
		// PAST WHAT THE LEDGER REMEMBERS it reads unclaimed whether it ran or
		// not, so it is neither run nor judged.
		f.done = nil
		return fireNotSent
	case f.done != nil:
		s.end(ctx, f, at)
		return fireNotSent
	case late > s.lateMax:
		return s.skip(ctx, f, OutcomeSkippedCatchup)
	}
	return s.fire(ctx, company, f)
}

// end writes what is left of a fire that is dealt with, its row and then its claim's
// end, and clears f.done once nothing is.
//
// A ROW THE HISTORY DOES NOT TAKE IS WRITTEN AGAIN for as long as a fire may run
// late, and the claim stays open and the mark before it meanwhile, so the duty's next
// holder can write it: for a missed fire that row is all there is. After that the
// claim is ended without it, or a node whose disk stays broken would hold every later
// miss back. ONE A TICK, while it fails: a broken history fails for each.
func (s *Scheduler) end(ctx context.Context, f *dueFire, at time.Time) {
	if f.ending.IsZero() {
		f.ending = at
	}
	again := at.Sub(f.ending) < s.lateMax
	switch {
	case again && s.stuck:
	case record(ctx, s.ledger, *f.done, again):
		f.done = nil
	default:
		s.stuck = true
	}
}

// evaluate adds every fire that came due since each schedule was last judged to
// what waits, but one that waits already: a window opened from the mark again
// holds the fires this node had not settled.
func (s *Scheduler) evaluate(ctx context.Context, company *org.Organization, schedules []judged, at time.Time) {
	waits := make(map[FireKey]bool, len(s.waiting))
	for _, f := range s.waiting {
		waits[f.entry.fireKey(FireLabel(f.at), f.handle)] = true
	}
	for _, j := range schedules {
		sent, stretches := s.due(ctx, company, j, at)
		s.missed = append(s.missed, stretches...)
		for _, f := range sent {
			if !waits[f.entry.fireKey(FireLabel(f.at), f.handle)] {
				s.waiting = append(s.waiting, f)
			}
		}
	}
	s.unmarked = s.unmarked || len(s.waiting)+len(s.missed) > 0
}

// due is the fires of one schedule that came due since it was last judged: one
// for each runner of a fire to send, and the stretches of those missed.
//
// SENT is a fire no later than a handover takes, which nobody missed, and the
// newest one within the catchup window where the schedule catches up: a company
// that was down for a day does not want yesterday's standups. Every other is
// recorded, or nobody could tell it from one that ran.
//
// The jitter shifts each schedule's EFFECTIVE firing instant by a
// deterministic offset so a popular cron minute does not stampede. The
// canonical, unshifted fire time is what forms the identity, so dedupe is
// unaffected and two nodes with the same config compute the same offset.
func (s *Scheduler) due(ctx context.Context, company *org.Organization, j judged, at time.Time) (
	[]dueFire, []missed) {

	stands := s.standings[j.id]
	until := at.Add(-j.jitter)
	// PAST WHAT THE LEDGER REMEMBERS a fire is not judged: it reads unclaimed
	// whether it ran or not, and recording it as missed wrote a skip beside a
	// monthly report that went out a fortnight ago.
	floor := until.Add(-s.claimRetention)
	if !until.After(later(stands.through, floor)) {
		return nil, nil
	}
	type stretch struct {
		former
		until time.Time
	}
	judging := []stretch{{former{j.expr, j.loc, stands.through}, until}}
	if stands.was != nil {
		judging = []stretch{{*stands.was, stands.through}, judging[0]}
	}
	stands.through, stands.was = until, nil
	s.standings[j.id] = stands

	// THE NEWEST ARE SENT, so none that is older than any may be is worked out.
	sch := j.entry.Schedule
	var fires []missed
	for _, w := range judging {
		for _, ft := range w.expr.FireTimes(later(later(w.through, floor), until.Add(-s.lateMax-time.Second)), w.until, w.loc) {
			fires = append(fires, missed{expr: w.expr, loc: w.loc, head: dueFire{entry: j.entry, at: ft}})
		}
	}
	first := len(fires)
	for first > 0 {
		f := fires[first-1]
		late := until.Sub(f.head.at)
		if late > s.handover && (first < len(fires) || !sch.CatchesUp() ||
			late > s.catchupWindow(f.expr, f.loc, until)) {
			break
		}
		first--
	}
	missedTo := until
	if first < len(fires) {
		missedTo = fires[first].head.at.Add(-time.Second)
	}
	var stretches []missed
	for _, w := range judging {
		m := missed{expr: w.expr, loc: w.loc, until: earlier(w.until, missedTo), head: dueFire{entry: j.entry}}
		if m.next(later(w.through, floor)) {
			stretches = append(stretches, m)
		}
	}

	runners := j.entry.Runners(company)
	if len(runners) == 0 {
		// NOBODY MISSES A FIRE THAT WOULD WAKE NOBODY, found in time or late.
		if first < len(fires) || len(stretches) > 0 {
			log.WarnContext(ctx, "schedule_no_runners", "schedule", sch.Name, "scope_type", j.entry.Scope,
				"scope", j.entry.ScopeName, "scope_id", j.entry.ScopeID, "target", sch.Target)
		}
		return nil, nil
	}
	var found []dueFire
	for _, f := range fires[first:] {
		for _, handle := range runners {
			// One member's failure never aborts the fan-out: each runner
			// has its own identity in the ledger, so a slow or broken seat
			// cannot suppress its colleagues' standups.
			found = append(found, dueFire{entry: j.entry, handle: handle, at: f.head.at, claim: uuid.New()})
		}
	}
	return found, stretches
}

// catchupWindow is half the schedule's own period, clamped.
//
// Half, because a fire more than half a period old is closer to the NEXT one
// than to the one it would replay — running it then would put two fires within
// half a period of each other, which is exactly what a period is meant to
// prevent. It is a bounded heuristic and says so: for an irregular cadence
// (`0 9 * * 1,5`) the interval between the next two fires approximates the
// period rather than equalling it.
func (s *Scheduler) catchupWindow(expr cron.Expr, loc *time.Location, ref time.Time) time.Duration {
	t1, ok := expr.Next(ref, loc)
	if !ok {
		return s.catchupMin
	}
	t2, ok := expr.Next(t1, loc)
	if !ok {
		return s.catchupMin
	}
	return min(max(t2.Sub(t1)/2, s.catchupMin), s.catchupMax)
}

// jitterFor is a schedule's deterministic offset within the jitter window.
//
// Derived from the scope and name rather than randomised, so every node
// computes the same offset for the same schedule — a random one would put two
// nodes' effective windows out of step and let a fire fall between them.
func (s *Scheduler) jitterFor(scopeID, name string) time.Duration {
	seconds := int64(s.jitter / time.Second)
	if seconds <= 0 {
		return 0
	}
	digest := sha256.Sum256([]byte(scopeID + ":" + name))
	// Masked to 63 bits so the modulus operates on a non-negative value; a
	// signed conversion of the raw eight bytes is negative half the time.
	n := int64(binary.BigEndian.Uint64(digest[:8]) &^ (1 << 63))
	return time.Duration(n%(seconds+1)) * time.Second
}

// fire claims one dispatch and publishes it, reporting whether it went out.
func (s *Scheduler) fire(ctx context.Context, company *org.Organization, f *dueFire) fireOutcome {
	e, handle := f.entry, f.handle
	// The runner is resolved from the ORG, never from a local agent pool. A
	// schedule fires into a seat's inbox and the node that OWNS that seat
	// consumes it, which is usually not the node whose tick won the duty.
	// Asking a pool made a fire conditional on the runner happening to run
	// here — every node reached the same conclusion, and the schedule simply
	// never ran.
	seat := company.AgentSeatByHandle(handle)
	if seat == nil {
		// A handle naming no agent seat in the current org: a decommissioned
		// role, or a config edit that landed between runner resolution and
		// this call. Do NOT claim — a later tick against a corrected org
		// should still be able to fire.
		log.WarnContext(ctx, "schedule_runner_not_found", "handle", handle,
			"schedule", e.Schedule.Name, "scope", e.ScopeName, "scope_id", e.ScopeID)
		return fireNotSent
	}
	agentID, ok := company.AgentIDFor(seat)
	if !ok {
		log.WarnContext(ctx, "schedule_runner_not_found", "handle", handle,
			"schedule", e.Schedule.Name, "scope", e.ScopeName, "scope_id", e.ScopeID,
			"reason", "the seat has no derivable agent id")
		return fireNotSent
	}

	if companyHeld(ctx, s.held, e.Schedule.Name, handle) {
		return s.skip(ctx, f, OutcomeSkippedHeld)
	}
	if s.pausedSeat(ctx, agentID, handle, e.Schedule.Name) {
		return s.skip(ctx, f, OutcomeSkippedPaused)
	}
	// THE MAILBOX BEFORE THE CLAIM: see [Options.Mailboxes].
	if s.confirmMailbox(ctx, agentID, handle) != nil {
		return fireWaits
	}
	if f.trace.TraceID == "" {
		f.trace = s.trace(ctx)
	}
	if out, ours := s.claim(ctx, f, OutcomeFired); !ours {
		return out
	}
	if f.decided != "" {
		return s.skip(ctx, f, f.decided)
	}
	d := e.dispatch(seat, agentID, e.fireKey(FireLabel(f.at), handle), f.at, OutcomeFired, "")
	d.claim, d.trace, d.open = f.claim, f.trace, true
	f.tried = true
	sent := s.dispatcher().send(ctx, d)
	if sent.status != dispatchSent {
		return fireWaits
	}
	f.done = sent.unfinished
	return fireSent
}

// claim makes f this node's to settle as outcome, and says what it came to where
// it is not: claimed now or on an earlier tick, or taken over from a claim nobody
// finished.
//
// A FIRE THAT WAITED MAY BE MISSED BY NOW: the duty can leave and come back between
// two ticks, and the skip a peer claimed meanwhile names no runner, so it refuses
// no runner's claim. The minute is asked first, and where the peer did not finish
// that skip the fire is judged as missed, which does ([Scheduler.recordMissed]). A
// node that stands still within one tick, between finding a fire and claiming it, is
// not caught by this: its fire can be in the history both as missed and as sent.
func (s *Scheduler) claim(ctx context.Context, f *dueFire, outcome Outcome) (fireOutcome, bool) {
	if f.claimed {
		return fireNotSent, true
	}
	key := f.entry.fireKey(FireLabel(f.at), f.handle)
	unknown := func(err error) (fireOutcome, bool) {
		log.ErrorContext(ctx, "schedule_claim_failed", "schedule", key.ScheduleName, "scope_type", key.Scope,
			"handle", key.TargetHandle, "fire_label", key.FireLabel, "outcome", string(outcome), "error", err)
		return fireWaits, false
	}
	if f.waited {
		held, err := s.ledger.MinuteClaims(ctx, key.FireMinute)
		if err != nil {
			return unknown(err)
		}
		for _, h := range held {
			if h.TargetHandle != "" {
				continue
			}
			if unfinished(ctx, h) {
				s.missed = append(s.missed, missed{until: f.at,
					head: dueFire{entry: f.entry, at: f.at, claim: uuid.New()}})
			}
			return fireNotSent, false
		}
	}
	won, err := s.ledger.Claim(ctx, s.run(f, outcome))
	if err != nil {
		return unknown(err)
	}
	if won {
		f.claimed = true
		return fireNotSent, true
	}
	held, err := s.ledger.MinuteClaims(ctx, key.FireMinute)
	if err != nil {
		return unknown(err)
	}
	for _, h := range held {
		if h.TargetHandle == f.handle && unfinished(ctx, h) {
			f.takeOver(h)
			return fireNotSent, true
		}
	}
	return fireNotSent, false
}

// run is f as the ledger keeps it under outcome, stamped now. A skip names a trace
// only where the fire may have run, by which the history finds its turn.
func (s *Scheduler) run(f *dueFire, outcome Outcome) Run {
	run := Run{FireKey: f.entry.fireKey(FireLabel(f.at), f.handle), ClaimID: f.claim, Open: true,
		ScheduledAt: f.at, FiredAt: s.fleet.Started(), Outcome: outcome}
	if outcome == OutcomeFired || f.tried {
		run.TraceID, run.SpanID = f.trace.TraceID, f.trace.SpanID
	}
	return run
}

// dispatcher is the half of a fire the tick and a person's ask share: the
// claim, and the publish it admits.
func (s *Scheduler) dispatcher() dispatcher {
	return dispatcher{pub: s.pub, ledger: s.ledger, fleet: s.fleet, trace: s.trace}
}

// dispatcher claims one fire and publishes it.
//
// ONE IMPLEMENTATION for a cron tick's fire and for a run a person asked for
// ([Manual]), so the two cannot disagree about what a fire is: the claim
// before the publish, the trace each run gets, the conversation it is stamped
// with and the record of it are written once.
type dispatcher struct {
	pub    Publisher
	ledger Claimer
	fleet  fleettime.Clock
	trace  func(context.Context) events.TraceContext
}

// dispatch is one fire to send: its identity, the runner seat as the caller
// resolved it from the org, and the wake it hands the seat. A schedule's
// ([Entry.dispatch]) and a follow-up's ([followUpDispatch]) are built apart
// and sent alike.
type dispatch struct {
	// key is the fire's identity in the ledger, runner included: its label
	// is [FireLabel] for a tick, [ManualFireLabel] for an ask, and a
	// follow-up's ([FollowUpLabel]).
	key FireKey
	// scopeName is the scope as a person reads it: the seat's handle or the
	// unit's key.
	scopeName string
	seat      *org.Role
	agentID   uuid.UUID
	// at is the instant the fire stands for: the tick it was due at, or the
	// moment a person asked.
	at time.Time
	// outcome is what the ledger records the fire as: [OutcomeFired] for a
	// tick, [OutcomeFiredManually] for an ask.
	outcome Outcome
	// requestedBy is the person who asked for the run, empty for a tick.
	requestedBy string
	// task is the wake's own ask; the dispatcher stamps the fire's run id,
	// seat and instant on it.
	task types.TaskAssigned
	// partition and conversation are the keys the wake is stamped with.
	partition, conversation string
	// eventID is the id every send of the wake carries, so the completion
	// ledger runs one turn for all of them: a follow-up's is derived from its
	// key ([FollowUpEventID]), and nil is its claim's.
	eventID uuid.UUID
	// claim is the id the claim is made under ([Run.ClaimID]); nil for a
	// fresh one, where an unanswered claim is not asked again under its own.
	claim uuid.UUID
	// trace is what the run is sent under; the zero one is minted here.
	trace events.TraceContext
	// open is a claim to end once the run is sent ([Run.Open]).
	open bool
}

// fireKey is one fire of e under label, addressed to handle.
func (e Entry) fireKey(label, handle string) FireKey {
	return FireKey{FireMinute: FireMinute{Scope: e.Scope, ScopeID: e.ScopeID, ScheduleName: e.Schedule.Name,
		FireLabel: label}, TargetHandle: handle}
}

// dispatch is e's fire under key to seat, standing for at.
func (e Entry) dispatch(seat *org.Role, agentID uuid.UUID, key FireKey, at time.Time, outcome Outcome,
	requestedBy string) dispatch {
	// ONE CONVERSATION PER SCHEDULE, stamped as both keys: the partition, so
	// fires that wait in the seat's inbox together reach it together and run
	// once, and the identity, so each fire's turn continues the session the
	// schedule's last fire left on this seat. See [FirePartition].
	conversation := FirePartition(e)
	return dispatch{key: key, scopeName: e.ScopeName, seat: seat, agentID: agentID, at: at,
		outcome: outcome, requestedBy: requestedBy, partition: conversation, conversation: conversation,
		task: types.TaskAssigned{
			Description: e.Schedule.Task, Schedule: e.Schedule.Name, ScopeType: e.Scope, ScopeID: e.ScopeID,
			RequestedBy: requestedBy, TimeoutSeconds: int(e.Schedule.Timeout() / time.Second),
		}}
}

// dispatchStatus is what became of one dispatch.
type dispatchStatus int

const (
	// dispatchSent is a fire claimed and published.
	dispatchSent dispatchStatus = iota
	// dispatchHeld is a fire whose identity was already claimed: a peer's
	// tick, a run before a restart, or the same ask made again.
	dispatchHeld
	// dispatchClaimUnknown is a claim the ledger could not answer. Nothing
	// was sent.
	dispatchClaimUnknown
	// dispatchPublishFailed is a fire claimed whose publish failed: the claim
	// is this one's, and the broker may or may not hold the event.
	dispatchPublishFailed
)

// dispatched is a dispatch's answer: what became of it, and the trace and run
// id it was sent under where it was claimed.
type dispatched struct {
	status  dispatchStatus
	traceID string
	runID   string
	// unfinished is a run sent whose row or claim's end is still to be written.
	unfinished *Run
}

func (d dispatcher) dispatch(ctx context.Context, f dispatch) dispatched {
	k := f.key
	// Each dispatched run gets its OWN trace, detached from the tick, so the
	// ledger row and exactly this turn's calls are linked. The TaskAssigned
	// carries it and the agent's turn restores it.
	if f.trace == (events.TraceContext{}) {
		f.trace = d.trace(ctx)
	}
	if f.claim == uuid.Nil {
		f.claim = uuid.New()
	}
	claimed, err := d.ledger.Claim(ctx, d.run(f))
	if err != nil {
		// Unknown, and the fail-closed direction is to skip: firing on an
		// unreadable ledger is how one fire becomes N.
		log.ErrorContext(ctx, "schedule_claim_failed", "schedule", k.ScheduleName, "scope_type", k.Scope,
			"handle", k.TargetHandle, "fire_label", k.FireLabel, "error", err)
		return dispatched{status: dispatchClaimUnknown}
	}
	if !claimed {
		return dispatched{status: dispatchHeld}
	}
	return d.send(ctx, f)
}

// run is f as the ledger keeps it, stamped now.
func (d dispatcher) run(f dispatch) Run {
	return Run{FireKey: f.key, ClaimID: f.claim, Open: f.open, ScheduledAt: f.at, FiredAt: d.fleet.Started(),
		Outcome: f.outcome, TraceID: f.trace.TraceID, SpanID: f.trace.SpanID}
}

// record writes what became of a claimed fire to this node's history and ends its
// claim, reporting whether that is done: once it is so, and whatever has ended the
// tick since, within [recordBudget]. A row that cannot be written leaves an open claim
// open where again says somebody comes back to it, and costs the fire nothing.
func record(ctx context.Context, ledger Claimer, run Run, again bool) bool {
	writing, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordBudget)
	defer cancel()
	if err := ledger.Record(writing, run); err != nil {
		again = again && run.Open
		detail := "the fire is settled; only this node's history lacks its row"
		if again {
			detail = "the fire is settled; a later tick writes its row again"
		}
		log.WarnContext(ctx, "scheduled_run_not_recorded", "schedule", run.ScheduleName,
			"scope_id", run.ScopeID, "handle", run.TargetHandle, "fire_label", run.FireLabel,
			"outcome", string(run.Outcome), "error", err, "detail", detail)
		if again {
			return false
		}
	}
	return finish(writing, ledger, run)
}

// finish ends the claim of a run that is dealt with, reporting whether nothing of
// it is left to do.
func finish(ctx context.Context, ledger Claimer, run Run) bool {
	if !run.Open {
		return true
	}
	err := ledger.Finish(ctx, run)
	if err != nil {
		log.WarnContext(ctx, "schedule_claim_left_open", "schedule", run.ScheduleName,
			"scope_id", run.ScopeID, "handle", run.TargetHandle, "fire_label", run.FireLabel, "error", err,
			"detail", "the fire is dealt with and recorded; the next tick ends its claim")
	}
	return err == nil
}

// send publishes f's wake, claimed already: by [dispatcher.dispatch] just now,
// or earlier, for a fire whose publish failed or a follow-up's with no fire
// recorded ([Scheduler.fireFollowUp]). Every send carries the same event id.
func (d dispatcher) send(ctx context.Context, f dispatch) dispatched {
	k := f.key
	runID := runID(k, f.scopeName)
	trace := f.trace
	out := dispatched{status: dispatchSent, traceID: trace.TraceID, runID: runID}
	// TYPED, not a Payload bag. The task text is the whole ask this fire
	// exists to deliver, and the bag it used to travel in had no reader
	// anywhere in the engine — so the seat was woken with the event's type
	// name and the founder's task text was dropped before any model saw it.
	// It is read back by [types.TaskAssigned.Brief].
	wake := f.task
	wake.TaskID, wake.Agent, wake.RoleName, wake.ScheduledAt = runID, f.agentID.String(), f.seat.Name, f.at.UTC()
	task := events.New(wake, trace)
	task.Source = "scheduler"
	if wake.FollowUp != nil {
		task.Emails = wake.FollowUp.Emails
	}
	task.ID = f.eventID
	if task.ID == uuid.Nil {
		task.ID = f.claim
	}
	notify.Stamp(task, f.partition, f.conversation)
	// STAMPED BEFORE THE PUBLISH, so no turn starts before its fire went out.
	run := d.run(f)

	if err := d.pub.Publish(ctx, topics.AgentInbox(f.agentID), task); err != nil {
		// AMBIGUOUS: the broker may have persisted the event and lost the
		// acknowledgement. The claim is kept, so nobody else sends the fire,
		// and a tick sends it again under the same event id. A person's ask
		// is answered instead, and asked again it is held.
		hint := "the next tick sends the fire again under the same event id"
		if f.outcome == OutcomeFiredManually {
			hint = "the run a person asked for is claimed and is not sent again"
		}
		log.ErrorContext(ctx, "schedule_publish_failed", "schedule", k.ScheduleName, "scope_type", k.Scope,
			"handle", k.TargetHandle, "fire_label", k.FireLabel, "error", err, "hint", hint)
		out.status = dispatchPublishFailed
		return out
	}
	if !record(ctx, d.ledger, run, true) {
		out.unfinished = &run
	}

	log.InfoContext(ctx, "schedule_fired", "schedule", k.ScheduleName, "scope_type", k.Scope,
		"scope", f.scopeName, "scope_id", k.ScopeID, "handle", k.TargetHandle,
		"scheduled_at", f.at.Format(time.RFC3339), "trace_id", trace.TraceID,
		"requested_by", f.requestedBy)

	// Observability only, and best-effort: the seat has already been woken,
	// so a failure here costs a dashboard row rather than a run.
	fired := events.New(types.ScheduledTaskFired{
		ScopeType:    k.Scope,
		ScopeID:      k.ScopeID,
		ScopeName:    f.scopeName,
		ScheduleName: k.ScheduleName,
		TargetHandle: k.TargetHandle,
		ScheduledAt:  f.at.Format(time.RFC3339),
		RequestedBy:  f.requestedBy,
	}, trace)
	fired.Source = "scheduler"
	if err := d.pub.Publish(ctx, topics.Event(fired.Type), fired); err != nil {
		log.ErrorContext(ctx, "scheduled_task_fired_publish_failed", "schedule", k.ScheduleName, "error", err)
	}
	return out
}

// FirePartition is the inbox partition every fire of one schedule shares, and
// its conversation (internal/notify's ScheduleConversation), stamped as both
// keys.
//
// One partition, so waiting fires reach ONE handler call: the dispatcher runs
// only the latest and records the rest superseded (internal/engine,
// mergeScheduledFires). One conversation: each fire continues the schedule's
// executor session (internal/engine's readConversation), and nobody can reply
// into it (internal/notify's Derived). The runner is not in the key: it is read
// inside one seat's inbox. Parts are ESCAPED, as [FireKey] is a struct, because
// separators in names collide.
func FirePartition(e Entry) string {
	return notify.ScheduleConversation(e.Scope, e.ScopeID, e.Schedule.Name)
}

// recordMissed records a fire found too late to run as missed, for everybody it
// was missed by.
//
// A FIRE IS MISSED ONLY BY A RUNNER WITH NO FINISHED CLAIM ON ITS MINUTE. The
// fires after an old mark are usually ones its last mover already settled, and a
// skip names no runner, so claiming it collides with none of theirs and cannot say
// whether the minute ran. So the fleet is asked first ([missedBy]).
//
// AN UNREADABLE STORE RECORDS NOTHING: a skip on a guess may never have happened.
func (s *Scheduler) recordMissed(ctx context.Context, company *org.Organization, f *dueFire, at time.Time) fireOutcome {
	e := f.entry
	if f.unhandled == nil {
		minute := e.fireKey(FireLabel(f.at), "").FireMinute
		held, err := s.ledger.MinuteClaims(ctx, minute)
		if err != nil {
			log.ErrorContext(ctx, "schedule_skip_record_failed", "schedule", e.Schedule.Name,
				"scope_type", e.Scope, "scope_id", e.ScopeID, "fire_label", minute.FireLabel, "error", err,
				"detail", "whether the fire ran could not be read, so it is not recorded as missed; "+
					"the next tick asks again")
			return fireWaits
		}
		f.unhandled = f.missedBy(ctx, e.Runners(company), held)
	}
	for len(f.unhandled) > 0 {
		one := &f.unhandled[0]
		if one.done != nil {
			s.end(ctx, one, at)
		} else if s.skip(ctx, one, OutcomeSkippedCatchup) == fireWaits {
			f.unhandled = nil // a runner's own claim may take the minute until the next tick
			return fireWaits
		}
		if one.done != nil { // its row, or its claim's end, is still to be written
			s.stuck = true
			return fireWaits
		}
		f.unhandled = f.unhandled[1:]
	}
	return fireNotSent
}

// missedBy is the skips f is still to be recorded as, where held is every claim on
// its minute: one for every claim nobody finished, which [Scheduler.claim] takes
// over; and where nobody holds the minute one of no runner, where only some of its
// runners do one for each other. None more where an earlier skip of no runner holds
// it, or where the schedule has nobody to wake.
//
// THE EMPTY RUNNER keeps that skip from colliding with a fire of the same minute,
// each of which names its own: under one, it would spend the claim a later tick of
// a corrected company needs.
func (f *dueFire) missedBy(ctx context.Context, runners []string, held []Run) []dueFire {
	skip := func(handle string) dueFire {
		return dueFire{entry: f.entry, handle: handle, at: f.at, claim: uuid.NewSHA1(f.claim, []byte(handle))}
	}
	if len(held) == 0 && len(runners) > 0 {
		return []dueFire{skip("")}
	}
	out, holds := []dueFire{}, map[string]bool{}
	for _, h := range held {
		holds[h.TargetHandle] = true
		if unfinished(ctx, h) {
			out = append(out, skip(h.TargetHandle))
		}
	}
	for _, r := range runners {
		if !holds[r] && !holds[""] {
			out = append(out, skip(r))
		}
	}
	return out
}

// pausedSeat reports whether a person has the runner seat paused, asked by its
// agent id and dispatching on an unknown — see [Options.Paused] for why that
// is the safe direction here. The handle and the schedule are for the log line
// only.
func (s *Scheduler) pausedSeat(ctx context.Context, seat uuid.UUID, handle, schedule string) bool {
	if s.paused == nil {
		return false
	}
	paused, err := s.paused(seat)
	if err != nil {
		log.WarnContext(ctx, "schedule_pause_unknown", "schedule", schedule,
			"handle", handle, "agent_id", seat.String(), "error", err,
			"detail", "whether the seat is paused could not be read, so the fire is "+
				"dispatched; a paused seat's inbox holds it rather than running it")
		return false
	}
	return paused
}

// companyHeld reports whether held says the company is on hold, dispatching on
// an unknown ([Options.Held]). The names are for the log line only.
func companyHeld(ctx context.Context, held func() (bool, error), schedule, handle string) bool {
	if held == nil {
		return false
	}
	on, err := held()
	if err != nil {
		log.WarnContext(ctx, "schedule_hold_unknown", "schedule", schedule, "handle", handle, "error", err,
			"detail", "whether the company is on hold could not be read, so the fire is "+
				"dispatched; a held company's inbox holds it rather than running it")
		return false
	}
	return on
}

// skip settles a fire without sending it, as outcome: one too old to run, or one
// that came due on a paused seat or a held company, so the resume or the lift does
// not replay it. A claim taken over that its maker had made for a skip stays that
// skip.
//
// UNDER THE FIRE'S OWN IDENTITY, runner handle included, which is what makes
// it at-most-once on both sides: a peer's tick that reaches the same minute
// finds the claim and does not fire it either, and the ledger answers "why did
// this not run" for exactly that seat.
//
// LOGGED ONLY WHERE THIS CALL RECORDED IT: one claimed and finished before is the
// same skip, and every restart would announce it again.
func (s *Scheduler) skip(ctx context.Context, f *dueFire, outcome Outcome) fireOutcome {
	if out, ours := s.claim(ctx, f, outcome); !ours {
		return out
	}
	run := s.run(f, cmp.Or(f.decided, outcome))
	if !record(ctx, s.ledger, run, true) {
		f.done = &run
	}
	said := skipLines[run.Outcome]
	log.InfoContext(ctx, said.event, "schedule", run.ScheduleName, "scope_type", run.Scope,
		"scope", f.entry.ScopeName, "scope_id", run.ScopeID, "handle", run.TargetHandle,
		"scheduled_at", f.at.Format(time.RFC3339), "detail", said.detail)
	return fireNotSent
}

// skipLines is each skip's log line.
var skipLines = map[Outcome]struct{ event, detail string }{
	OutcomeSkippedCatchup: {"schedule_catchup_skipped",
		"the fire was missed by longer than one may run late, so it was recorded and not sent"},
	OutcomeSkippedPaused: {"schedule_skipped_paused",
		"a person has this seat paused, so the fire was recorded and not sent"},
	OutcomeSkippedHeld: {"schedule_skipped_held",
		"whatever runs this company holds it, so the fire was recorded and not sent"},
}

// holdsDuty asks whether this node runs the tick. An error is UNKNOWN, whatever
// came beside it, and the tick does nothing ([DutyFunc]).
func (s *Scheduler) holdsDuty(ctx context.Context) (bool, error) {
	if s.duty == nil {
		return true, nil
	}
	return s.duty(ctx)
}

// runID is a readable id for a dispatched task — telemetry only.
//
// The durable at-most-once guarantee is the ledger's composite identity, so a
// collision in this joined string (a ':' inside a unit name) is harmless: it
// never gates a dispatch. That is exactly why the ledger does NOT key on a
// string like this one. THE SCOPE'S READABLE NAME, because this is what a
// person reads off a task card.
func runID(k FireKey, scopeName string) string {
	return fmt.Sprintf("%s:%s:%s:%s:%s", k.Scope, scopeName, k.ScheduleName, k.FireLabel, k.TargetHandle)
}

// newTrace opens the span one fire belongs to and returns its ids.
//
// A REAL SPAN, not a bare minted id. A scheduled fire is a genuine root —
// nothing caused it but the clock — so it is the one place in the engine that
// legitimately starts a trace of its own. Minting only ids would leave the
// turn this fire wakes hanging under a parent span that was never exported,
// which every collector renders as a tree with its root missing.
//
// The span is INSTANTANEOUS on purpose: it represents the fire, not the work.
// The turn runs asynchronously, off the event this trace is stamped onto, and
// joins by restoring these ids at the dispatcher.
func newTrace(ctx context.Context) events.TraceContext {
	spanCtx, span := tracing.Start(ctx, "schedule", "schedule.fire")
	defer span.End()
	return tracing.TraceOf(spanCtx)
}

// activation is when the live company was activated, zero where nothing says.
func (s *Scheduler) activation() time.Time {
	if s.activated == nil {
		return time.Time{}
	}
	return s.activated()
}

// companyZone is the company's clock as this tick reads it, or UTC.
func (s *Scheduler) companyZone() *time.Location {
	if s.zone == nil {
		return time.UTC
	}
	if loc := s.zone(); loc != nil {
		return loc
	}
	return time.UTC
}

// ZoneOf is the clock one schedule fires on: its own `timezone` when it
// names one, and the company's otherwise (ADR-0018). A nil company clock is
// UTC.
//
// ONE implementation for the tick and for [Describe], so the zone the
// dashboard says a schedule runs in is the zone it fires in — and read
// through [period.LoadZone], the reader config validation admits a name
// through, so a name the validator refused can never be one this fires on.
func ZoneOf(sch org.Schedule, company *time.Location) (*time.Location, error) {
	if sch.Timezone == "" {
		if company == nil {
			return time.UTC, nil
		}
		return company, nil
	}
	return period.LoadZone(sch.Timezone)
}

// durOr returns d unless it is zero or negative.
func durOr(d, def time.Duration) time.Duration {
	if d <= 0 {
		return def
	}
	return d
}

// cmpOrFunc returns f unless it is nil.
func cmpOrFunc(f, def func(context.Context) events.TraceContext) func(context.Context) events.TraceContext {
	if f == nil {
		return def
	}
	return f
}
