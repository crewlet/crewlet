package turn

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/agent/ledger"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/origin"
	"github.com/crewlet/crewlet/internal/panics"
	"github.com/crewlet/crewlet/internal/runstep"
)

var log = logging.Get("agent.turn")

// Work is what the executor phase produced.
//
// ONE PHASE DECIDES AND ACTS. The turn used to plan in one conversation and
// act in another, which cost it everything the planner learned: the executor
// could not see what the plan had read, so content was smuggled through the
// plan's own steps, and the planner had to NAME the tools it expected — on a
// catalogue it was never shown, so it guessed. Every guess that missed became
// a "phantom" the engine then had to reason about, and the delivery gate was
// built entirely out of reconciling those guesses against reality.
type Work struct {
	// Outcome is the executor's own account of the round. Engine-checked
	// against the record before anything acts on it — see [Check].
	Outcome Outcome

	// Summary is what the executor says it did, in its own words. It is
	// the intent line the next round and the reviewer read.
	Summary string

	// Deliveries are the tools the executor cites as having delivered.
	// Reported rather than trusted: the record is what [Check] reads.
	Deliveries []string

	// Evidence is what the executor tried and what stopped it, required
	// when the outcome is blocked. It reaches the reviewer, which is the
	// whole point of demanding it: "blocked" with no account of what was
	// tried is a round the reviewer can only send back blind.
	Evidence string

	// OpenQuestions is whatever the executor thinks the reviewer or the
	// next round should know that the summary does not cover.
	OpenQuestions string

	// HandedTo is the turn id of the seat's run an [OutcomeHandedOver] gave
	// the turn's work to, empty beside every other outcome.
	HandedTo string

	// Text is the phase's final prose — the answer, when the answer is
	// prose, and the fallback artifact when the reviewer names none.
	Text string

	// Calls is what the phase actually invoked, engine-recorded — for the
	// executor, the calls its run made to the seat's tools over the bridge,
	// as many as its run's record kept.
	Calls []ledger.Call

	// Elided is the calls the run's record did not keep, by identity: a long
	// run's middle (internal/sandbox's MaxBridgeCalls). Calls of the round
	// all the same — the delivery checks read them as such ([Record]), the
	// round closes with them ([ledger.Iteration.Elided]) so a later segment's
	// call log counts them, and the reviewer is told how many there were.
	Elided []ledger.Elided

	// Inherited is how many of Calls, at the front, an EARLIER ATTEMPT
	// made. A resumed executor's record is its run's calls over the bridge,
	// made before the segment that collects it, because the delivery check
	// and the iteration ledger are about the whole phase. Those writes are
	// on the record and stay there; what they are not is THIS attempt's, so
	// they do not make it one a retry would repeat ([Result.Acted]): a retry
	// collects the same run and calls none of them again.
	Inherited int

	// Refs are the branches and pull requests the executor's run reported
	// delivering, and RefsElided how many more it reported than Refs lists.
	// The run's own shell, edit and git work happened in its box and is in
	// no tool log, so these and its report are what that work is judged on.
	Refs       []string
	RefsElided int

	// RefusedReplies are the replies to the questions the round's run asked
	// that the engine refused as too large to hand it (internal/sandbox's
	// RoundRefusals, ADR-0114), oldest first: the reviewer's record of what
	// the run was never given, which its calls do not show — there a question
	// asked again after its reply was refused reads as the same one sent
	// twice, and the run's word that a reply never reached it has nothing to
	// be held against.
	RefusedReplies []RefusedReply

	// BrowserHolds are the people who held the browser of the round's run
	// (internal/sandbox's BrowserHolds), oldest first, and BrowserHoldsDropped
	// how many earlier ones its record dropped: a take holds the run's browser
	// tools off once it reaches the box, a call already running let finish, so
	// what happened there then is none of their doing, which its reviewer is
	// told.
	BrowserHolds        []BrowserHold
	BrowserHoldsDropped int

	// Steps are the steps of the round's run that failed or were made over and
	// over (internal/runstep), oldest first, and StepsDropped how many more it
	// had: the one record of what went wrong in the run's own shell and editor,
	// which its reviewer is told beside its calls.
	Steps        []runstep.Step
	StepsDropped int

	// Suspended marks an executor whose run was launched: the work happens
	// in the run, detached in its box, and this segment of the turn ends
	// here. The run's collection resumes the turn, so the loop hands the
	// accumulated ledger back rather than treating this as an ending.
	Suspended bool

	// Rescued marks an outcome the ENGINE synthesised because the executor
	// submitted none it could read. See [OutcomeIncomplete].
	Rescued bool

	// Answer is the engine's own reading of how the turn has left the item
	// its [Reply.Item] names, read after the phase off the tracker's rows
	// (ADR-0122). Unread, and empty, where the reply names no item.
	Answer types.PickupAnswer

	// RequestRefused is the provider's own message where the round's run
	// ended on a request its provider refused as built, and a fresh session
	// could not cure it. Such a round holds no work of a model's: it is never
	// checked, reviewed or compared as an artifact, and it ends the turn
	// ([types.GuardRequestRefused]). Empty for every other round.
	RequestRefused string
}

