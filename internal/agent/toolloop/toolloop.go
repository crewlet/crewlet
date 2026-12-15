// Package toolloop drives one phase's model-and-tools conversation.
//
// It is the innermost loop of the engine: the model asks for tools, they run,
// their results go back, until it stops asking or the round budget runs out.
// Every phase the ENGINE drives is this loop with a different surface and a
// different prompt: the reviewer, a delegated worker, the onboarding pass and
// its extension judge, and the Dashboard Assistant's turn. A seat's executor
// is not one of them — it is its harness's own agentic run, in a box, which
// reaches the seat's tools over the tool bridge rather than through a loop
// here.
//
// THE HARNESS DRIVES THE ROUNDS; THE LOOP HOLDS THE PHASE. Every model call is a
// vendor's harness, which runs its own loop — ask the model, call a tool,
// ask again — and calls the phase's tools over MCP. [Run] starts harness runs of
// the phase's provider, each served the phase's tools by a [dispatcher]
// (dispatcher.go) that decides every call as it arrives, ends the run when
// the phase needs it ended, and is told what the harness's own record shows of
// each model request; and between runs it does what only the loop can: a
// person's note, a corrective, a call's result the run ended before. The fold
// (fold.go) turns each run back into the record the loop kept when it drove
// each round itself, so nothing downstream can tell the two apart. A round is
// still one model request, and the round cap is held here: the last allowed
// round's answers are withheld and the run ends exhausted; a harness whose
// record shows no requests counts one round per run. That a phase's tools reach its harness as one MCP
// server, and every call passes these gates, is ADR-0049.
//
// Seven things here are load-bearing and each replaced an incident:
//
//   - THE BUDGET CHECK AND THE INCREMENT ARE ONE OPERATION, and the refusal
//     names its own scope. Re-reading the caps afterwards to work out which
//     one said no is a read a peer's spend can invalidate between the refusal
//     and the report.
//   - PROGRESS IS PUBLISHED AS A RUN OPENS, AS EACH RESPONSE IS READ, AND
//     BEFORE AND AFTER EACH CALL — the model's prose before its tools run,
//     each call named as it starts — and both the live update and the
//     durable record are built by ONE function over one message list. They
//     used to be assembled separately, so the live view streamed a round's
//     tool calls against an empty response and its prose appeared only when
//     the phase ended. The per-call frame is what makes a round's calls
//     visible WHILE they run: a delegated worker or a slow MCP server takes
//     minutes, and a live view that learned of a call only once it returned
//     showed a seat doing nothing for exactly the stretch somebody was
//     watching it.
//   - THE LOOP IS THE CLOCK. Every model request and every tool call is
//     timed here — a request from the moment its harness had everything it needed
//     to ask to the moment its record was read, a call around the surface —
//     and carried on the record as a start and a duration. A reader that
//     reconstructs timing from event arrival subtracts two publishers' clocks
//     and a queue's latency, and a request's cache tokens exist nowhere else:
//     the harness's record reports them and this is the one frame that sees every
//     request. Every instant on the record is read off ONE clock — time.Now,
//     unless a caller hands the loop its own ([Config.Now]): a request's start
//     is the latest of its run's start, the response before it and the calls
//     that returned, so one stamp read off another clock would place the
//     request wrongly.
//   - THE SEAT FENCE RUNS BEFORE EVERY RUN, before any tokens are spent and
//     before anything fires, AND BEFORE AND AFTER EACH TOOL CALL, because a
//     round is one model request but many calls and the calls are what reach
//     outside the engine. A node whose lease moved stops there rather than
//     running the rest of the turn beside the seat's new owner.
//   - A PERSON'S NOTE ENTERS AT A RUN'S OPENING AND NOWHERE ELSE —
//     immediately after the fence, as a user message. One that arrives while
//     a run is going ends the run once the calls of the response it arrived
//     during have their answers, and the next run reads it. Anywhere else it
//     could sit between a call and its result, which a provider rejects and
//     a model reads as the tool's output — and inside a tool's result any
//     tool's output could imitate one; before the fence it would be read by a
//     turn that is about to end. See internal/agent/steer.
//   - A PHASE THAT FINISHES BY A CALL IS ASKED AGAIN WHEN A RUN ENDS WITHOUT
//     ONE. A loop that declares terminators ([Config.TerminateAfter]) has said
//     how it ends — a successful call to one of them — so a run that ends in
//     prose there is not a finish: it is a model that wrote its report where
//     nobody reads it (a submission's arguments typed out as a JSON block is
//     the measured case). The request never forces a call — some endpoints
//     ignore a forced tool choice, some models think-then-stop, and several
//     current ones reject the force outright — so the call is ENFORCED HERE
//     rather than requested of the provider: a bounded corrective re-prompt
//     naming what finishes the phase is the difference between "the model
//     declined" and "the phase produced nothing and said it was fine".
//   - A CALL WHOSE ARGUMENTS DID NOT PARSE IS NEVER RUN WITH NONE. It is
//     answered with why, as a failed result the model can read and fix:
//     running it on an empty object is a write the model never asked for.
package toolloop

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/origin"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/toolsession"
	"github.com/crewlet/crewlet/internal/tracing"
	"github.com/crewlet/crewlet/internal/words"
)

// MaxFinishingCorrectives bounds the FINISHING correctives: the re-prompts a
// loop that declares terminators issues when a round ended without the call
// that finishes it. Exported because the bound is the PHASE's: a caller
// continuing past a withheld corrective ([Result.Withheld]) seeds
// [Config.CorrectivesSpent], so a split phase is asked no more than a whole one.
//
// Two, each IDENTICAL: a round without the call ends the phase only into its
// caller's rescue (an executor run, `no_result`, an onboarding re-run), so a
// second send is worth it, but a model that cannot emit the call in three
// attempts will not in ten. A `max_turns: 1` worker gets none: no corrective
// is sent on a round with none after it. PER RUN OF DECLINED ROUNDS: a round
// that emits a call clears the count.
const MaxFinishingCorrectives = 2

// ReviewRounds are the rounds a review's note is answered in: one to call a
// tool, one to say what it showed.
const ReviewRounds = 2

// maxEmptyAnswerRetries bounds the corrective re-prompts issued when a round
// produced NEITHER prose NOR a tool call (a model that spent its output on
// hidden reasoning) in a loop that does NOT finish by a call; one that does
// gets the finishing corrective, under [MaxFinishingCorrectives].
//
// One, not two: here a prose answer is a legitimate finish (today only a worker
// whose submission tool a granted tool shadowed), so what the model writes next
// IS the result and the rescue a second nudge is bought against does not exist.
//
// PER RUN OF EMPTY ROUNDS, like the finishing allowance. Counted for the
// phase's lifetime, one early stall would disarm the corrective for every
// later round (measured: a stall at round 2 left nineteen rounds unspent).
const maxEmptyAnswerRetries = 1

// Surface is the set of tools a phase runs against.
//
// An interface rather than a concrete registry because the phases differ in
// what they expose and the loop must not know which phase it is running: the
// reviewer sees only the tool it submits its decision with, a worker sees a
// subset of its parent's, onboarding sees the seat's own. Its offer is re-read
// whenever its [Surface.Revision] moves, so a surface mutated mid-run — a
// meta-tool activating another tool — is listed to the harness before its next
// request, or the run is ended for a harness that never re-lists.
type Surface interface {
	// ToolDefs returns the tools to offer the model now.
	ToolDefs() []llm.ToolDef

	// Revision changes whenever ToolDefs would answer differently — an
	// activation — so a session re-lists only when something moved, and a
	// run whose harness never re-lists is ended after one.
	Revision() uint64

	// AnnotationsOf is one tool's behavioural hints, which the session
	// advertises to the harness beside it: whether a call is read-only decides,
	// in several harnesses, whether it may run beside another and whether to ask
	// first.
	AnnotationsOf(name string) mcp.Annotations

	// Admit fixes one call's place in its run's call log NOW (the order the
	// repeat count an operation id carries is read in) and returns the call
	// bound to that place, to be run once.
	//
	// AT ADMISSION, NOT AT RETURN: a harness makes a response's calls at once
	// and they return in whatever order their tools finish, and a count read in
	// return order is one a re-run does not reproduce. The loop admits each call
	// under its own lock, in arrival order. CALLED CONCURRENTLY with the calls
	// it returns, which run side by side (all but a terminator or a [Detacher]'s
	// detached call, which runs alone).
	Admit(name string, args map[string]any) Admitted

	// Phase names the phase for telemetry.
	Phase() string
}

// Detacher is a [Surface] with tools whose work outlives their call and may
// park the phase ([ToolResult.Suspend]). Such a call runs alone — two run side
// by side would each start work a parked phase can answer for only one.
//
// Optional, like [Refuser]: only a loop that may park ([Config.AllowSuspend])
// has such a tool — today the Dashboard Assistant's turn, which parks on a
// change waiting for its person's approval — so every other surface, which
// would answer false for every name, implements nothing.
type Detacher interface {
	// Detached reports whether a call of name may park the phase.
	Detached(name string) bool
}

// Refuser is a [Surface] that keeps a record of the calls this loop answers
// without running them: a call whose arguments did not parse, one the run was
// no longer taking, one that arrived after the call that parked its phase.
// Admit never sees such a call, so a surface that records its steps as it runs
// them would otherwise show a model that asked for something and nothing
// happened, with no step saying so.
//
// Optional: a surface with no record of its own does not implement it, and the
// loop answers the call exactly as it does for one that does.
type Refuser interface {
	// Refused records that call did not run, and why, in the words the
	// model was answered with.
	Refused(ctx context.Context, call llm.ToolCall, reason string)
}

// Admitted is one call a [Surface] admitted, bound to its place in the run's
// call log: run it once, with the call as the harness made it.
//
// It returns a ToolResult rather than an error because a failing tool is
// ORDINARY: its message goes back to the model, which is expected to react to
// it. A Go error means the surface itself broke.
type Admitted func(ctx context.Context, call llm.ToolCall) (ToolResult, error)

// ToolResult is what one tool call produced.
type ToolResult struct {
	// Output is fed back to the model as the tool message's content.
	Output string

	// Images ride to the harness after Output ([mcp.Result.Images]). The loop
	// answers them and keeps their [mcp.ImageRecords] alone, never the bytes.
	Images []mcp.Image

	// Failed marks a tool that reported failure. The output still goes
	// back to the model — that is the point — but the execution record
	// carries the flag so a reader can tell a tool that ran from one that
	// refused.
	Failed bool

	// Cause is WHY a failed call failed — the tool's own [mcp.Result.Cause],
	// or the class of a call the surface refused before any tool ran — and
	// nil on success and on a third-party MCP server's failure, which the
	// engine does not classify by guessing at prose it did not write. This
	// loop never reads it — a model reads the sentence — so it is for a
	// caller that dispatches through a surface with no model behind it.
	//
	// THE CAUSE AND NOT A CLASS BESIDE IT: [ToolResult.Refusal] and
	// [ToolResult.Unknown] read the class and the unknown outcome out of
	// it, so a call carries one classifier of its failure rather than two
	// that can disagree.
	Cause error

	// Suspend stops the loop with this call UNANSWERED, for a tool whose
	// work outlives the turn — a change the Dashboard Assistant proposed,
	// waiting on its person's approval. Honoured only when the caller set
	// AllowSuspend; elsewhere the call is refused, because a phase that
	// never persists a partial conversation cannot resume one.
	Suspend bool

	// Held marks a call to a tool at Needs approval that was NOT made: an
	// executor's run recorded it as a question for a person, and parks on
	// their answer once its harness ends its turn (internal/tools'
	// [Surface], ADR-0077). Failed is set beside it, since nothing the call
	// asked for happened; Held is what tells the run's record that the call
	// ended the job, as a submission or a question does.
	Held bool

	// Read is who wrote the words the call handed over fenced
	// ([mcp.Result.Read]), carried for the run's record as Origin is.
	Read []provenance.Author

	// Unkept is an output the model reads and no record keeps: a record of
	// the call keeps its size and digest alone (tools.Entry.OutputUnkept).
	Unkept bool

	// Origin is where the tool that ANSWERED came from — the registry's
	// grammar, `builtin` or `mcp:<server>` — and Server the bare MCP server
	// name for an `mcp:` origin. Set by the surface, which is the one frame
	// that resolved the name to a registered tool; this loop only carries
	// them onto the [Execution].
	//
	// EMPTY ON A CALL NO TOOL ANSWERED: an unknown name, one not offered to
	// this surface, or one a guard refused. The origin names who served the
	// call, and on those paths nobody did — the surface refused it before
	// any tool ran — so an origin there would attribute the refusal to a
	// server that never saw the request.
	Origin string
	Server string

	// Source is where the tool the call NAMED comes from, in the same
	// grammar, whether or not it answered: set by the surface on every
	// call whose name it resolved to a registered tool (the ones it
	// refused before any tool ran, because the tool was not offered here,
	// a guard held it or an argument was outside its schema, as much as the
	// ones a tool answered), and empty on a name nothing registered.
	//
	// BESIDE Origin RATHER THAN IN PLACE OF IT, because the two answer
	// different questions: Origin is who served the call, and Source is
	// whose tool was asked for, which is what a count of a server's
	// refused calls is filed under. On a call a tool answered they are one
	// value.
	Source string

	// Absorbed is the calls the run's call log took in from this call's
	// OWN WORK once it returned — a `delegate`'s workers, each counting its
	// calls on a fork of the call's own (internal/agent/turnctx's
	// CallLog.Own) — set by a surface that admitted the call
	// ([Surface.Admit]). This loop never reads it, since its run's log holds
	// them already: it is for a caller that records the call where a LATER
	// segment's log is seeded from — a bridged run's tool log, kept beside its
	// row — and has to record them with it, or that segment counts fewer calls
	// than the run made.
	Absorbed []Called
}

// Called is one call as a run's call log counts it: its tool, and the digest
// of what it asked for — a call [ToolResult.Absorbed] hands on.
//
// THIS PACKAGE'S OWN TYPE, not the call log's: the loop is the Dashboard
// Assistant's too, which reaches nothing of a seat's turn
// (internal/assistant's import gate), so it names a call by the two strings a
// call log counts it by rather than by the turn context's type.
type Called struct {
	Tool   string
	Digest string
}

// CallPanic is a panic an admitted call raised, raised again by the surface
// that admitted it ([Surface.Admit]) carrying what the call's own work had
// added to the run's call log by then ([ToolResult.Absorbed]) — which the
// run's log absorbs whether or not the call returns, so a caller that records
// the call where a later segment's log is seeded from records that work beside
// the call that broke, as it would have beside one that answered. Value is
// what the call panicked with; [PanicValue] is what a recovery logs.
type CallPanic struct {
	Value    any
	Absorbed []Called
}

// PanicValue is a recovered panic as the call raised it, and what its own work
// absorbed where a surface carried that out with it ([CallPanic]).
func PanicValue(recovered any) (any, []Called) {
	if p, ok := recovered.(*CallPanic); ok {
		return p.Value, p.Absorbed
	}
	return recovered, nil
}

// Refusal is the call's class, read out of [ToolResult.Cause] by
// [mcp.RefusalOf]: "" for a success and for a failure nothing in this engine
// classified.
func (r ToolResult) Refusal() mcp.Refusal {
	return mcp.RefusalOf(mcp.Result{Output: r.Output, Failed: r.Failed, Cause: r.Cause})
}

// Unknown reports whether the call's write may have landed, by
// [mcp.UnknownOf].
func (r ToolResult) Unknown() bool {
	return mcp.UnknownOf(mcp.Result{Output: r.Output, Failed: r.Failed, Cause: r.Cause})
}

// Execution records one tool call for the prior-work ledger and the phase
// record. It is the engine's own account of what ran, which is what makes a
// self-iterate round able to tell a delivery that already fired from one the
// model only described.
type Execution struct {
	Round int
	Name  string
	Args  map[string]any

	// CallID is the harness's own id for the call, where its record or the
	// call itself named one, and the loop's otherwise — what the
	// conversation pairs the call's result with.
	CallID string

	// Output is the tool's own output, as it returned it.
	Output string
	Failed bool

	// OutputBytes is the whole output's size where Output is only its opening,
	// ending in the marker of the record that cut it: an executor run's call
	// its log kept cut (internal/sandbox's BridgeCall.OutputBytes). 0 where
	// Output is whole. Set by the run's collection alone. A record that
	// redacts Output reads that opening only as far as its redaction settles:
	// a credential the cut ran across left a head no rule knows.
	OutputBytes int

	// Images is what the answer's images were, by type and size: the bytes
	// went to the harness and no record keeps them.
	Images []mcp.ImageRecord

	// StartedAt is when the call was handed to the surface, in UTC, and
	// Duration how long the surface took to answer, measured on the monotonic
	// clock (time.Now's, unless a caller hands the loop its own: [Config.Now])
	// so a wall-clock correction cannot report a negative or inflated one.
	//
	// Measured HERE, around the [Admitted] call, because a reader asks which
	// call held a slow round: the round's span covers the model's request only,
	// the phase's everything. Both are zero on an execution nothing timed (a
	// call answered rather than run: unparsed arguments, a tool not offered, a
	// run that ended first), and zero means "not measured", never "instant".
	StartedAt time.Time
	Duration  time.Duration

	// Origin and Server are [ToolResult.Origin] and [ToolResult.Server]:
	// who answered the call, empty when nobody did.
	Origin string
	Server string

	// Source is [ToolResult.Source]: whose tool the call named, answered or
	// refused, and empty for a name nothing registered.
	Source string

	// Refusal is the class of a failed call the engine classified
	// ([ToolResult.Refusal]): the surface's for a call it refused before
	// any tool ran, the tool's own for one a first-party tool refused, and
	// [mcp.RefusalUnavailable] for a call to an MCP server that was not
	// running. Empty on a success and on a third-party server's own
	// failure, which the engine does not classify.
	Refusal mcp.Refusal

	// Held is an executor run's call held for a person's approval — recorded
	// failed, since nothing it asked for happened, and no failure of
	// anybody's: the run's question for a person — and Approved the call they
	// let be made. Both WITHHOLD their arguments, which ride the run's record
	// sealed and are never on a record in the clear: Args is empty on either,
	// and a reader that draws it says the arguments are sealed rather than
	// that the call sent none. Never set on a call of the loop's own.
	Held, Approved bool

	// ArgsUnknown is why no record says what the call was made with, "" on
	// every call whose Args are what it was made with (a call made with none
	// among them). Args is not what the call sent wherever it is set, empty
	// or the object a harness made of text that did not parse, and a reader
	// that draws the call says the arguments are not known, and why, rather
	// than drawing Args: drawn `{}`, the call reads as the tool called with
	// none, a different call. Set by the loop on its own call whose arguments
	// did not parse, and on an executor run's call by its collection
	// (internal/agent/ledger's Call.ArgsUnread and Call.Unfinished).
	ArgsUnknown ArgsUnknown
}