// RefusedReply is a reply to a question the round's run asked that the engine
// refused as too large to hand it: how many messages it was, what it came to as
// the engine records an answer and what an answer to a run may — never its
// words, which no record of the run keeps.
type RefusedReply struct {
	Messages, Bytes, MaxBytes int
}

// BrowserHold is a person's hold of the browser of the round's run: their
// seat's handle, from when and to when, how it ended, and on a hand-back what
// they said they did, To, EndedBy and Result zero where the run's record has
// none.
type BrowserHold struct {
	Seat     string `untrusted:"name"`
	From, To time.Time
	EndedBy  coord.BrowserControlEnd
	Result   browser.HandBackResult
}

// Review is what the reviewer produced.
type Review struct {
	Decision phase.Decision
	Notes    string

	// CompletedWork is what already landed, in the reviewer's own words —
	// the semantic layer over the engine-built call ledger. Empty whenever
	// the reviewer never chose self_iterate itself, above all on the
	// engine's done→self_iterate override, which is exactly why the ledger
	// and not this field carries the guarantee.
	CompletedWork string

	// FinalArtifact is what the reviewer wants returned. Empty reuses the
	// executor's text.
	FinalArtifact string
}

// Surface is what the loop knows about the tools available this round.
type Surface struct {
	// Catalogue is every tool name the phase could reach.
	Catalogue []string
	// Deliveries is every tool whose successful call could reach
	// somebody outside this turn, MAPPED TO THE SURFACE it reaches them on
	// — see [Deliverable] and [DeliveredTo].
	//
	// A map rather than a set, because "did this turn reach anybody" and
	// "did the person waiting get told" are different questions and only
	// the second one matters to the asker. A flat set can only answer the
	// first, and answering the first is how a seat closed out a founder's
	// chat thread by writing a row in the tracker.
	Deliveries map[string]string
	// KnownReads is every tool POSITIVELY annotated read-only. An MCP-served
	// one never delivers ([Deliverable]), and one open-world as well is no
	// act ([Acted]) unless it delivers: it reads the world.
	KnownReads []string
	// KnownOpenWorld is every tool POSITIVELY annotated open-world — one
	// whose own annotations say it reaches outside this process.
	//
	// Separate from Deliveries because the two answer different halves of
	// the same question and neither contains the other: a deliverable is a
	// tool whose call reaches somebody WAITING on this turn, and `call_meet`
	// leaves the process without answering anybody — it wakes a colleague.
	//
	// NOT EVERY ONE OF THEM ACTS: one also in KnownReads — a web search,
	// `ssh_read` — reads the world and changes nothing in it, so [Acted]
	// leaves it out unless it delivers.
	KnownOpenWorld []string
	// PresumedWrites is every MCP-served tool that no hint, its server's or
	// an operator's override, marks as a read or as a write (`read_only:
	// false` and `destructive: true` mark a write): a delivery by the
	// fail-closed default ([Deliverable]), and so an act ([Acted]), though
	// nothing says its call changed anything.
	//
	// It exists for the correction that says what a turn did
	// ([ActedAccount]) — told it "acted" after only searching through such a
	// tool, a model reads the correction as false against its own call — and
	// for the corrections that say a turn wrote somewhere else or reached
	// somebody, which never say so of a presumed write ([KnownDelivered]).
	PresumedWrites []string
}

// Reaches reports whether this surface holds any tool that delivers to the
// named surface.
//
// What makes [DeliveredTo] safe to narrow. A seat holding no tool for the
// surface an ask arrived on cannot answer there at all, so a gate that
// insisted would spend the turn's whole budget on a delivery that was never
// available — an operator's missing integration turned into a failing seat.
func (s Surface) Reaches(surface string) bool {
	for _, on := range s.Deliveries {
		if on == surface {
			return true
		}
	}
	return false
}

// Phases is the model-facing work the loop drives. Everything that needs a
// provider, a tool registry or a network lives behind it.
type Phases interface {
	// Execute runs the executor: one agentic pass that decides what to do
	// and does it. Round is 1-based; notes carry the previous round's
	// correction.
	//
	// The surface it reports is the one the delivery check judges against,
	// which is why it comes back from the phase rather than being assumed:
	// the phase builds its own surface as it runs, and judging a real
	// delivery against a catalogue built before reads it as no delivery.
	Execute(ctx context.Context, round int, notes string, history []ledger.Iteration) (Work, Surface, error)

	// Review judges the round against the engine's record of it.
	Review(ctx context.Context, round int, w Work, history []ledger.Iteration) (Review, error)

	// Resume collects the executor run the turn parked on: what it
	// submitted, the calls it made over the bridge, what it delivered.
	//
	// Called INSTEAD OF Execute for the first round of a resumed turn. A
	// resumed turn that started over would launch the paid-for run again;
	// everything after that round is an ordinary round.
	Resume(ctx context.Context, history []ledger.Iteration) (Work, Surface, error)
}

// Input is one turn's starting state.
type Input struct {
	// RunID names THIS EXECUTION of the turn — see [turnctx.Turn.RunID]
	// and ADR-0017. Log lines here name it `turn_id`, which is what every
	// event and every screen calls it.
	RunID string

	// Depth is the delegation depth this turn inherited.
	Depth int

	// Reply says who is waiting for this turn — the engine's own reading
	// of the trigger, and the half of the delivery question a model cannot
	// get wrong. See [Reply].
	Reply Reply

	// History is the ledger carried across a park. The resumed turn
	// re-enters mid-loop, so without this it would forget every round the
	// parked one closed and could re-fire their deliveries.
	History []ledger.Iteration

	// Resume collects the executor run the turn parked on rather than
	// starting a fresh round. The SAME turn id continues: the round being
	// collected is the one whose run was launched.
	Resume bool

	// Round is the round the executor parked in, so the resumed turn carries
	// on the budget. Read only when Resume is set; zero elsewhere.
	//
	// SEPARATE FROM History, which is what CLOSED before the park: the
	// launching round closed nothing ([Run] returns on a park without
	// appending it), so `len(History)+1` is the parked round only by
	// coincidence. The durable number is [execstate.State.Round], also
	// stamped on the collected phase's record.
	//
	// Zero or less is read as one: it comes off a durable row, and a
	// non-positive value taken literally would file rounds under iteration 0.
	Round int
}

// firstRound is the round this turn's counter starts at.
//
// One for an ordinary turn. For a resumed one it is the round the park
// happened in — a RE-ENTRY of that round rather than the one after it, which
// is what the rest of the engine already says: [Phases.Resume] is called
// instead of Execute for that round, the round appended no ledger entry when
// it parked, and the runner stamps the collected phase's record with the same
// number. A counter that restarted at one instead re-used every iteration
// number the segments before had already spent, so the collected phase
// records collided with them on the one key a screen has for a phase.
func (in Input) firstRound() int {
	if !in.Resume || in.Round < 1 {
		return 1
	}
	return in.Round
}

// Settings is the turn's pinned configuration.
//
// A struct of exactly what the loop reads, not the whole config: the loop's
// contract is then visible in its signature, and a caller cannot accidentally
// hand it a live cell.
type Settings struct {
	// MaxIterations caps executor→reviewer rounds. 0 or less means one
	// round, because a turn that runs no rounds cannot be what anyone
	// configured — and treating it as unbounded would let a misconfiguration
	// spend a company's whole budget on one trigger.
	MaxIterations int

	// DelegationDepthLimit caps colleague-to-colleague chains. 0 disables.
	DelegationDepthLimit int

	// Fleet is the fleet's time the wall-clock cap is judged on (the
	// engine's FleetTime), injectable so a test can drive it without
	// sleeping. Required with a Deadline, and read only then.
	Fleet fleettime.Clock

	// Deadline is the instant the turn's wall-clock cap ends: a scheduled
	// fire's TimeoutSeconds from when the turn BEGAN, on the fleet's time,
	// so a segment on another node never ends it early (ADR-0203). Zero is
	// unbounded. AN INSTANT, NOT A SPAN FROM THIS CALL: the collecting
	// segment is a later call, hours on, so a per-call clock bounds nothing;
	// carried across each park (execstate.State.Deadline).
	//
	// Checked BETWEEN ROUNDS, never mid-phase: a running phase may have
	// fired side effects, and abandoning it leaves a half-written post with
	// no record. The detached run carries the same instant and its poll ends
	// a run past it (internal/sandbox's PendingRun.Deadline).
	Deadline fleettime.Deadline
}