// ArgsUnknown is why a call's arguments are not known ([Execution.ArgsUnknown]).
//
// TWO REASONS, kept apart because they tell a reader different things: a call
// whose arguments did not read was answered for them (by the loop, or the
// bridge, unrun) or its record was damaged, so its result says what became of
// it; a call still running as its round was read may have taken effect, and
// its result says so. Drawn alike, the second read as a call refused for its
// arguments, which a person would not check before having it made again.
type ArgsUnknown string

const (
	// ArgsUnread is a call made with arguments in text that could not be
	// read: what the model wrote did not parse, and the call was answered
	// unrun; or the record of an executor run's call holds text that does
	// not read back (internal/agent/ledger's Call.ArgsUnread).
	ArgsUnread ArgsUnknown = "unread"
	// ArgsUnkept is an executor run's call still in flight when its round's
	// calls were read, whose log entry kept its identity alone, so no record
	// holds what it was called with (internal/agent/ledger's
	// Call.Unfinished).
	ArgsUnkept ArgsUnknown = "unkept"
)

// ArgsUnknowns is the closed set, in a fresh slice.
func ArgsUnknowns() []ArgsUnknown { return []ArgsUnknown{ArgsUnread, ArgsUnkept} }

// Valid reports whether a is one of [ArgsUnknowns].
func (a ArgsUnknown) Valid() bool { return slices.Contains(ArgsUnknowns(), a) }

// Round is one model request of the loop: when it was made, how long the model
// took to answer, who answered and what it cost.
//
// THE MODEL'S HALF OF A ROUND ONLY. The round's tool calls are timed on their
// own [Execution] rows, since each answers its own question ("which call held
// this round?") and folding them in would make a slow model and a slow tool the
// same number. A round's wall clock is its StartedAt to the end of its last
// call.
//
// Recorded for every request a harness's record showed, corrective re-prompts
// included: each is priced. A harness whose record shows no requests has its
// whole run recorded as one round, untimed.
type Round struct {
	// Round is one-based, on the same scale as [Execution.Round] and
	// [Narration.Round], so the three lists join on it.
	Round int

	// StartedAt is when the request was made — when its harness had everything
	// it needed to ask — in UTC, and Duration how long it took to answer,
	// on the monotonic clock (time.Now's, unless a caller hands the loop its
	// own: [Config.Now]).
	StartedAt time.Time
	Duration  time.Duration

	// Model is the model the completion says served this round — the
	// billable fact, which a fallback chain makes differ between rounds.
	Model string

	// InputTokens and OutputTokens are this round's own spend, and
	// CacheRead and CacheWrite the share of InputTokens the provider's
	// prompt cache served or stored (see [llm.Completion]). A breakdown of
	// InputTokens, never an addition to it.
	InputTokens  int
	OutputTokens int
	CacheRead    int
	CacheWrite   int

	// ToolCalls is how many calls the model asked for this round — the
	// count of [Execution] rows on this round, unless the loop stopped
	// before running them all (a suspend, a closed fence).
	ToolCalls int

	// StopReason is why the model stopped writing this round's response
	// ([llm.StopReason]): an answer, or calls to run. Empty where its
	// backend reported none.
	StopReason llm.StopReason
}

// Invocation is one harness run of the loop: one process, driving its own loop
// over the phase's tools, from launch to exit.
//
// THE UNIT THE ENGINE OBSERVES FOR EVERY HARNESS. A [Round] is one model request,
// which a harness's own record shows for most harnesses and not for all; a run is what
// the engine starts and ends itself, so it is on every record whatever the
// harness reports.
type Invocation struct {
	StartedAt time.Time
	Duration  time.Duration

	// ProviderKey and Model are the entry and the model that served the
	// run, where its answer named them.
	ProviderKey string
	Model       string

	// Outcome is how the run ended — see [InvocationOutcome].
	Outcome InvocationOutcome

	// FirstRound and LastRound are the rounds the run made, both inclusive,
	// on [Round.Round]'s scale; both zero for a run that made no request.
	// Named rather than left to a reader to place by time, because an
	// unobserved run's round has no instant of its own — and a phase's runs
	// are sequential, so a run's rounds are one contiguous stretch.
	FirstRound, LastRound int

	// RequestsObserved says the harness's record showed the run's model
	// requests, each a [Round]. False: the whole run is recorded as one.
	RequestsObserved bool

	// The run's spend — every request of it, as the backend reported it.
	InputTokens  int
	OutputTokens int
	CacheRead    int
	CacheWrite   int

	// Calls is how many of the phase's tools the run called.
	Calls int
}

// InvocationOutcome is how a harness run ended.
type InvocationOutcome string

const (
	// OutcomeEnd is a run whose model stopped: its last response called
	// nothing.
	OutcomeEnd InvocationOutcome = "end"
	// OutcomeCap is a run its harness's own turn cap ended.
	OutcomeCap InvocationOutcome = "cap"
	// OutcomeStopped is a run the engine ended: the phase finished,
	// parked, paused, ran out of rounds or was stopped.
	OutcomeStopped InvocationOutcome = "stopped"
	// OutcomeFailed is a run that failed — its harness's error, or no harness.
	OutcomeFailed InvocationOutcome = "failed"
)

// InvocationOutcomes is the closed set, in a fresh slice.
func InvocationOutcomes() []InvocationOutcome {
	return []InvocationOutcome{OutcomeEnd, OutcomeCap, OutcomeStopped, OutcomeFailed}
}

// Valid reports whether o is one of [InvocationOutcomes].
func (o InvocationOutcome) Valid() bool { return slices.Contains(InvocationOutcomes(), o) }

// RunningCall is the tool call in flight: named on the live view BEFORE the
// surface runs it and cleared once it returns.
//
// It is the one thing a round's records cannot say, because an [Execution] is
// appended only once its call has answered. Without it, a seat whose round
// queried a slow MCP server showed its model's last words and nothing after
// them for as long as the call took — indistinguishable from a seat that had
// stalled.
type RunningCall struct {
	// ID is the call's id, on the [Execution.CallID] rule — what tells two
	// calls of one response running side by side apart.
	ID string

	// Round is the round the call belongs to, on the [Execution.Round]
	// scale.
	Round int
	Name  string
	Args  map[string]any
	// StartedAt is when it was handed to the surface, in UTC — what a
	// reader subtracts from now to say "running for 2m 41s".
	StartedAt time.Time
}

// Steerer is a running turn's notes, as the loop reads them.
//
// An interface rather than the box itself because the loop must not know who
// sent a note or how it is worded to a model: the caller renders each one and
// records its delivery, and the loop's whole part is WHERE it lands — see
// [Config.Steer].
type Steerer interface {
	// Drain takes every note waiting, rendered as the user message the
	// model reads, for the round about to run — one-based, on this
	// invocation's scale.
	Drain(round int) []SteerNote

	// Waiting reports a note waiting, without taking it: a run that has
	// one waiting is ended once its calls in flight are answered, so the
	// next run reads it.
	Waiting() bool
}

// SteerNote is one note, rendered.
type SteerNote struct {
	// ID is the note's identity, carried onto the round's [SteerMark].
	ID string
	// Message is the user message the model reads.
	Message string
}

// SteerMark records that a note entered the conversation, and at which round:
// the round whose provider call was the first to read it.
type SteerMark struct {
	// Round is on the same one-based scale as [Execution.Round], so a
	// reader puts the note beside the round it changed.
	Round int
	ID    string
}

// roundKey carries the round a tool call runs in on the context the surface is
// handed; see [CallRound].
type roundKey struct{}

// roundOffsetKey carries the rounds a caller's phase already ran before this
// invocation of the loop; see [WithRoundOffset].
type roundOffsetKey struct{}

// WithRoundOffset declares that the phase this loop runs for has already run
// `prior` rounds before this invocation, so the round [CallRound] reports to a
// tool is on the PHASE's scale rather than the invocation's.
//
// It exists because a phase can run the loop more than once — an extension
// continues it, and a corrective the last invocation withheld is read past its
// budget (internal/agent/runner) — and the loop numbers its own rounds from 1
// every time. The records it returns are renumbered by the caller afterwards
// ([Result] is a value it can shift), but a tool that asks its round mid-call
// cannot wait for that: a call in the first round of an extension continuing
// a twenty-round phase would be told round 1 while the phase's record states
// it in round 21.
func WithRoundOffset(ctx context.Context, prior int) context.Context {
	if prior <= 0 {
		return ctx
	}
	return context.WithValue(ctx, roundOffsetKey{}, prior)
}