// pastCap is the breach of a round the wall-clock cap refuses, nil where it
// starts: checked once the segment's first round has run, on one reading of
// the fleet's time, and never for a turn with no Deadline, which reads no
// clock. started and ran are the segment's own, for the words alone.
func (s Settings) pastCap(checked bool, started fleettime.Started, ran int) *Breach {
	if !checked || s.Deadline.IsZero() {
		return nil
	}
	at := s.capClock()
	if !s.Deadline.Passed(at) {
		return nil
	}
	// SHOWN on the same reading, for the words alone.
	past := max(at.Started().Shown().Sub(s.Deadline.Shown()), 0)
	return &Breach{
		Kind: types.GuardScheduledTimeout,
		Detail: fmt.Sprintf(
			"the turn passed its wall-clock cap at %s, %s ago, after this segment "+
				"ran %s across %d round(s), so no further round was started",
			s.Deadline.Shown().UTC().Format(time.RFC3339), past.Round(time.Second),
			started.Age(at).Round(time.Second), ran),
	}
}

// capClock is one reading of the fleet's time the wall-clock cap is judged
// on, its measure held to fleettime.WindowClockErr: never early, at most 40 s late.
func (s Settings) capClock() fleettime.Clock {
	return s.Fleet.WithinAtMost(fleettime.WindowClockErr).Pinned()
}

func (s Settings) iterations() int {
	if s.MaxIterations < 1 {
		return 1
	}
	return s.MaxIterations
}

// Result is the turn's outcome.
type Result struct {
	Decision phase.Decision
	Artifact string

	// Iterations is the closed-round ledger. Carried out so a park can
	// persist it and the resumed turn can carry on knowing what already
	// fired.
	Iterations []ledger.Iteration

	// Rounds is the round number the turn reached.
	//
	// Which is how many executor passes ran, for a turn that started at
	// round one — and deliberately NOT that for a resumed one, which
	// re-enters the round it parked in and so counts the rounds that ran
	// before the box did. The turn is what the number describes rather
	// than this process's share of it: it is published as the completion
	// event's `iterations`, and a turn that parked at round three used to
	// close reporting one.
	Rounds int

	// Breach names the guard that ended the turn, if one did.
	Breach *Breach

	// HandedTo is the turn id of the seat's run that took the turn's work over
	// ([Work.HandedTo]), set where Decision is [phase.HandedOver] alone.
	HandedTo string

	// LastReview is the reviewer's last word, and LastWork the executor's.
	//
	// A `done` round appends no ledger entry — it ends the turn instead —
	// so without these two the last round is invisible to everything after
	// the loop, and the turn's end on the executor log (the engine's
	// endingOf) would say what the turn decided with no account of what
	// landed or what blocked it: the reviewer's word on the work completed,
	// and the evidence of a blocked round.
	LastReview *Review
	LastWork   *Work

	// Suspended marks a turn parked on its executor's run.
	Suspended bool

	// ParkOwed marks a suspended turn whose park the coordination store has not
	// answered: the messages it was started for are not worked yet. Filled by the
	// engine, which writes the park.
	ParkOwed bool

	// Acted reports that this attempt's own record shows it already reached
	// outside the engine (see [Acted]): what a retry of THIS attempt would
	// repeat, never the calls its executor's run made before the segment
	// that collects it ([Work.Inherited]). `err != nil` cannot tell a turn
	// that broke having done nothing from one that posted; callers read this
	// through [Abandon].
	//
	// The zero value is the safe answer: no recorded act, the turn comes
	// back. Set wherever the loop holds a round's record, never in a defer:
	// [Run]'s results are unnamed, so a deferred write to `res` is discarded
	// at every `return res, …`.
	Acted bool

	// Delivered reports whether the party waiting on this turn has its
	// answer, as of the LAST round (see [Answered], not simply [DeliveredTo]).
	//
	// THE LAST ROUND'S, unlike [Result.Acted], which accumulates: a turn that
	// answered in round one and changed the answer in round two left the
	// waiting party holding the wrong one. The delivery GATES ([Check],
	// [OverrideDone]) read the whole turn instead.
	//
	// It feeds the turn's ending on the executor log (internal/executorkeep's
	// Ending.Delivered), which the next turn is told; recording the artifact
	// as a reply on a turn that delivered nothing would make it answer
	// against a fiction.
	Delivered bool

	// Answered is which of the answers it owes each round of the turn
	// delivered, in order ([AnswersOf]). EVERY ROUND'S, unlike Delivered: a
	// round sent back after it answered is told not to answer again, so the
	// last round alone would say its writer still waits. By round and by when
	// it was given, since an answer from before a message was read is none to it.
	Answered []RoundAnswers

	// PickupAnswer is how a work pickup's turn left its item, as the last
	// round read it ([Work.Answer]): what the turn's ending record states.
	// Empty where the reply names no item, and assigned like Delivered.
	PickupAnswer types.PickupAnswer

	// WorkedThrough are completion-ledger keys for EARLIER triggers this
	// turn answered without being woken for them: the chat messages its
	// thread block showed it that were still waiting for an answer.
	//
	// FILLED BY THE ENGINE, which assembled the block, and never by the
	// loop, which does not know what a prompt showed. The dispatch records
	// them beside the turn's own triggers when the turn completes, so a
	// message that comes round on its own afterwards — a failed delivery
	// returns behind its conversation's newer mail — is dropped as already
	// worked instead of being answered a second time, out of order.
	WorkedThrough []string

	// ShownThrough are completion-ledger keys for every message of another's its
	// thread block showed the turn, filled and recorded as WorkedThrough is. One
	// drops only a wake that asks the seat for nothing (ADR-0120).
	ShownThrough []string

	// Emails is what the turn held of its agent's emails when it returned, filled
	// by the engine too, for the records the dispatch makes of how it ended.
	Emails executorkeep.EmailHeld
}