// CallRound is the round the calling tool runs in, on the phase's scale (the
// one-based scale its records state the call on, which a caller that runs the
// loop again declares with [WithRoundOffset]), and false outside a tool call
// this loop made.
//
// Read by a tool whose answer depends on which round asked, never by the loop
// itself: the assistant's brief turn refuses a read in a round kept for its
// answer, says so on the last round that may read, and makes a refused answer
// in the last round final (internal/assistant). A worker spawned by a delegate
// call is told its parent's round by its caller ([subagent.Config]) instead:
// the delegate tool is served only on an executor run's surface, whose calls
// arrive over the tool bridge, where no loop stamps one.
func CallRound(ctx context.Context) (int, bool) {
	round, ok := ctx.Value(roundKey{}).(int)
	return round, ok
}

// withCallRound stamps the round a call runs in, offset onto the phase's scale.
func withCallRound(ctx context.Context, round int) context.Context {
	prior, _ := ctx.Value(roundOffsetKey{}).(int)
	return context.WithValue(ctx, roundKey{}, prior+round)
}

// modelKey carries the model a tool call was made on; see [CallModel].
type modelKey struct{}

// CallModel is the model the tool call ctx carries was made on: in this loop's
// own dispatch the ROUND's — the model the harness's record named for it, else the
// provider's configured one, the precedence [Round.Model] records — and over
// the MCP bridge, where a seat's executor makes the call, the model
// the run's launch pointed that harness at; "" where neither set it, a bridged
// call whose launch named no model and left the harness to choose its own.
//
// Read by a tool whose write has to say which model made it — a seat's code
// write names it on its push row — and never by the loop itself. ONE VALUE
// FOR A RUN WHICHEVER PATH MADE THE CALL: a dispatched round and a bridged call of
// the same seat set it from the same source of truth for that path, so one
// run's pushes name one model.
func CallModel(ctx context.Context) string {
	model, _ := ctx.Value(modelKey{}).(string)
	return model
}

// WithCallModel is ctx carrying the model a tool call is made on — THE ONE
// SETTER of [CallModel]: called by this loop's dispatch beside the round it
// stamps, and by the MCP bridge for a call a harness made, with the model
// the run's launch named. Two setters spelling the key would be two places a
// call could carry a model the other path never sets.
func WithCallModel(ctx context.Context, model string) context.Context {
	return context.WithValue(ctx, modelKey{}, model)
}

// Narration is one round's model turn (what it said) KEPT ATTACHED TO ITS
// ROUND.
//
// [Result.Text] joins every round's turn into one string, lossy about WHICH
// round said what and un-joinable except by guessing (parts are separated by a
// blank line, and prose contains them). So the split is recorded where it is
// known, when the round's assistant message is appended, with the round number
// recorded rather than inferred from position, as [Execution] does: a resumed
// phase starts with a conversation that already holds assistant turns, so the
// k-th message is not round k.
type Narration struct {
	Round int
	// Content is the visible prose of that turn.
	Content string

	// Declined marks a round that answered with prose and NO tool call in
	// a loop that had to end in one — it declares terminators. Recorded on the round rather than inferred
	// downstream, because a reader cannot tell this round from an ordinary
	// last word: both are prose with no calls, and only the loop knows the
	// phase it belonged to could not finish that way.
	//
	// Whether the loop asked again is not a second flag: a later round
	// exists exactly when it did. A declined round that is the phase's
	// LAST is one the bound or the budget left unanswered, and the phase
	// ended without its submission.
	Declined bool
}

// SpendOutcome is the shared counter's answer to a spend.
//
// It carries the REFUSING SCOPE, not a boolean, because re-reading the caps to
// find which budget said no is a read a peer's spend can invalidate. And the
// WINDOW it refused in: a ceiling is per calendar window (day, ISO week or
// month on the company's clock), so "out" says nothing of when there is room
// again. Period, Window and ResetsAt are the refusing window as the counter
// named it, the one ending last where several refused (when the scope next
// admits the charge without a ceiling being raised); all are empty for a
// refusal with no calendar window, a sub-agent call's own slice.
type SpendOutcome struct {
	OK    bool
	Scope string

	// Used and Limit are the refusing window's spend and ceiling. Used is
	// the spend as the refused round LEFT it — the round is recorded (see
	// [BudgetMeter]) — so a refusal reads past its Limit by that round. A
	// standing refusal ([BudgetMeter.Refused]) refused no round of its
	// own, so its Used is the window's spend as the meter last read it:
	// at the Limit or past it, since that is what made it certain.
	Used  int
	Limit int

	// Period is the refusing window's period, Window its label
	// (`2026-09-23`, `2026-W39`, `2026-09`) and ResetsAt the instant it
	// turns over, when its allowance comes back: what the agent and a
	// person are told. The meter judges the window's end itself.
	Period   period.Period
	Window   string
	ResetsAt time.Time //fleettime:local shown and told, never judged

	// Day is the label of the budget day the charge counted in (the day
	// window the meter cut for it), on every answer [BudgetMeter.Spend]
	// gives, an error's included, so the record of the spend names the
	// day its budget counted it in ([DaySpend]). Empty from a meter that
	// cuts no day of its own.
	Day string
}

// BudgetMeter is the shared token counter a turn charges.
//
// Refused is CERTAIN, NEVER LIKELY: true only for a window seen with no room
// for a single token, by ceilings fixed for the meter's life on a counter
// nothing takes spend back from, so every later charge in it is refused. It
// stops at the window's turnover ([SpendOutcome.ResetsAt]); a calendar-less
// window (a worker's slice) never turns over. The meter is told of EVERY
// charge its turn makes, so it misses only spend outside it (another seat, a
// background pass), left to the next charge, the gate. It judges ON THE
// FLEET'S TIME, the end never early: a peer may roll the shared counter to the
// next window first and the meter hold on a little longer, the closed
// direction, losing only work never billed. See the engine's meter for why.
type BudgetMeter interface {
	// Spend records tokens a model call has ALREADY SPENT, and answers whether
	// they fitted, in ONE operation against the shared counter.
	//
	// Already spent: the loop charges a round once its reply is in, as the
	// harness's record shows it, before any tool the round asked for runs. So a
	// refusal decides what FOLLOWS: its tools do not run and no later model call
	// is made ([BudgetMeter.Refused]); a record showing no requests charges the
	// whole run once over. It does not undo the round, which the vendor billed:
	// a meter must record a refused round as an admitted one, or it understates
	// the company by the round that crossed the cap. An error means the counter
	// could not be reached, which is not a refusal.
	Spend(ctx context.Context, tokens int) (SpendOutcome, error)

	// Refused reports a refusal every further charge is CERTAIN to meet, from
	// what this meter has already been told, asking the counter nothing. A
	// caller asks it immediately before each model call it is about to make
	// (the next run, the round-cap judge, the next phase, a sibling worker, the
	// executor's launch) and makes none on true, which the vendor would bill
	// and then refuse. It is a refusal, NOT A FORECAST: a meter whose counter
	// records refusals records this one there too (hence the context), once per
	// window and never changing the answer, so ask only where a call is about
	// to be made, never to look. Certainty is stated on [BudgetMeter]. The
	// outcome names the counter's own rule (the company's before the seat's, the
	// window ending last within a scope) over every window known full, and is
	// what the caller reports ([Refusal]).
	Refused(ctx context.Context) (SpendOutcome, bool)

	// Day is the label of the budget day a charge made now would count in,
	// asking the counter nothing: the day a record names for spend no
	// charge carried (a phase whose calls charged no tokens), by the same
	// cut [BudgetMeter.Spend] makes. Empty from a meter that cuts no day.
	Day() string
}

// Refusal is the error a meter's standing refusal answers, or nil: nil for a
// nil meter, and nil while no refusal stands ([BudgetMeter.Refused]).
//
// It is the question the loop asks before every run and every call, exported
// because the loop is not the only frame that calls a model on a turn's meter:
// the round-cap judge, the executor's launch and the engine's auxiliary
// seam before each of the turn's auxiliary calls ask it too, so every call in
// a turn is stopped by the same answer — and, since a true answer is a
// refusal of the call the caller was about to make, recorded by the same
// meter. Ask it only there.
func Refusal(ctx context.Context, meter BudgetMeter) error {
	if meter == nil {
		return nil
	}
	outcome, refused := meter.Refused(ctx)
	if !refused {
		return nil
	}
	return budgetError(outcome)
}

// ErrBudgetExhausted is returned when a spend was refused. Callers branch on
// it: a phase that stopped because the company ran out of tokens is a
// different event from one whose provider failed, and they are reported
// differently.
var ErrBudgetExhausted = errors.New("toolloop: token budget exhausted")

// BudgetError carries which scope refused, and in which calendar window — see
// [SpendOutcome], whose fields it carries unchanged.
type BudgetError struct {
	Scope string
	Used  int
	Limit int

	Period   period.Period
	Window   string
	ResetsAt time.Time //fleettime:local shown and told, never judged
}

// Error names the window and when it resets where the refusal has one, because
// that is the half an operator acts on: a day that resets tonight and a month
// that resets in three weeks are different decisions about raising a ceiling.
func (e *BudgetError) Error() string {
	if e.Window == "" {
		return fmt.Sprintf("%s (%s budget: %d/%d)", ErrBudgetExhausted, e.Scope, e.Used, e.Limit)
	}
	return fmt.Sprintf("%s (%s %s budget, window %s: %d/%d, resets %s)", ErrBudgetExhausted,
		e.Scope, e.Period, e.Window, e.Used, e.Limit, e.ResetsAt.UTC().Format(time.RFC3339))
}

// Is makes every budget breach match [ErrBudgetExhausted], so a caller can test
// the class without naming which ceiling was hit.
func (e *BudgetError) Is(target error) bool { return target == ErrBudgetExhausted }

// Progress is the in-flight view of a running loop.
//
// Its whole reason to exist is the FAILURE path. When the loop returns an
// error there is no Result to publish, so a phase that died used to leave
// behind only its "phase started" event — the dashboard showed an in-flight
// call with no response and no reason. The caller holds this, so its error
// branch can still publish what the phase managed: the conversation so far,
// the calls that ran, the tokens already billed, and which round it died on.
//
// Guarded because the caller reads it from a different goroutine than the one
// running the loop — which is exactly the situation it exists for.
type Progress struct {
	mu           sync.Mutex
	messages     []llm.Message
	executions   []Execution
	narration    []Narration
	rounds       []Round
	invocations  []Invocation
	inputTokens  int
	outputTokens int
	cacheRead    int
	cacheWrite   int
	days         []DaySpend
	roundsUsed   int
	maxRounds    int
	model        string
	providerKey  string
	steers       []SteerMark
}

// Snapshot freezes the partial state into a Result.
//
// ExhaustedRounds stays false: the loop did not run out of rounds, it died,
// and the phase event's own failure flag carries that. Conflating them makes
// a crashed phase read as one that worked to its limit.
func (p *Progress) Snapshot() Result {
	p.mu.Lock()
	defer p.mu.Unlock()
	return Result{
		Text:         assistantText(p.messages),
		InputTokens:  p.inputTokens,
		OutputTokens: p.outputTokens,
		CacheRead:    p.cacheRead,
		CacheWrite:   p.cacheWrite,
		Days:         slices.Clone(p.days),
		Executions:   append([]Execution(nil), p.executions...),
		Narration:    append([]Narration(nil), p.narration...),
		Rounds:       append([]Round(nil), p.rounds...),
		Invocations:  append([]Invocation(nil), p.invocations...),
		RoundsUsed:   p.roundsUsed,
		MaxRounds:    p.maxRounds,
		Model:        p.model,
		ProviderKey:  p.providerKey,
		Messages:     append([]llm.Message(nil), p.messages...),
		Steers:       append([]SteerMark(nil), p.steers...),
	}
}

// record replaces the partial state with the loop's view as it stands. Handed
// a [Result] rather than a positional list, because the list had grown to
// eleven values of four types and a transposition compiles.
func (p *Progress) record(res Result) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.messages = append([]llm.Message(nil), res.Messages...)
	p.executions = append([]Execution(nil), res.Executions...)
	p.narration = append([]Narration(nil), res.Narration...)
	p.rounds = append([]Round(nil), res.Rounds...)
	p.invocations = append([]Invocation(nil), res.Invocations...)
	p.inputTokens, p.outputTokens = res.InputTokens, res.OutputTokens
	p.cacheRead, p.cacheWrite = res.CacheRead, res.CacheWrite
	p.days = slices.Clone(res.Days)
	p.roundsUsed, p.maxRounds, p.model = res.RoundsUsed, res.MaxRounds, res.Model
	p.providerKey = res.ProviderKey
	p.steers = append([]SteerMark(nil), res.Steers...)
}

// Result is one loop invocation's outcome.
type Result struct {
	// Text is the conversation's assistant turns as one displayable
	// string — reasoning included, a corrective's repeats excluded. See
	// [assistantText] for which turns it carries and why.
	Text         string
	InputTokens  int
	OutputTokens int
	Executions   []Execution
	RoundsUsed   int
	Model        string

	// ProviderKey is the configured entry that served the phase, latched
	// with Model and by the same precedence: the first completion that
	// names one wins, and [Config.ProviderKey] stands in until then. NOT
	// the same question as Model — a chain serves several models under one
	// key and one model can sit under several keys.
	ProviderKey string

	// CacheRead and CacheWrite total the rounds' own ([Round.CacheRead]):
	// how much of InputTokens a provider's prompt cache served, and how
	// much it stored. A breakdown of InputTokens, never an addition to it.
	//
	// THE ONE PRODUCER of these numbers in the engine. Every backend reports
	// them on its completion and nothing kept them past the round's span
	// attribute, so "how much of this seat's spend did the cache answer"
	// had no answer anywhere a person could read one.
	CacheRead  int
	CacheWrite int

	// Days is the tokens above per budget day they were charged in, in
	// label order ([DaySpend]): what a record of the spend counts in each
	// day. Unbounded here; a record bounds it ([FoldDays]).
	Days []DaySpend

	// Rounds is one entry per model request, in order: when it was made,
	// how long it took, who answered and what it cost. See [Round].
	Rounds []Round

	// MaxRounds echoes the cap this invocation ran under, so a caller that
	// renders "round 3 of 8" reads the cap the loop actually enforced
	// rather than a second copy of the config beside it.
	MaxRounds int

	// RunStartedAt is when the harness run in flight was started, in UTC — the
	// [Invocation.StartedAt] it will be recorded with — on a live snapshot
	// published while one is out, and zero between runs and on a finished
	// Result. Apart from [Result.RoundStartedAt] because a run is many
	// rounds: "this run has been going for 6m" and "this request for 40s"
	// are two different clocks.
	RunStartedAt time.Time

	// Running is the tool calls in flight, in the order they arrived,
	// present only on a live snapshot published while calls run — see
	// [RunningCall]. A LIST because a harness may issue a response's calls at
	// once. Never on a finished Result or a failure snapshot: a call that
	// has returned is an Execution, and one that never returned is the
	// failure.
	Running []RunningCall

	// Invocations is one entry per harness run, in order — see [Invocation].
	Invocations []Invocation

	// RoundStartedAt is when the latest round's request was made, in UTC,
	// on a live snapshot: the request in flight while the model is still
	// answering, and the round whose tools are running after it has. What
	// a live view counts "this round has taken 40s" from. A request is in
	// flight from the frame published as a run opens or as the last call
	// of the previous response is answered, and [Result.RoundsUsed] counts
	// it from there, so a snapshot whose RoundStartedAt is later than every
	// [Round] in [Result.Rounds] is a request in flight and one equal to
	// the last is that round's tools. Zero on a finished Result, whose
	// [Result.Rounds] carry every start.
	RoundStartedAt time.Time

	// Narration is per-round what Text is in aggregate. Both are published:
	// Text is what every existing consumer and every already-stored event
	// reads, and the envelope evolves additive-only.
	Narration []Narration

	// Partial is the round being written RIGHT NOW, present only on a live
	// snapshot and never on a finished Result. It is deliberately separate
	// from Narration: a consumer must be able to tell text that is still
	// arriving from text the model has committed to, and appending it to
	// Narration would make an in-flight fragment indistinguishable from a
	// finished round in every downstream reader.
	Partial *Partial

	// Messages is the conversation as the loop left it, including
	// everything it appended.
	Messages []llm.Message

	// Steers is every person's note this invocation delivered, in order,
	// each with the round that first read it. The note itself is in
	// Messages; this is what says which round it changed.
	Steers []SteerMark

	// ExhaustedRounds means the loop hit MaxRounds with the model still
	// asking for tools. Distinct from a clean finish, because the caller
	// may extend the cap rather than accept a truncated phase.
	//
	// NEVER SET ON A LOOP A TERMINATOR ENDED, even on the budget's last
	// round, where the round's last message is still a call: a phase that
	// submitted is finished, and reporting it exhausted had its caller pay
	// the extension judge, and then run granted rounds, for a phase that
	// had nothing left to do.
	ExhaustedRounds bool

	// Withheld is the finishing corrective this invocation EARNED AND DID
	// NOT SEND: its last round ended without the finishing call, the run of
	// declines still had allowance, and no round was left to read it in.
	// Empty otherwise, including in a loop with no terminators.
	//
	// Not appended to Messages, because nothing may be on the record that
	// nothing answered. Handed back because the round the budget ended on is
	// where a phase most naturally SUBMITS, and only the caller knows whether
	// it may run past this budget: one that can appends this as a user
	// message and continues, one that cannot ends there and rescues.
	Withheld string

	// CorrectivesSpent is the finishing allowance the current run of
	// declined rounds has used, as the loop ended — the count a
	// continuation passes back as [Config.CorrectivesSpent], plus the one
	// it sends.
	CorrectivesSpent int

	// EmptyAnswers counts the rounds that produced neither prose nor a tool
	// call — a model that spent its output on hidden reasoning and stopped.
	//
	// It exists because the loop now CORRECTS that round instead of the
	// harness backend failing the call, and a condition that used to fire
	// llm_unavailable would otherwise become invisible: a seat whose model
	// answers nothing every round now produces quiet rescues rather than a
	// failure event. The count rides the phase record, at the layer that
	// knows which seat and which phase, so the diagnosis survives.
	EmptyAnswers int

	// Suspended and its companions are set when a tool suspended the loop.
	// The pending call is left UNANSWERED in Messages — exactly one
	// dangling tool call, the one its caller's resume answers.
	Suspended         bool
	PendingToolCallID string
	PendingToolName   string
}

// partialInterval bounds how often a round in flight republishes.
//
// 200ms. Below the ~250ms at which appearing text stops reading as live, and
// it caps a running seat at five frames a second against a socket hub that
// broadcasts one frame per progress event, throttles nothing itself, and
// drops the oldest once 512 are queued for a client. A frame per token would
// spend that entire queue on a single paragraph and evict the seat's own
// earlier rounds on the way.
const partialInterval = 200 * time.Millisecond