// Run drives the turn.
//
// It returns an error only when a phase itself broke. A turn that failed its
// guards, ran out of rounds, or was reviewed as not-done is a RESULT, not an
// error: those are ordinary outcomes the caller records and reports, and
// collapsing them into err would make "the model did not finish" and "the
// process is broken" one condition.
//
// A phase that PANICKED is a phase that broke: Run recovers it, returns a
// [PanicError] and names [types.GuardUnhandledException] on the result, so no
// panic in a phase unwinds past the loop. Whether the caller may run the turn
// again is [Abandon]'s answer, not a check of its own.
func Run(ctx context.Context, ph Phases, set Settings, in Input) (_ Result, err error) {
	defer origin.Stamp(&err)
	if ph == nil {
		return Result{}, fmt.Errorf("turn: no phases")
	}
	// REFUSED RATHER THAN DEFAULTED, because there is no safe default: see
	// [ReplyUnset]. Every delivery gate below turns on this field, so a
	// caller that omits it does not get a weaker turn — it gets a turn with
	// no delivery gate at all, and nothing about the result says so. That
	// shipped: the ordinary dispatch path omitted it while this package's
	// suite set it on every case.
	if !in.Reply.Valid() {
		return Result{}, fmt.Errorf(
			"turn: Input.Reply is %q, which is not one of %q, %q or %q — the "+
				"caller must derive it from the trigger (engine.ReplyFor) and "+
				"pass it, because every delivery check reads it",
			in.Reply, ReplyNone, ReplyTool, ReplyMeet)
	}
	if !set.Deadline.IsZero() && set.Fleet.IsZero() {
		return Result{}, errors.New("turn: Settings.Deadline is set with no Settings.Fleet: the " +
			"wall-clock cap is judged on the fleet's time; pass the engine's FleetTime()")
	}
	if err := CheckDepth(in.Depth, set.DelegationDepthLimit); err != nil {
		//nolint:nilerr // A breach is a turn OUTCOME, not a broken process — the
		// distinction this function's doc comment exists to keep.
		return Result{
			Decision: phase.Failed,
			Breach:   &Breach{Kind: types.GuardDepthCap, Detail: err.Error()},
		}, nil
	}

	res := Result{Decision: phase.Failed, Iterations: slices.Clone(in.History)}
	// THE ROUNDS BEFORE THIS SEGMENT COUNT TOWARDS A STALL. Every executor
	// launch parks the turn, so a segment reviews at most one round and a
	// detector seeing only its own rounds could never see two. Seeded from
	// the closed rounds in order, it sees what one uninterrupted run would.
	//
	// A SPAN A PARK DROPPED IS SEEDED BY ITS LAST ROUND'S HASH
	// ([ledger.Iteration.Through]), all it keeps: the detector compares each
	// round with the one before, and the one before whatever follows a span
	// is the span's last. Skipping it would compare rounds apart and miss
	// the repeat the dropped round and the next really make.
	stall := StallDetector{}
	for _, closed := range in.History {
		if closed.ArtifactHash != "" {
			stall.observeHash(closed.ArtifactHash)
		}
	}
	notes := ""
	maxRounds := set.iterations()

	// WHERE THE BUDGET PICKS UP. A turn that parked on its executor's run
	// re-enters the round it parked in, so the counter starts there rather
	// than at one: starting at one handed every resumed turn a whole fresh
	// MaxIterations, and a turn that parked at round three of three came
	// back from the box with three more executor→reviewer rounds than the
	// company had configured. It also re-used iteration numbers the earlier
	// segments had already published phase records under.
	first := in.firstRound()
	if maxRounds < first {
		// THE RE-ENTERED ROUND ALWAYS RUNS, for the reason the first round
		// always outruns the wall-clock cap below: it is not a new round
		// but the second half of one whose executor run already ran and is
		// waiting to be collected. Refusing it would throw away a run the
		// company has already paid for and judge nothing it did. The case
		// is real rather than theoretical — MaxIterations is founder-owned
		// and edited live, and a detached run outlives an edit — so the
		// budget bounds the rounds a turn may START and the parked one
		// already did.
		maxRounds = first
	}

	// THE SEGMENT'S OWN START, for the breach's words alone; the cap is the
	// turn's Deadline. No clock is read for a turn with none.
	var started fleettime.Started
	if !set.Deadline.IsZero() {
		started = set.capClock().Started()
	}
	resuming := in.Resume
	for round := first; round <= maxRounds; round++ {
		// The wall-clock cap, at a ROUND BOUNDARY. THIS SEGMENT's first round
		// always runs — which is `first` rather than one: on a resumed turn
		// it is the second half of a round whose run already ran, and
		// refusing it would throw away a run the company has already paid
		// for and judge nothing it did; on a fresh turn, a cap that refused
		// before any work started would report a turn as timed out having
		// done nothing, which is a misconfiguration rather than a slow turn
		// and reads better as one. Every round after it is refused once the
		// TURN's deadline has passed, however little of it this segment
		// spent.
		if breach := set.pastCap(round > first, started, round-first); breach != nil {
			res.Breach = breach
			return res, nil
		}
		res.Rounds = round

		var (
			work    Work
			surface Surface
			err     error
		)
		// Named before the call, because `resuming` is cleared by it and
		// the error below has to say which phase actually broke.
		entered := "execute"
		if resuming {
			// The first round of a resumed turn collects the parked run,
			// and only this round: if the reviewer sends the work back,
			// the next round launches a run of its own.
			resuming, entered = false, "resume"
			err = guarded(ctx, in.RunID, entered, round, func() (callErr error) {
				work, surface, callErr = ph.Resume(ctx, res.Iterations)
				return callErr
			})
		} else {
			err = guarded(ctx, in.RunID, entered, round, func() (callErr error) {
				work, surface, callErr = ph.Execute(ctx, round, notes, res.Iterations)
				return callErr
			})
		}
		// BEFORE THE ERROR CHECK: a phase that broke halfway hands back the
		// calls it made, only this frame sees them, and the error returns
		// below carry `res`. Accumulated with ||, never assigned: a round
		// that read nothing must not un-say what round one posted.
		//
		// THIS ATTEMPT'S CALLS ONLY. A resumed executor's record opens with
		// its run's bridge calls ([Work.Inherited]), which a retry of the
		// resume does not repeat; counted, a resume that broke before writing
		// anything new was settled for good as a turn that had written, and
		// the result never reached the seat.
		res.Acted = res.Acted || Acted(work.Calls[min(work.Inherited, len(work.Calls)):], surface)
		// ASSIGNED, never accumulated — the opposite of the line above, and
		// see [Result.Delivered] for why the two questions differ.
		res.Delivered = Answered(work.Called(), surface, in.Reply) && !UntypedPickup(work, in.Reply)
		res.Answered = AnswersOf(res.Iterations, round, work, surface, in.Reply)
		res.PickupAnswer = work.Answer
		if err != nil {
			return broke(res, fmt.Errorf("turn: %s round %d: %w", entered, round, err))
		}

		if work.Suspended {
			// The turn parks here and the run's collection resumes it. The
			// ledger goes out so that turn inherits it — this round is NOT
			// closed and must not be appended, because its review has not
			// run and appending it would tell the resumed turn a delivery
			// was judged when nothing judged it.
			log.InfoContext(ctx, "turn_suspended", "turn_id", in.RunID, "round", round)
			res.Suspended = true
			res.Decision = phase.SelfIterate
			res.Artifact = work.Text
			return res, nil
		}

		if work.RequestRefused != "" {
			// NO WORK OF A MODEL'S TO JUDGE: the provider refused the request
			// before the model read it, and the next launch sends it again. A
			// round sent back here would repeat the refusal word for word, and
			// the stall guard would name the turn's failure for it.
			log.WarnContext(ctx, "turn_request_refused", "turn_id", in.RunID, "round", round,
				"detail", work.RequestRefused)
			res.LastWork = &work
			res.Decision = phase.Failed
			res.Breach = &Breach{
				Kind: types.GuardRequestRefused,
				Detail: "the model's provider refused the request the executor made, which a retry " +
					"sends again: " + work.RequestRefused,
			}
			return res, nil
		}

		// The engine's own reading of the round, from the record rather
		// than from the executor's account of it. Three of its four answers
		// cost no model call at all.
		//
		// Against the TURN's record, closed rounds included: see [Check]
		// for why the obligation is the turn's and not the round's.
		verdict := Check(work, res.Iterations, in.Reply, surface)
		if verdict.Skip {
			log.InfoContext(ctx, "turn_no_action", "turn_id", in.RunID,
				"round", round, "summary_bytes", len(work.Summary))
			res.Decision = phase.Skipped
			res.Artifact = work.Summary
			return res, nil
		}
		if verdict.HandOver {
			log.InfoContext(ctx, "turn_handed_over", "turn_id", in.RunID,
				"round", round, "handed_to", work.HandedTo)
			res.Decision, res.HandedTo = phase.HandedOver, work.HandedTo
			res.Artifact = work.Summary
			return res, nil
		}

		var rev Review
		if verdict.Correction != "" {
			// The executor's own account failed the check, so the round is
			// sent back WITHOUT spending a review call on it. Recorded as
			// the reviewer's word for the ledger's sake — the next round
			// has to read a correction from somewhere — but marked as the
			// engine's, since no model judged it.
			log.WarnContext(ctx, "round_corrected_before_review",
				"turn_id", in.RunID, "round", round, "outcome", string(work.Outcome),
				"correction", verdict.Correction)
			rev = Review{Decision: phase.SelfIterate, Notes: verdict.Correction}
		} else {
			err = guarded(ctx, in.RunID, "review", round, func() (callErr error) {
				rev, callErr = ph.Review(ctx, round, work, res.Iterations)
				return callErr
			})
			if err != nil {
				return broke(res, fmt.Errorf("turn: review round %d: %w", round, err))
			}
		}
		res.LastReview = &rev
		res.LastWork = &work

		decision := rev.Decision
		notes = rev.Notes
		artifact := rev.FinalArtifact
		if artifact == "" {
			artifact = work.Text
		}
		res.Artifact = artifact

		if decision == phase.Done {
			if override, correction := OverrideDone(work, res.Iterations, in.Reply, surface); override {
				log.WarnContext(ctx, "review_done_overridden_undelivered",
					"turn_id", in.RunID, "round", round,
					"cited", work.Deliveries, "called", names(work.Calls))
				decision = phase.SelfIterate
				notes = AppendCorrection(notes, correction)
			}
		}

		if decision == phase.Done {
			res.Decision = phase.Done
			return res, nil
		}
		if decision == phase.Failed {
			// The reviewer gave up. Its own notes are the record; no guard
			// fired, so none is reported.
			res.Decision = phase.Failed
			return res, nil
		}

		stall.Observe(artifact)
		if stall.ShouldAbort() {
			log.InfoContext(ctx, "turn_stall_aborted", "turn_id", in.RunID, "round", round)
			res.Decision = phase.Failed
			res.Breach = &Breach{
				Kind:   types.GuardStall,
				Detail: "consecutive self_iterate rounds produced the same artifact",
			}
			return res, nil
		}

		// A closed round. Two layers, deliberately: the call list is
		// ENGINE-recorded so it cannot be forgotten — which matters most
		// on the override path just above, where the reviewer said done
		// and wrote no completed_work at all, yet is exactly where a
		// partial delivery may already have landed — and CompletedWork is
		// the reviewer's prose gloss the mechanical log cannot express.
		res.Iterations = append(res.Iterations, ledger.Iteration{
			Iteration: round,
			Intent:    work.Summary,
			Calls:     closedCalls(work.Calls),
			Elided:    work.Elided,
			// Only the reads actually CALLED, not the whole surface's
			// annotation set. Rendering is a membership test either way,
			// so the block reads the same — but the row is persisted
			// across a park, and carrying every read-only tool
			// on a large MCP surface makes it grow with the catalogue
			// rather than with what the round did.
			Reads:         calledReads(work.Calls, surface.KnownReads),
			Text:          work.Text,
			ReviewNotes:   notes,
			CompletedWork: rev.CompletedWork,
			ArtifactHash:  ArtifactHash(artifact),
		})
	}

	log.InfoContext(ctx, "turn_max_iterations_exhausted", "turn_id", in.RunID, "max", maxRounds)
	res.Decision = phase.Failed
	res.Breach = &Breach{
		Kind: types.GuardMaxIter,
		Detail: fmt.Sprintf("executor/review loop exhausted at %d rounds without done",
			maxRounds),
	}
	return res, nil
}