// Partial is a round in the middle of being written.
//
// Abandoned holds attempts that a provider or credential gave up on partway
// through, oldest first. They are KEPT rather than erased because a reader has
// already seen that text: making it vanish reads as a glitch, and "this model
// wrote four hundred characters and then died" is exactly what an operator
// debugging a flaky provider needs. They live only as long as the round does —
// once it completes, the authoritative narration replaces the whole thing.
type Partial struct {
	Round     int
	Content   string
	Abandoned []Narration
}

func (p *Partial) clone() *Partial {
	if p == nil {
		return nil
	}
	dup := *p
	dup.Abandoned = append([]Narration(nil), p.Abandoned...)
	return &dup
}

// Config is one loop run.
type Config struct {
	// Provider and Surface are required.
	Provider llm.Provider
	Surface  Surface

	// Host is where this loop's tool sessions are opened — this process's
	// [toolsession.Host]. Required: every caller of this loop offers tools,
	// and a harness reaches them only through a session.
	Host *toolsession.Host

	// ServerTitle is how the session names itself in a harness's handshake —
	// the seat, for the harness's own logs. Empty takes the phase.
	ServerTitle string

	// ProviderKey is the providers.llm key Provider was resolved under —
	// a chain's HEAD. It stands in for the entry that served exactly as
	// Provider.Model() stands in for the model: until a completion names
	// one ([llm.Completion.ProviderKey]), and on a phase that never got a
	// completion at all. Optional; empty leaves [Result.ProviderKey] to
	// the completions alone.
	ProviderKey string

	// Messages is the starting conversation. The loop appends to a copy;
	// the result carries the full conversation.
	Messages []llm.Message

	// Images are handed to the model beside every round's prompt
	// ([llm.Request.Images]): each round is a fresh launch of the harness,
	// which sees only what that round is handed.
	Images []llm.Image

	// MaxRounds bounds the model requests. Required and positive.
	MaxRounds int

	// TerminateAfter names tools that end the loop once they have run
	// SUCCESSFULLY, even if the model asked for more: a delivered phase that
	// keeps going re-decides what is done. A failed call does not terminate;
	// its failure went back to the model and the retry must happen.
	//
	// DECLARING ONE IS DECLARING HOW THE LOOP FINISHES. Without terminators a
	// run that stops with no call is the model's answer; with them it cannot be
	// (a successful terminator ends the run), so the loop re-prompts with a
	// FINISHING corrective naming these tools, under [MaxFinishingCorrectives].
	// ONLY A TERMINATOR THE SURFACE OFFERS COUNTS: one it does not carry cannot
	// be called, so a loop offering none reads prose as its answer, as one
	// that declared none.
	TerminateAfter []string

	// LastRoundNote is said to the model as a user message before its last
	// round: a run that would go on into it ends once the calls of the round
	// before are answered, as for a person's note. Empty says nothing.
	LastRoundNote string

	// CorrectivesSpent is how many finishing correctives the run of
	// declines this invocation CONTINUES has already been sent — by an
	// earlier invocation of the same phase, the withheld one its caller
	// appended included. It seeds the allowance, so a continuation shares
	// [MaxFinishingCorrectives] with the invocation before it rather than
	// starting a fresh pair. Zero for every invocation that does not
	// continue a run of declines.
	CorrectivesSpent int

	// Review reads a run that ended in prose, once per invocation: a
	// non-empty note is said to the model as a user message, and
	// [ReviewRounds] past MaxRounds answer it. Nil reviews nothing.
	Review func(answer string) string

	// AllowSuspend permits a tool to suspend this loop — see
	// [ToolResult.Suspend]. Only the Dashboard Assistant's turn sets it: no
	// phase of a seat's turn persists a partial conversation, since the
	// one that outlives its process, the executor, is its harness's own run.
	AllowSuspend bool

	// Budget is the shared counter. Nil disables charging, which is for
	// tests and for loops the caller has already charged.
	Budget BudgetMeter

	// Fence is checked before every harness run and before and after every one
	// of the phase's tool calls — because the calls are what reach outside
	// the engine. A non-nil error ends the loop and is returned unwrapped so
	// the caller can recognise its own sentinel.
	//
	// Nil is an open fence. The engine supplies [seat.Host.Fence], which
	// closes when this node stops holding the seat's grant.
	Fence func() error

	// PartialInterval bounds how often a response in flight republishes.
	// Zero takes [partialInterval]; a caller sets it only to make the
	// coalescing deterministic, which is the one honest reason to vary it.
	PartialInterval time.Duration

	// Now is the clock the loop's record reads: each run's, round's and tool
	// call's start and span ([Invocation], [Round], [Execution]), the call in
	// flight ([RunningCall.StartedAt]) and the run and round in flight on the
	// live view ([Result.RunStartedAt], [Result.RoundStartedAt]). Nil takes
	// time.Now, whose monotonic reading every span is measured on.
	//
	// A caller sets it only to decide a span exactly: a test clock moving as its
	// scripted model and tools say, where the wall clock adds a loaded runner's
	// scheduling. Called from several goroutines, some holding the loop's lock:
	// it must be concurrency-safe, must not block, and must not call the loop.
	// The loop's bounded waits (the park ahead of a harness's tool timeout, the
	// record and sibling-call waits) and the live text's pace are not on it.
	Now func() time.Time

	// StreamPartials asks the provider to stream, so a response's text
	// reaches OnProgress WHILE it is being written rather than only once it
	// is finished. Off leaves the provider's text unstreamed.
	StreamPartials bool

	// OwnPrompt says the loop's system prompt is its whole instruction, so
	// its runs are sent as calls that replace a vendor harness's own prompt
	// rather than keep it ([llm.Request.Agent] false). The zero value is a
	// seat at work, whose runs keep the harness's prompt and add the seat's
	// after it: every phase of a turn and every worker.
	//
	// The Dashboard Assistant sets it. It is not a seat: it acts as a
	// person, its harness is run with no tool of its own beside the engine's
	// server, and the harness's prompt is written for a harness at a
	// terminal whose tools it would describe.
	OwnPrompt bool

	// OnProgress receives the live view: when a run opens, as each model
	// response is read, before and after each tool call, and when the run
	// ends. Failures are the caller's business — telemetry must never fail
	// a phase — so this returns nothing. It is called from more than one
	// goroutine (a harness's calls arrive on their own), never concurrently.
	OnProgress func(Result)

	// Progress is the failure view. Nil means the caller does not want
	// partial state on the error path, which is a choice rather than a
	// default: every phase in the engine passes one.
	Progress *Progress

	// Steer is the running turn's notes from a person. A note enters the
	// conversation as a USER message before a run, and nowhere else: one
	// that arrives while a run is going ends that run once its calls in
	// flight are answered ([Steerer.Waiting]), and the next run reads it —
	// never as part of a tool's result, which any tool's output could
	// imitate.
	//
	// Nil is a loop nobody can steer: every sub-agent worker, the
	// extension judge and the onboarding pass. A worker is a leaf its
	// parent directs, and a note meant for the turn is read by the turn.
	Steer Steerer
}

func (c Config) validate() (err error) {
	defer origin.Stamp(&err)
	var errs []error
	if c.Provider == nil {
		errs = append(errs, errors.New("toolloop: Provider is required"))
	}
	if c.Surface == nil {
		errs = append(errs, errors.New("toolloop: Surface is required"))
	}
	if c.Host == nil {
		errs = append(errs, errors.New("toolloop: Host is required — a harness reaches the "+
			"phase's tools only through a session on it"))
	}
	if c.MaxRounds <= 0 {
		errs = append(errs, fmt.Errorf("toolloop: MaxRounds must be positive, got %d", c.MaxRounds))
	}
	if c.CorrectivesSpent < 0 || c.CorrectivesSpent > MaxFinishingCorrectives {
		errs = append(errs, fmt.Errorf("toolloop: CorrectivesSpent must be within 0..%d, got %d",
			MaxFinishingCorrectives, c.CorrectivesSpent))
	}
	return errors.Join(errs...)
}