// guarded runs one phase call, turning a panic inside it into a [PanicError].
//
// THE PHASE IS THE BOUNDARY because it is where the loop hands control to code
// it does not own: a provider SDK, an MCP client, every tool handler a seat can
// reach. The loop's own decisions between phases are plain arithmetic over
// values it holds. Recovered here, a panic becomes the one thing the rest of
// the engine already knows how to handle, a phase that broke, so the turn is
// closed, published and answered exactly as a broken phase's is.
//
// The stack is logged here and only here, because this is the frame that
// recovered it: [PanicError.Error] carries the value alone, and that is what
// reaches the turn's events.
func guarded(ctx context.Context, turnID, phaseName string, round int, call func() error) (err error) {
	defer origin.Stamp(&err)
	defer func() {
		if panicked := Recovered(panics.ScopeTurn, recover()); panicked != nil {
			log.ErrorContext(ctx, "turn_phase_panicked", "turn_id", turnID,
				"phase", phaseName, "round", round, "panic", panicked.Value,
				"stack", panicked.Stack)
			err = panicked
		}
	}()
	return call()
}

// broke returns a turn whose phase broke, naming the guard when it panicked.
//
// A panic is BOTH a breach and an error, which is the pairing
// [types.GuardUnhandledException] was declared for: the error says what broke
// and the breach names the invariant that ended the turn, so the seat carries
// the failure as its `last_error` with a cause rather than sitting in `working`
// until its next turn. Any other
// broken phase is an error alone, as it always was.
func broke(res Result, err error) (Result, error) {
	var panicked *PanicError
	if errors.As(err, &panicked) {
		res.Decision = phase.Failed
		res.Breach = &Breach{Kind: types.GuardUnhandledException, Detail: panicked.Error()}
	}
	return res, err
}

// calledReads narrows a surface's read-only annotations to the ones this
// round actually used.
func calledReads(calls []ledger.Call, known []string) []string {
	var out []string
	seen := make(map[string]bool, len(known))
	for _, c := range calls {
		if !seen[c.Name] && slices.Contains(known, c.Name) {
			seen[c.Name] = true
			out = append(out, c.Name)
		}
	}
	slices.Sort(out)
	return out
}

func names(calls []ledger.Call) []string {
	out := make([]string, 0, len(calls))
	for _, c := range calls {
		out = append(out, c.Name)
	}
	return out
}

// closedCalls is a round's calls as its closed record keeps them: every call
// whole but a SUCCESSFUL call's output, which nothing reads once its round has
// closed — the prior-work ledger shows a failed call's error alone, a delivery
// check reads names and outcomes, and a seed reads identities — and which a
// parked turn would otherwise carry on its run's row for every round it closed.
// A failed call keeps its error, which the next round reads. calls itself is
// never changed.
func closedCalls(calls []ledger.Call) []ledger.Call {
	out := slices.Clone(calls)
	for i := range out {
		if !out[i].Failed {
			out[i].Result = ""
		}
	}
	return out
}