// Run drives the loop: harness runs of the phase's provider, each calling the
// phase's tools through one [dispatcher], until the phase finishes, parks,
// runs out of rounds or is stopped.
//
// It returns a Result for every outcome that is not an engine failure —
// including a suspend and an exhausted round budget, both of which are things
// the phase did rather than things that went wrong. An error means the
// provider, the budget, the fence or the surface itself failed, and the caller
// publishes Progress.Snapshot() alongside it.
func Run(ctx context.Context, cfg Config) (_ *Result, err error) {
	defer origin.Stamp(&err)
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	d := newDispatcher(ctx, cfg, 0)

	// The loop's record. Written by this goroutine between runs and read by
	// a frame published from a call's goroutine during one, so every touch
	// is under rec.
	var rec sync.Mutex
	msgs := append([]llm.Message(nil), cfg.Messages...)
	var execs []Execution
	var narration []Narration
	var rounds []Round
	var invocations []Invocation
	var inTokens, outTokens, cacheRead, cacheWrite int
	var days []DaySpend
	var model, providerKey string
	var steers []SteerMark
	var served, keyServed bool
	var partial *Partial
	var runStarted time.Time

	finishingRetries := cfg.CorrectivesSpent
	emptyRetries := 0
	emptyAnswers := 0
	terminated, exhausted := false, false
	withheld := ""
	lastNoted := false
	// maxRounds is the budget, grown by the rounds a review grants.
	maxRounds, reviewed := cfg.MaxRounds, false

	// state is the loop's record as it stands, the one shape every exit and
	// every publish is built from — so a field added to the Result cannot
	// reach the finished record and miss the live one, or the reverse. On a
	// live frame it includes what the run in flight has done so far.
	state := func(live bool) Result {
		out := Result{
			Text:         assistantText(msgs),
			InputTokens:  inTokens,
			OutputTokens: outTokens,
			CacheRead:    cacheRead,
			CacheWrite:   cacheWrite,
			Days:         slices.Clone(days),
			Executions:   append([]Execution(nil), execs...),
			Narration:    append([]Narration(nil), narration...),
			Rounds:       append([]Round(nil), rounds...),
			Invocations:  append([]Invocation(nil), invocations...),
			RoundsUsed:   d.roundsUsed(),
			MaxRounds:    maxRounds,
			Model:        model,
			ProviderKey:  providerKey,
			Messages:     append([]llm.Message(nil), msgs...),
			Steers:       append([]SteerMark(nil), steers...),
		}
		if live {
			more := d.snapshot()
			out.Messages = append(out.Messages, more.messages...)
			out.Text = assistantText(out.Messages)
			out.Executions = append(out.Executions, more.executions...)
			out.Narration = append(out.Narration, more.narration...)
			out.Rounds = append(out.Rounds, more.rounds...)
			out.Running = d.running()
			// THE ROUND IN FLIGHT, and when it began: the request a run's
			// harness is making while the model answers, or the round whose
			// calls are running — see [Result.RoundStartedAt].
			round, started := d.inFlight(d.now())
			out.RoundsUsed, out.RoundStartedAt = round, started.UTC()
		}
		return out
	}
	publish := func() {
		if cfg.Progress == nil && cfg.OnProgress == nil {
			return
		}
		rec.Lock()
		defer rec.Unlock()
		live := state(true)
		if cfg.Progress != nil {
			// WHAT SERVED, never the placeholder: a phase whose every
			// provider refused before one response came back was served by
			// nobody, and naming the head on its failure record would
			// charge it for a call it never answered.
			recorded := live
			recorded.Running = nil
			if len(live.Rounds) == 0 {
				recorded.Model, recorded.ProviderKey = "", ""
			}
			cfg.Progress.record(recorded)
		}
		if cfg.OnProgress != nil {
			// A PARTIAL ENDS WHERE ITS RESPONSE IS READ: from then the
			// narration is the round's text, and a frame carrying both
			// shows one round twice.
			if partial != nil && d.committed(partial.Round) {
				partial = nil
			}
			live.Partial = partial.clone()
			live.RunStartedAt = runStarted
			cfg.OnProgress(live)
		}
	}
	d.onFrame = publish

	for {
		// The fence first, at the cheapest possible point: nothing has been
		// spent on this run and nothing has fired.
		if cfg.Fence != nil {
			if err := cfg.Fence(); err != nil {
				return nil, err
			}
		}
		// NO ROUND LEFT: nothing may ask the model again. Before the budget,
		// because no run is about to be made — a window the last round
		// filled exactly is a phase that ran out of rounds, not one the
		// budget refused, and asking [Refusal] would record the refusal of
		// a run nobody was going to start.
		if d.roundsUsed() >= maxRounds {
			exhausted = lastAskedForTools(msgs)
			break
		}
		// A REFUSAL ALREADY CERTAIN ends the loop before the run it would
		// refuse is started — the first included, since the refusal may
		// have been answered to another caller on the turn's meter.
		if err := Refusal(ctx, cfg.Budget); err != nil {
			return nil, err
		}
		// A PERSON'S NOTES, as user messages, before the run that is the
		// first to read them.
		if cfg.Steer != nil {
			next := d.roundsUsed() + 1
			rec.Lock()
			for _, note := range cfg.Steer.Drain(next) {
				msgs = append(msgs, llm.Message{Role: llm.RoleUser, Content: note.Message})
				steers = append(steers, SteerMark{Round: next, ID: note.ID})
			}
			rec.Unlock()
		}
		if cfg.LastRoundNote != "" && !lastNoted && d.roundsUsed() == maxRounds-1 {
			lastNoted = true
			rec.Lock()
			msgs = append(msgs, llm.Message{Role: llm.RoleUser, Content: cfg.LastRoundNote})
			rec.Unlock()
		}
		d.reopen()

		if model == "" {
			// The CONFIGURED identity, as a placeholder until a completion
			// names the model that served — see [Result.Model].
			model = cfg.Provider.Model()
		}
		if providerKey == "" {
			providerKey = cfg.ProviderKey
		}
		onDelta := streamTo(cfg, &rec, &partial, d, publish)

		began := d.now()
		rec.Lock()
		runStarted = began.UTC()
		rec.Unlock()
		publish()
		runCtx, runSpan := tracing.Start(ctx, "agent.toolloop", "llm.run",
			attribute.String("crewlet.phase", cfg.Surface.Phase()),
			attribute.Int("crewlet.round", d.roundsUsed()+1))
		completion, err := cfg.Provider.Complete(runCtx, llm.Request{
			Messages: msgs,
			Images:   cfg.Images,
			Tools:    d,
			// A seat at work (a phase of its turn or a worker it
			// delegated to) unless the loop's prompt is its own.
			Agent:   !cfg.OwnPrompt,
			OnDelta: onDelta,
		})
		took := d.now().Sub(began)

		// The run is over, and an end it reached is taken; then EVERY CALL
		// OF THE RUN HAS SETTLED before anything is read: a call answered
		// "still running" goes on after its harness stopped, and its result is
		// part of what the next run is handed.
		d.finish()
		d.awaitSettled()
		if completion != nil {
			// A backend that reported its spend as it went has charged it
			// through the host; one that reported nothing is charged here,
			// once, for what its answer says the run cost.
			d.chargeUnreported(llm.Usage{
				Input: completion.InputTokens, Output: completion.OutputTokens,
				CacheRead: completion.CacheRead, CacheWrite: completion.CacheWrite,
			})
		}

		rec.Lock()
		if completion != nil {
			if !served && completion.Model != "" {
				model, served = completion.Model, true
			}
			if !keyServed && completion.ProviderKey != "" {
				providerKey, keyServed = completion.ProviderKey, true
			}
		}
		runStarted = time.Time{}
		folded := d.fold(completion, model)
		msgs = append(msgs, folded.messages...)
		execs = append(execs, folded.executions...)
		narration = append(narration, folded.narration...)
		rounds = append(rounds, folded.rounds...)
		used, usedDays := d.takeSpent()
		days = mergeDays(days, usedDays)
		inTokens += used.Input
		outTokens += used.Output
		cacheRead += used.CacheRead
		cacheWrite += used.CacheWrite
		inv := d.invocation(began, took, completion, err, used)
		invocations = append(invocations, inv)
		partial = nil
		st, cutErr := d.current()
		rec.Unlock()
		endRunSpan(runSpan, inv, err)
		publish()

		switch st {
		case stateFinished:
			terminated = true
		case stateParked:
			rec.Lock()
			out := state(false)
			rec.Unlock()
			out.EmptyAnswers = emptyAnswers
			out.Suspended = true
			out.PendingToolCallID, out.PendingToolName = d.pending()
			return &out, nil
		case stateCut:
			return nil, cutErr
		case stateExhausted:
			exhausted = true
		case stateLocalPark, statePausing, stateRelist:
			// The run was ended for a reason the next run answers: a
			// call's result, a person's note, a tool the harness could not
			// see. Not a decline, and no corrective.
			continue
		}
		if terminated || exhausted {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("toolloop: %s: %w", cfg.Surface.Phase(), err)
		}
		if completion != nil && completion.StopReason == llm.StopCap {
			// THE HARNESS'S OWN TURN CAP stopped its loop with the model still
			// working — a backstop set past this phase's budget, so it is
			// the budget's exhaustion by another name.
			exhausted = true
			break
		}

		// THE HARNESS ENDED ON ITS OWN: its model's last response called
		// nothing. What that response was decides what follows, exactly as
		// a round of prose did when the loop drove each round.
		if folded.called {
			// A run that called a tool clears every stall allowance —
			// a model that just asked for a tool has shown it can.
			finishingRetries, emptyRetries = 0, 0
		}
		last := folded.lastText
		answeredNothing := strings.TrimSpace(last) == ""
		owed := offered(cfg.TerminateAfter, cfg.Surface.ToolDefs())
		if answeredNothing {
			emptyAnswers++
		} else if len(owed) > 0 {
			rec.Lock()
			if n := len(narration); n > 0 {
				narration[n-1].Declined = true
			}
			rec.Unlock()
		}
		lastRound := d.roundsUsed() >= maxRounds

		var corrective string
		var allowance *int
		var bound int
		switch {
		case len(owed) > 0:
			// THE LOOP SAID HOW IT FINISHES, so a run that ended without
			// the call is not a finish however it reads — see
			// [Config.TerminateAfter].
			corrective = finishingCorrective(owed)
			allowance, bound = &finishingRetries, MaxFinishingCorrectives
		case answeredNothing:
			// A RUN THAT REACHED NOBODY IS NOT A FINISH: a model that spent
			// its output on hidden reasoning and stopped.
			corrective = emptyAnswerCorrective
			allowance, bound = &emptyRetries, maxEmptyAnswerRetries
		}
		if corrective == "" && !answeredNothing && !reviewed && cfg.Review != nil {
			// ONE REVIEW of the answer, its rounds outside the budget: an
			// answer is reviewed once its rounds are spent too.
			reviewed = true
			if note := cfg.Review(last); note != "" {
				maxRounds += ReviewRounds
				d.grantRounds(ReviewRounds)
				rec.Lock()
				msgs = append(msgs, llm.Message{Role: llm.RoleUser, Content: note})
				rec.Unlock()
				continue
			}
		}
		if corrective == "" || *allowance >= bound {
			break
		}
		if lastRound {
			// A CORRECTIVE NOTHING WILL READ IS NOT SENT — see
			// [Result.Withheld].
			if allowance == &finishingRetries {
				withheld = corrective
			}
			break
		}
		*allowance++
		rec.Lock()
		msgs = append(msgs, llm.Message{Role: llm.RoleUser, Content: corrective})
		rec.Unlock()
	}

	rec.Lock()
	defer rec.Unlock()
	out := state(false)
	out.ExhaustedRounds = !terminated && (exhausted ||
		(d.roundsUsed() >= maxRounds && lastAskedForTools(msgs)))
	out.EmptyAnswers = emptyAnswers
	out.Withheld = withheld
	out.CorrectivesSpent = finishingRetries
	return &out, nil
}

// endRunSpan closes a harness run's `llm.run` span with what the run came to.
//
// ONCE EVERY CALL OF THE RUN HAS SETTLED, not when the harness exits: a call's
// `tool.call` span is a child of the run's, and one answered "still running"
// goes on after its harness stopped. The tokens are the run's whole spend — what
// the harness reported request by request and what was charged when it ended —
// because a span that carried only the final answer's count would show a
// twenty-request run as one request's worth.
func endRunSpan(span trace.Span, inv Invocation, err error) {
	span.SetAttributes(
		attribute.String("crewlet.model", inv.Model),
		attribute.Int("crewlet.input_tokens", inv.InputTokens),
		attribute.Int("crewlet.output_tokens", inv.OutputTokens),
		attribute.Int("crewlet.cache_read_tokens", inv.CacheRead),
		attribute.Int("crewlet.cache_write_tokens", inv.CacheWrite),
		attribute.Int("crewlet.tool_calls", inv.Calls),
		attribute.String("crewlet.outcome", string(inv.Outcome)))
	tracing.Fail(span, err)
	span.End()
}

// streamTo is the OnDelta a run streams its text through, or nil where the
// caller asked for no streaming. One partial per response, numbered by the
// response it belongs to: the next one the harness's record has not shown.
func streamTo(cfg Config, rec *sync.Mutex, partial **Partial, d *dispatcher, publish func()) func(llm.Delta) {
	if !cfg.StreamPartials || cfg.OnProgress == nil {
		return nil
	}
	every := cfg.PartialInterval
	if every <= 0 {
		every = partialInterval
	}
	// ZERO, so the FIRST fragment publishes immediately.
	var last time.Time
	return func(delta llm.Delta) {
		// THE REQUEST THE TEXT BELONGS TO, where the backend named one the
		// host already knows; else the request in flight.
		round, known := d.roundOfRequest(delta.Request)
		if !known {
			round, _ = d.inFlight(d.now())
		}
		rec.Lock()
		p := *partial
		if p == nil || p.Round != round {
			p = &Partial{Round: round}
			*partial = p
		}
		if delta.Restart {
			// The attempt so far was abandoned. Kept rather than erased —
			// see [Partial] — and the replacement starts from empty so two
			// half-answers never concatenate.
			if p.Content != "" {
				p.Abandoned = append(p.Abandoned, Narration{Round: p.Round, Content: p.Content})
			}
			p.Content = ""
			rec.Unlock()
			publish()
			last = time.Now()
			return
		}
		p.Content += delta.Content
		rec.Unlock()
		// COALESCED on the clock, not on every fragment — see
		// partialInterval.
		if time.Since(last) < every {
			return
		}
		last = time.Now()
		publish()
	}
}

// Charge records tokens a model call has already spent on meter, and answers
// the day they counted in ([SpendOutcome.Day]) and a refusal as the loop reads
// one: a [*BudgetError], or the counter's own error when it could not be
// reached. Exported for a caller that spends tokens outside this loop and must
// charge them by the same rule.
func Charge(ctx context.Context, meter BudgetMeter, tokens int) (day string, err error) {
	defer origin.Stamp(&err)
	if meter == nil || tokens <= 0 {
		return "", nil
	}
	outcome, err := meter.Spend(ctx, tokens)
	if err != nil {
		// Unreachable counter is NOT a refusal. Treating it as one stops
		// every turn in the company on a store blip; treating a refusal
		// as unreachable would spend past the cap. They are different
		// answers and the caller decides.
		return outcome.Day, fmt.Errorf("toolloop: charge %d tokens: %w", tokens, err)
	}
	if outcome.OK {
		return outcome.Day, nil
	}
	return outcome.Day, budgetError(outcome)
}

// budgetError is the error a refusal answers, the meter's outcome carried
// unchanged — one constructor for a refusal the loop was just told and one a
// meter already held, so the two read alike everywhere they are reported.
func budgetError(outcome SpendOutcome) *BudgetError {
	scope := outcome.Scope
	if scope == "" {
		scope = "org"
	}
	return &BudgetError{
		Scope: scope, Used: outcome.Used, Limit: outcome.Limit,
		Period: outcome.Period, Window: outcome.Window, ResetsAt: outcome.ResetsAt,
	}
}

// lastAskedForTools reports whether the final assistant message was still
// asking for tools, which is what makes an ended loop EXHAUSTED rather than
// finished. A loop that stopped because the model stopped asking used its last
// round legitimately.
func lastAskedForTools(msgs []llm.Message) bool {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == llm.RoleAssistant {
			return len(msgs[i].ToolCalls) > 0
		}
	}
	return false
}

// offered narrows a phase's terminators to the ones on this round's surface,
// in the order the caller declared them.
func offered(terminators []string, tools []llm.ToolDef) []string {
	var out []string
	for _, name := range terminators {
		for _, t := range tools {
			if t.Name == name {
				out = append(out, name)
				break
			}
		}
	}
	return out
}

// finishingCorrective is the re-prompt for a round that ended without a call in
// a loop that finishes by one: it names the tools that finish the phase.
//
// Every clause answers a measured misreading. "Has not finished" because the
// model believed it had. "Nothing written in a reply is read or delivered"
// because the reply it just wrote was its report, typed out — and "JSON
// included" because the case that found this was a submission's ARGUMENTS
// written as a fenced JSON block, which a model reasonably takes for a
// structured answer. And the second branch, because a model that stopped
// halfway must be sent back to the WORK rather than pushed into submitting a
// report of work it has not done.
func finishingCorrective(terminators []string) string {
	names := make([]words.Said, 0, len(terminators))
	for _, name := range terminators {
		names = append(names, words.Said("`"+name+"`"))
	}
	call := string(names[0])
	if len(names) > 1 {
		call = "one of " + words.Or(names)
	}
	return "Your last reply ended without calling " + call + ", so this phase has not " +
		"finished. Nothing written in a reply is read or delivered — a report written " +
		"out as text, JSON included, is not a submission. If the work is done, call " +
		call + " now with that report as its arguments; if something is still left to " +
		"do, call the tool that does it."
}

// emptyAnswerCorrective is the re-prompt for a round that produced neither a
// tool call nor a word of prose.
//
// It names the CAUSE rather than scolding, because the model did work — the
// round bills hundreds of output tokens — and the only thing that went wrong
// is that none of it was written down where anyone could read it.
const emptyAnswerCorrective = "Your last reply was empty: you produced no visible " +
	"response and called no tool. Whatever you worked out, write it in the response " +
	"itself, or call a tool to act on it."

// assistantText renders a conversation's assistant turns as ONE displayable
// string: the SINGLE builder of the text on both the live per-round update
// and the durable phase record, so the two cannot differ.
//
// A CORRECTIVE'S ANSWER IS NOT THE PHASE'S. In a run of rounds that called no
// tool, the first that said something is the model's answer; every later one
// answers a corrective and repeats the report near-verbatim, so joined whole a
// phase that declined through both correctives hands over three copies. THE
// FIRST, NOT THE LAST, is the report as the model meant it; a round that called
// a tool ends the run, so a later stop is a new answer, kept. Every round stays
// in [Result.Narration], marked [Narration.Declined]. Read off the message
// list, not a flag, so every invocation over a conversation agrees.
func assistantText(msgs []llm.Message) string {
	var parts []string
	answered := false
	for _, m := range msgs {
		if m.Role != llm.RoleAssistant {
			continue
		}
		switch {
		case len(m.ToolCalls) > 0:
			answered = false
		case answered:
			continue
		case strings.TrimSpace(m.Content) != "":
			answered = true
		}
		if part := strings.TrimSpace(m.Content); part != "" {
			parts = append(parts, part)
		}
	}
	return strings.Join(parts, "\n\n")
}
