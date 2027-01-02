package livestate

// The wire shapes. Every json tag here is part of the frozen dashboard
// protocol: the client ships
// unchanged and is the compatibility reference, so a renamed field is a broken
// dashboard, not a refactor.

import (
	"encoding/json"
	"slices"

	"github.com/crewlet/crewlet/internal/decision"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/named"
)

// Envelope is one serialized event as the dashboard sees it.
//
// Payload stays untyped on purpose. This projection is fed engine events AND
// webhook events through one path — that is what keeps them on the same code
// path rather than in two state machines — and a webhook payload has no Go type
// to decode into. The fields actually read are few and are pulled through the
// accessors below, so the untyped map never spreads past this package.
type Envelope struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	Timestamp string `json:"timestamp"`
	Source    string `json:"source"`
	Actor     string `json:"actor"`
	Summary   string `json:"summary"`
	// Refs is what Summary names ([events.Event.References]), absent where
	// it names nothing; the same derivation the store's row keeps.
	Refs         []named.Ref    `json:"refs,omitempty"`
	Category     string         `json:"category"`
	TraceID      string         `json:"trace_id"`
	SpanID       string         `json:"span_id"`
	ParentSpanID string         `json:"parent_span_id"`
	Topic        string         `json:"topic"`
	Payload      map[string]any `json:"payload,omitempty"`

	// AgentID is the agent seat the event is about, when it is about one —
	// by the id every node derives for it, read by the ONE rule that fills
	// the store's promoted `agent_id` column (store.ExtractTags), so the row
	// a feed lists carries it whether it arrived live or from the store
	// (store.EventRecord.AgentID), and a screen narrowing its live rows to
	// one seat narrows them exactly as the store narrows the rows it pages
	// in. Filtered on the actor instead, which is the seat's NAME, a feed
	// listed a namesake's events as this seat's. Empty for an event about no
	// seat.
	AgentID string `json:"agent_id,omitempty"`

	// Emails is what the event's turn held of its agent's emails
	// ([events.Event.Emails]): whoever may not read those is shown the
	// event without its words ([Envelope.WithoutEmailWords]).
	Emails executorkeep.EmailHeld `json:"emails,omitempty"`

	// MeetID is the meet the event belongs to: the store's promoted `meet_id`,
	// read by the same rule as AgentID and for its reason, so a meet's page
	// reads its record again on each of its live rows and the event log
	// narrows its live rows to one meet (`meet=`). Empty on every other event.
	MeetID string `json:"meet_id,omitempty"`

	// Failed says whether the work this event reports failed.
	//
	// It carries the SAME derivation FeedRow gets, from the same function,
	// because the two halves of one list must agree. They did not: the
	// snapshot's rows carried it and the live `event` push did not, so a
	// failed turn arriving while a reader watched rendered identically to a
	// successful one — and then grew its failure mark on the next reload,
	// when the same row came back through the store. Set by Apply, not by a
	// producer, so it cannot be forgotten at a call site.
	Failed bool `json:"failed"`
}

// FeedRow is one payload-free row of the activity feed.
//
// The shape is named once because the row is built in two places — live from
// the stream and hydrated from the store — and two hand-maintained copies of a
// shape is how a field ends up present on a running dashboard and missing after
// a reload.
type FeedRow struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	Timestamp string `json:"timestamp"`
	Source    string `json:"source"`
	Actor     string `json:"actor"`
	Summary   string `json:"summary"`
	// Refs is [Envelope.Refs], carried onto the payload-free row.
	Refs         []named.Ref `json:"refs,omitempty"`
	Category     string      `json:"category"`
	TraceID      string      `json:"trace_id"`
	SpanID       string      `json:"span_id"`
	ParentSpanID string      `json:"parent_span_id"`
	Topic        string      `json:"topic"`
	Failed       bool        `json:"failed"`
	// AgentID is [Envelope.AgentID], carried onto the payload-free row.
	AgentID string `json:"agent_id,omitempty"`
	// Emails is [Envelope.Emails], and what a reader without the right to them
	// is shown is [FeedRow.WithoutEmailWords].
	Emails executorkeep.EmailHeld `json:"emails,omitempty"`
	// MeetID is the meet the event belongs to: see [Envelope.MeetID].
	MeetID string `json:"meet_id,omitempty"`
}

// WithoutEmailWords is the event for a reader who may not read the emails its turn held: what happened, when
// and at what cost, and none of its words ([types.WithoutEmailWords]).
func (e Envelope) WithoutEmailWords() Envelope {
	e.Summary, e.Refs, e.Actor = events.Title(e.Type), nil, e.Source
	e.Payload = types.FieldsWithoutEmailWords(e.Payload)
	return e
}

// WithoutEmailWords is [Envelope.WithoutEmailWords] of the row that a feed lists of the event.
func (r FeedRow) WithoutEmailWords() FeedRow {
	r.Summary, r.Refs, r.Actor = events.Title(r.Type), nil, r.Source
	return r
}

// WebhookTopic is the topic a webhook delivery's envelope and feed row name.
//
// Not a subject anything is published on: the receiver writes a delivery's row
// itself and ingests its envelope directly, because the engine never publishes
// it on crewlet.events.*. The label tells a reader which surface a delivery came
// through, and ONE spelling is what keeps the live row the receiver pushes and
// the row a restarted process seeds from the store the same.
func WebhookTopic(source string) string { return "crewlet.webhooks." + source }

// ErrorInfo is why a seat stopped.
//
// One shape for every stop (a failed phase, a failed task, an exhausted
// budget, a dead provider, a guard breach) so one panel explains all of them
// rather than each kind of failure needing the reader to know where to look.
//
// A FAILURE IS TOLD BY ITS KIND, and its own text only to a reader of the
// company's configuration ([Reach.Config]). The text is what the engine,
// a vendor or a tool wrote, and it names the company's entries ("llm chain
// exhausted after 1 provider (default)"); every other reader is sent the
// kind, which the dashboard words for a person (contract/failures.ts), and
// finds the rest on the turn's own record.
type ErrorInfo struct {
	Kind string `json:"kind"`
	// Detail is the failure in its own words, which [MaskCall],
	// [Overlay.For] and [MaskRow] leave out for a reader without
	// [Reach.Config].
	Detail string `json:"detail,omitempty"`
	// Emails is what the turn that failed held of its agent's emails: what a
	// harness wrote as it died can quote them, so without [Reach.Emails] its
	// first line ([types.ReasonLine]) is all that is left of Detail.
	Emails  executorkeep.EmailHeld `json:"emails,omitempty"`
	Phase   string                 `json:"phase"`
	TurnID  string                 `json:"turn_id"`
	At      string                 `json:"at"`
	EventID string                 `json:"event_id"`
}

// LiveCall is the in-flight LLM call: the latest progress round, or the
// placeholder a phase start seeds.
//
// It is held here because agent_turn_progress is STREAM-ONLY — the event-store
// writer drops it — so the durable record of a turn only appears once its phase
// completes. A dashboard that rebuilt from the store on every reconnect would
// lose any call mid-flight the moment someone hit refresh. Holding it here and
// shipping it in the snapshot is what makes the live row survive that.
type LiveCall struct {
	// TurnID names ONE RUN of a turn, so (TurnID, Phase, Iteration) — the
	// key this whole projection is built on — is unique per execution. It
	// was the WORK KEY once, which a redelivery reproduces: a retry's
	// rounds then folded into the previous attempt's frozen failed call
	// and the live row never moved. See ADR-0017.
	TurnID string `json:"turn_id"`

	// WorkKey is the unit of work that run was dispatched for, carried so
	// a reader can find the attempt this one is repeating.
	WorkKey string `json:"work_key,omitempty"`

	Phase     string `json:"phase"`
	Iteration int    `json:"iteration"`
	Model     string `json:"model"`

	// Trigger is the event that woke this turn, carried so a refresh
	// mid-call still shows the live row's source.
	Trigger map[string]any `json:"trigger"`

	Prompt         string `json:"prompt"`
	PromptMessages []any  `json:"prompt_messages"`
	Response       string `json:"response"`

	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
	TotalTokens  int `json:"total_tokens"`

	ToolExecutions []any `json:"tool_executions"`
	// CallsElided is how many of the phase's calls ToolExecutions does not
	// list, and ElidedCalls those calls by tool, as the phase's record says
	// them (types.AgentPhaseCompleted): a record holds its calls to its share
	// of one message, and a failed phase's call is frozen with the record's
	// list, so it says what that list left out. Versioned with
	// ToolExecutions, which they describe.
	//
	// ON THE WIRE WHEN ZERO, as ToolExecutions is when empty: a tab takes a
	// version's fields only from a push that carries every one of them, so
	// a count left out would read as a push that missed the list's change.
	CallsElided int   `json:"calls_elided"`
	ElidedCalls []any `json:"elided_calls"`
	// RoundNarration is what the model said in each round, so the live view
	// can put a round's thinking beside the calls it asked for instead of
	// re-splitting the joined Response and getting it wrong.
	RoundNarration []any `json:"round_narration"`
	// PartialRound is the round being written right now, absent when no
	// round is open. Never merged into RoundNarration: a reader has to be
	// able to tell arriving text from committed text.
	PartialRound map[string]any `json:"partial_round,omitempty"`

	RoundNum int `json:"round_num"`

	// RoundsUsed is the round the phase is on, ONE-BASED: the rounds that
	// have come back, and the one in flight from the frame the loop
	// publishes as its provider call is made (see RoundStartedAt) — the same
	// name and the same quantity the finished phase record carries, so a
	// reader draws a running phase and a settled one from one field. It
	// was `rounds` here while the record's `rounds` became the per-round
	// list, and one key meaning a count on the live row and a list on the
	// durable one is how a reader ends up reading the wrong one.
	RoundsUsed int `json:"rounds_used"`

	// Rounds is the per-round timing the loop recorded — when each provider
	// call was made, how long it took, its tokens and how many tools it
	// asked for — as the progress frame carries it ([types.PhaseRound]).
	// Empty on the opening frame, before the phase's first provider call —
	// and for the whole of an executor, whose rounds run inside its coding
	// harness's run.
	Rounds []any `json:"rounds"`
	// RoundsElided is how many of the phase's rounds Rounds, and the lists
	// beside it, do not carry: past the most rounds a record lists, a frame
	// and a record keep the first half and the newest half. Versioned with
	// Rounds, and on the wire when zero, as CallsElided is with its list.
	RoundsElided int `json:"rounds_elided"`

	// Invocations is the phase's harness runs that have ENDED — when each was
	// launched and how long it lived, who served it, how it ended, the
	// rounds it made (`first_round`, `last_round`) and what it spent — as
	// the progress frame carries them ([types.PhaseInvocation]). The run in
	// flight is not on it until it ends: its rounds are the ones past every
	// entry's last. Empty until the first run ends.
	Invocations []any `json:"invocations"`

	// MaxRounds is the round cap this phase runs under. Zero on a frame that
	// did not state it.
	MaxRounds int `json:"max_rounds,omitempty"`

	// RoundStartedAt is when the latest round began its provider call, so
	// "how long has the model been thinking" is measured from the round
	// rather than from the call's start. Later than every entry in Rounds
	// while that call is out; equal to the last entry's start while the
	// round's tools run. Empty before the first round opens.
	RoundStartedAt string `json:"round_started_at,omitempty"`

	// RunStartedAt is when the harness run in flight was launched: the run whose
	// rounds are past every entry in Invocations. Empty between runs, and on
	// a frozen call.
	RunStartedAt string `json:"run_started_at,omitempty"`

	// RunningCalls is every tool call the phase is running RIGHT NOW, in the
	// order they arrived — `{id, round, name, arguments, started_at}`, each
	// listed by the frame published before the call is handed to its tool
	// and gone from the frame after it returns ([types.RunningCall]). A
	// LIST because a harness may run a response's calls at once. Absent
	// between calls. Never merged into ToolExecutions, which lists calls
	// that ANSWERED: a reader has to be able to tell a call in flight from
	// one that returned nothing — and `id` is what the answered row's
	// `call_id` carries, so a reader can tell which one did.
	RunningCalls []any `json:"running_calls,omitempty"`
	// RunningElided is how many more calls were in flight than RunningCalls
	// lists, which a frame holds to its share; carried as the frame states
	// it, as RunningCalls is.
	RunningElided int `json:"running_calls_elided,omitempty"`

	// Steers is every person's note the phase has read so far —
	// `{round, note_id}`, the round whose provider call first saw it — as
	// the progress frame carries it ([types.PhaseSteer]). What the note
	// said and who sent it are on the turn's `agent_turn_steered` rows.
	Steers []any `json:"steers,omitempty"`

	// CacheReadTokens and CacheWriteTokens are the share of InputTokens the
	// provider's prompt cache served and stored so far — a breakdown of
	// the input, never an addition to it.
	CacheReadTokens  int `json:"cache_read_tokens"`
	CacheWriteTokens int `json:"cache_write_tokens"`

	// Emails is what the call's turn holds of its agent's emails, as its newest
	// frame says it: the call's body is then shown by the right to those too
	// ([Reach.Emails]).
	Emails executorkeep.EmailHeld `json:"emails,omitempty"`

	// WorkItem is the item the turn is charged to, when it is on one — the
	// same `{backend, id, key, project}` the turn's start named.
	WorkItem *types.WorkItem `json:"work_item,omitempty"`

	// Node is the node that published the call's frames: the node running
	// the seat right now, which a fleet's dashboard has no other way to
	// name.
	Node string `json:"node,omitempty"`

	InProgress bool `json:"in_progress"`

	// Failed and Error appear only on a frozen call. A phase that dies
	// mid-call is exactly when an operator most wants to see the call, so
	// it is stamped and kept rather than cleared.
	Failed bool       `json:"failed,omitempty"`
	Error  *ErrorInfo `json:"error,omitempty"`

	UpdatedAt string `json:"updated_at"`
	// StartedAt is when this call began, and it NEVER moves. UpdatedAt
	// advances on every published round — several times a second while a
	// round streams — so "how long has this been running" measured against
	// it is always about zero. They are different questions and need
	// different fields.
	StartedAt string `json:"started_at"`

	// Versions numbers the copy of each heavy field — the prompt, the
	// response, the narration, the tool calls, the rounds' timing, the harness
	// runs — this call holds, so an `agents` push can leave out what a tab
	// already has and a tab can tell when it missed a change (see
	// detail.go). ALWAYS PRESENT, on every surface that carries a call.
	Versions CallVersions `json:"versions"`
}

// BudgetMeter is a seat's or the org's live token meters: one entry per CAPPED
// calendar window, as the engine's `budget_meters` frame states it.
//
// The fleet's SHARED counters as the gate enforces them: every node's spend in
// the window on the company's clock, against the ceiling in force — the
// company's from its own block, a seat's from the seat's — with the gate's own
// refusal stamp and the engine's judgement of the window ([types.BudgetState]). It is never to be compared with a spend rollup
// beside it on the same screen, which covers a window of time a reader chose
// rather than the calendar window a ceiling is written for.
type BudgetMeter struct {
	Windows []WindowMeter `json:"windows"`
}

// MarshalJSON states `windows` as a LIST in every state, `[]` when nothing is
// capped or nothing has been reported yet.
//
// ON THE TYPE, not at the sites that build one: a report whose org scope caps
// nothing arrives with the list absent or null, and the client reads the list
// as the wire types promise — a `null` here once threw reading `.length` on
// the Spend screen. The meter BEFORE any report is a different fact and is not
// this type at all: [LiveState.Budget] is nil then. A value receiver, so a
// pointer and a value marshal alike.
func (m BudgetMeter) MarshalJSON() ([]byte, error) {
	type wire BudgetMeter
	if m.Windows == nil {
		m.Windows = []WindowMeter{}
	}
	return json.Marshal(wire(m))
}

// WindowMeter is one capped window of a live meter, held exactly as the frame
// carried it — an alias rather than a copy of the wire struct, because a
// projection that re-declared the fields is how `refused_at` was dropped on its
// way from the frame to the push.
type WindowMeter = types.BudgetWindow

// Overlay is the live half of an agent row, merged onto its static config row
// by the seat's agent id.
//
// THERE IS NO `runtime_id`. It named "the running instance" and carried
// whatever the last event put under `agent_id` — the seat's derived id from a
// turn, its handle from a spawn — so one field read two things on one seat;
// and the one it usually read is the id the row is keyed by, which the roster
// row already carries.
type Overlay struct {
	// Activity is what the seat is doing, in the one vocabulary every
	// surface reads — see activity.go. ALWAYS PRESENT: every seat has one.
	Activity Activity `json:"activity"`

	// StoppedReason is why a stopped seat cannot take work, and null on a
	// seat that is not stopped. ALWAYS PRESENT for the reason Turns is: a
	// merged overlay with the key omitted would leave a seat that started
	// again wearing the reason it had stopped for.
	StoppedReason *StoppedReason `json:"stopped_reason"`

	// Ending is a run of the seat's that is over and not closed yet, null for none:
	// what the seat still works on, or can't get past ([StoppedEnding]). ALWAYS
	// PRESENT for the reason Turns is.
	Ending *SeatEnding `json:"ending"`

	// CurrentPhase and CurrentIteration are the phase a turn of the seat
	// last started, cleared when THAT turn ends: another turn's end leaves
	// them. A screen reads a turn's own phase off its call in LiveCalls.
	CurrentPhase     *string `json:"current_phase"`
	CurrentIteration int     `json:"current_iteration"`

	// LiveCalls are the seat's calls in flight, ONE PER TURN — a turn runs
	// one phase at a time, and a seat up to its sandbox.max_concurrent_runs
	// turns at once — oldest first, each paired with its turn by turn id. A
	// call its phase's failure froze stays after its turn ends, so a call
	// may name a turn Turns no longer holds. ALWAYS a list, `[]` for none.
	LiveCalls []*LiveCall `json:"live_calls"`

	// LiveCallSeq orders the live_calls slot ACROSS calls and across a
	// clear: this projection's own monotonic sequence ([CallVersions])
	// read at the instant any of the seat's calls last changed — set,
	// folded, frozen or cleared. Every surface that carries the calls
	// carries it, an empty list included, so a tab can drop a `live_call`
	// answer that a clearing or newer-call push overtook on the wire
	// (the answer runs on its own goroutine and can be delivered after a
	// push that was generated later), and take from one the pushes of the
	// same calls overtook only the heavy fields it holds at a newer
	// version. A tab resets it from each snapshot. Comparable only within
	// one node's projection, the one a tab's socket reads ([CallVersions]).
	LiveCallSeq int `json:"live_call_seq"`

	// LastError is nil once the seat does real work again. It says WHY a
	// seat stopped, rather than leaving a call on screen that never
	// answers.
	LastError *ErrorInfo `json:"last_error"`

	// Budget is nil when there is no meter, which covers two situations
	// that look the same from here: the seat has no per-agent budget, or
	// no report has arrived yet. Either way a bar drawn without one
	// would be a claim nobody measured.
	Budget *BudgetMeter `json:"budget"`

	// Turns are the turns the seat is on — running, or parked on a detached
	// executor — oldest first by start, and `[]` when it is on none: up to
	// its sandbox.max_concurrent_runs at once, two by default.
	// ALWAYS PRESENT: the overlay is merged into a client's row rather than
	// replacing it, so an omitted key reads as "unchanged" and would leave a
	// finished turn on the client's row.
	Turns []LiveTurn `json:"turns"`

	// LastTurn is the newest turn the seat ENDED, and null while it has
	// ended none this projection knows of. Seeded at boot from the fleet's
	// turn list, so "idle · last turn 24m ago" survives a restart.
	LastTurn *LastTurn `json:"last_turn"`

	// Paused is who paused the seat, when and why, and null while nobody
	// has. ALWAYS PRESENT for the reason Turns is: a merged overlay with the
	// key omitted would leave a resumed seat wearing its old pause. Seeded
	// at boot from the coordination record, so a pause taken before this
	// process started is still on the seat.
	Paused *Paused `json:"paused"`

	// ProviderLimit is the seat's models at their usage limit, nil when they
	// are not: one steady condition for as long as the limit lasts, which
	// says whether the seat waits for it or runs on a fallback. ALWAYS
	// present, as null when there is none, so a merged overlay never leaves
	// a seat wearing a limit that lifted. See provider.go.
	ProviderLimit *ProviderLimit `json:"provider_limit"`

	// Waiting is what waits in the seat's inbox that no turn is running on
	// yet, per mailbox, as the node holding the seat reports it; nil when no
	// holder has reported it. ALWAYS present, as null when there is none,
	// so a merged row never keeps a count nobody refreshes. See waiting.go.
	Waiting *Waiting `json:"waiting"`
}

// Stage is where in a turn a seat is.
//
// A NAMED STRING WITH Valid, the engine's enum idiom, so a stage a newer build
// sends is a value a reader can refuse by name rather than a panic.
type Stage string

const (
	// StageContext — the turn has started and is assembling what it
	// knows (the prefetch) before its first phase.
	StageContext Stage = "context"
	// StagePhase — a phase is running: a model is being called or a tool
	// is running on its behalf.
	StagePhase Stage = "phase"
	// StageParked — the turn launched a detached executor and SUSPENDED:
	// nothing runs on the seat's behalf until the run is collected, and
	// the same turn resumes then — possibly on another node, possibly
	// after a restart. Not idle, and not an end: the turn has not
	// finished, and its work is still in flight in a box.
	StageParked Stage = "parked"
)

// Stages is the closed set.
var Stages = []Stage{StageContext, StagePhase, StageParked}

// Valid reports whether s is a stage this build knows.
func (s Stage) Valid() bool { return slices.Contains(Stages, s) }

// LiveTurn is one turn a seat is on.
type LiveTurn struct {
	// TurnID is the RUN (ADR-0017), the id every phase and progress frame
	// of it carries.
	TurnID string `json:"turn_id"`

	// WorkItem and WorkItemBasis are the item the turn is charged to and
	// the rule that charged it, as the turn's start named them (ADR-0022).
	// Absent on a turn on nothing — including one whose only claim to an
	// item is a sole write, which is named only at the end.
	WorkItem      *types.WorkItem     `json:"work_item,omitempty"`
	WorkItemBasis types.WorkItemBasis `json:"work_item_basis,omitempty"`

	// StartedAt is when the turn began, and it NEVER moves: a resumed
	// segment is the same turn, so the parked turn's start is kept.
	StartedAt string `json:"started_at"`

	Stage Stage `json:"stage"`

	// Node is the node running the turn: the publisher of its newest
	// frame, since a parked turn can resume on another.
	Node string `json:"node,omitempty"`

	// failed is whether any event of this turn so far was a failure — the
	// rule a stored turn row applies ([types.Failed] per event), so the
	// outcome the live projection records when the turn ends is the one a
	// seeded row states for the same turn. Internal, never on the wire.
	failed bool
}

// TurnOutcome is how a turn that ended went.
type TurnOutcome string

const (
	// OutcomeCompleted — the turn ended and none of its events was a
	// failure.
	OutcomeCompleted TurnOutcome = "completed"
	// OutcomeFailed — the turn ended and at least one of its events was a
	// failure: a failed phase, an unavailable provider, a breached guard,
	// a lost executor. The same rule the turn list's `failed` applies, so a turn seeded from the
	// store and one watched live say the same.
	OutcomeFailed TurnOutcome = "failed"
	// OutcomeStopped — a PERSON ended the turn: a pause with `stop_running`
	// reached it at a round, or ended the executor it was parked on. Not a
	// failure, whatever else went wrong in it — the turn list's `stopped`.
	OutcomeStopped TurnOutcome = "stopped"
)

// TurnOutcomes is the closed set.
var TurnOutcomes = []TurnOutcome{OutcomeCompleted, OutcomeFailed, OutcomeStopped}

// Valid reports whether o is an outcome this build knows.
func (o TurnOutcome) Valid() bool { return slices.Contains(TurnOutcomes, o) }

// LastTurn is the newest turn a seat ended.
type LastTurn struct {
	TurnID string `json:"turn_id"`

	// EndedAt is the turn's newest event: its completion, or the
	// turn_completed record that publishes after it — the same instant the
	// turn list's `ended_at` reads, so a seeded value and a live one agree.
	EndedAt string `json:"ended_at"`

	Outcome TurnOutcome `json:"outcome"`
}

// ExecutorEntry is one in-flight detached executor.
//
// AgentID is what pairs a run with its seat's row. Role and AgentHandle are
// what the seat was called when the run started, for a reader with no roster
// row to name it from — never a key, since a name is shared and a handle moves.
type ExecutorEntry struct {
	TurnID      string `json:"turn_id"`
	Role        string `json:"role"`
	AgentHandle string `json:"agent_handle"`
	AgentID     string `json:"agent_id"`
	Harness     string `json:"harness"`
	// ProviderKey and Model are the executor-chain member the run was
	// launched on and the model it runs under — see
	// [types.ExecutorLaunched.ProviderKey]. Empty on a run whose
	// announcement and record named none. The key is the company's
	// configuration and reaches an admin alone ([ExecutorEntry.For]); the
	// model is everybody's.
	ProviderKey string `json:"provider_key,omitempty"`
	Model       string `json:"model,omitempty"`
	SandboxID   string `json:"sandbox_id"`
	Task        string `json:"task"`

	// Status is the run record's own word for where the run is — see
	// [ExecutorStatus].
	Status ExecutorStatus `json:"status"`

	StartedAt string `json:"started_at"`

	// Question and Audience appear once a run pauses on a clarification,
	// with the choice it offers where it has one (ADR-0068), or the several
	// questions it asks at once, which Question then names. Its Markdown
	// context is ALWAYS on the wire, empty where it gave none, as every
	// reader of a run's ask sends it, so a client never reads its absence
	// as a different kind of question. The question and all of those are
	// the run's body, withheld together ([ExecutorEntry.For]).
	Question        string              `json:"question,omitempty"`
	QuestionContext string              `json:"question_context"`
	Decision        *decision.Decision  `json:"decision,omitempty"`
	Questions       []decision.Question `json:"questions,omitempty"`
	Audience        string              `json:"audience,omitempty"`

	// QuestionWaits is whether the run's question waits on a person
	// ([sandbox.PendingRun.QuestionWaits]): parked on it, or held with it put
	// while the run still works (ADR-0213), which Status alone does not say.
	// A status, not the body: never withheld.
	QuestionWaits bool `json:"question_waits"`

	// AudienceHandles are the seats the question is put to, and
	// AudienceAdministrators whether every administrator is asked beside them
	// ([sandbox.Audience]): who is shown the question whatever their reach to
	// the seat that asked it ([ExecutorEntry.For]). NEVER ON THE WIRE: it names
	// people, and what a reader is told is only whether they were shown the
	// question. As its announcement said it, until the next reconcile works it
	// out from the chart again.
	AudienceHandles        []string `json:"-"`
	AudienceAdministrators bool     `json:"-"`

	// Emails is what the run holds of its agent's emails, which its body is
	// then shown by the right to as well ([Reach.Emails]).
	Emails executorkeep.EmailHeld `json:"emails,omitempty"`

	// BodyWithheld is whether this entry reached its reader without what
	// the run was asked, and the question it parked on, because neither is
	// theirs to read — see [ExecutorEntry.For].
	BodyWithheld bool `json:"body_withheld,omitempty"`

	// WorkItem is the item the launching turn is charged to, absent when
	// it is on nothing — so a panel can say what a box is working on
	// without joining back to a turn that may have parked days ago.
	WorkItem *types.WorkItem `json:"work_item,omitempty"`

	// Owner is the node driving the run: the one that launched it, or the
	// one that took it over when its owner left. Empty until something
	// names it.
	Owner string `json:"owner,omitempty"`

	// PausedAt is when the run's box began being held paused while the run
	// waits on a person — the reaper's own reading of the record
	// ([sandbox.PendingRun.HeldSince]) — and empty while the box is live.
	PausedAt string `json:"paused_at,omitempty"`

	// LaunchID is the job the run is on. AskedIn is the job that asked the question
	// waiting on a person, which an answer names ([sandbox.PendingRun.QuestionJob]):
	// LaunchID, or an earlier one a meet carried the run on from; empty where none
	// waits. HeldCall is the tool call that question is about, where the run asked for a
	// person's approval of one (ADR-0077), answered through `POST /mcp-approvals/{id}`
	// alone and withheld with the question ([ExecutorEntry.For]). All from the
	// announcements, then the record.
	LaunchID string    `json:"launch_id,omitempty"`
	AskedIn  string    `json:"asked_in,omitempty"`
	HeldCall *HeldCall `json:"held_call,omitempty"`
}

// HeldCall is the call a parked run holds for a person's approval, in the
// executors board's own shape (`held_call`), so a client reads one type: what
// it is answered by, the server and tool it calls, the definition it was held
// on, and when ("" where the record does not say). Never its arguments.
type HeldCall struct {
	ID     string `json:"id"`
	Server string `json:"server"`
	Tool   string `json:"tool"`
	Raw    string `json:"raw"`
	Digest string `json:"digest"`
	HeldAt string `json:"held_at"`
}

// ExecutorStatus is where a detached run is, in the RUN RECORD'S OWN WORDS.
//
// It used to be two words of this projection's own, `running` and
// `awaiting_input`, and the second is not one the run record can write — so
// the dashboard, which asks "is a person needed?" in the record's vocabulary,
// never once saw a live run that was waiting on somebody: the state this panel
// most needs to surface reached no screen through it. One vocabulary, held
// against sandbox's own constants by internal/observe, which sees both.
type ExecutorStatus string

const (
	// ExecutorLaunching — the job has started and the turn that started it
	// is still unwinding.
	ExecutorLaunching ExecutorStatus = "launching"
	// ExecutorRunning — the harness is working in its box.
	ExecutorRunning ExecutorStatus = "running"
	// ExecutorAwaiting — the agent asked a person and stopped; its box is
	// held paused until the answer arrives.
	ExecutorAwaiting ExecutorStatus = "awaiting_clarification"
	// ExecutorReseed — the box was reclaimed past its pause TTL while the
	// run waited. The question survives and an answer relaunches it.
	ExecutorReseed ExecutorStatus = "reseed"
	// ExecutorAnswered — a person's reply is recorded as the answer to the
	// question, and the resume it drives is owed: the engine is working on
	// it, and nobody is being waited on any more.
	ExecutorAnswered ExecutorStatus = "answered"
	// ExecutorFinishing — the run's turn is over and its harness still runs
	// its own passes after it in the box (ADR-2865): no slot held, its box
	// kept until they end.
	ExecutorFinishing ExecutorStatus = "finishing"
)

// ExecutorStatuses is the closed set a live entry can carry. The record's
// `resumed` is deliberately not in it: the run itself is over and the turn
// that launched it has taken its result back, so it is not a run in flight.
var ExecutorStatuses = []ExecutorStatus{
	ExecutorLaunching, ExecutorRunning, ExecutorAwaiting, ExecutorReseed, ExecutorAnswered, ExecutorFinishing,
}

// Valid reports whether s is a status a live entry can carry.
func (s ExecutorStatus) Valid() bool { return slices.Contains(ExecutorStatuses, s) }

// ExecutorRecord is one run as the DURABLE record states it, for
// [LiveState.ReconcileExecutors]: the entry it becomes, plus the fact the
// reconcile needs to tell a run that has ended since from one that has not.
type ExecutorRecord struct {
	Entry ExecutorEntry

	// LaunchID is the job the record describes. Every ending names the job
	// it ended, so a record still describing that job after its ending
	// landed is a record that has not caught up.
	LaunchID string

	// Ending is what the record says of an ending decided on the run, or of one its node
	// fails at, nil while the run is in flight (ending.go).
	Ending *RunEnding
}

// OrgBudget is the org-wide half of the live meter, plus the identity and
// sequence of the node incarnation whose report is held and the company clock
// its windows were cut on.
type OrgBudget struct {
	MeterID  string      `json:"meter_id"`
	Seq      int         `json:"seq"`
	Timezone string      `json:"timezone"`
	Org      BudgetMeter `json:"org"`
}

// Change is what one applied event moved.
//
// The stream service turns this into the push envelopes a dashboard consumes:
// the changed agents' overlays, the sandbox set, the spend rollup. Anything not
// named here did not move and is not re-sent — which is the whole point, since
// a dashboard should mirror this projection rather than re-implement it.
type Change struct {
	// Agents are the agent ids of the seats that moved.
	Agents    map[string]struct{}
	Executors bool
	Tokens    bool
	Events    bool
	Budget    bool
	// Recorded is a data node's word that it wrote a row a screen asks for
	// again (event_recorded): pushed to the feed's readers as it came, and
	// kept nowhere, the row it names being the record.
	Recorded bool
}

// Moved reports whether anything changed at all.
func (c Change) Moved() bool {
	return len(c.Agents) > 0 || c.Executors || c.Tokens || c.Events || c.Budget || c.Recorded
}

func (c *Change) agentMoved(agentID string) {
	if c.Agents == nil {
		c.Agents = map[string]struct{}{}
	}
	c.Agents[agentID] = struct{}{}
}

// --- payload accessors ------------------------------------------------- //
//
// Small, total, and in one place. A projection that reached into the map
// inline would grow a different coercion at every call site, and the payloads
// it reads come off a wire where a number may arrive as a float, a string or
// not at all.

// str returns the first non-empty string among keys.
//
// FIRST NON-EMPTY, not first present: several payloads name the same thing two
// ways (role / agent_role) and the fallback only helps if
// an empty value falls through to it.
func str(payload map[string]any, keys ...string) string {
	for _, key := range keys {
		if v, ok := payload[key].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

// num reads an integer field.
//
// TWO cases, and only two. float64 is what a JSON round trip produces — every
// payload that crossed a broker arrives that way, since JSON has one number
// type — and int is what an in-process caller building the map directly gives.
// Nothing on this path decodes with UseNumber, so json.Number is not a shape
// these payloads can arrive in and a case for it would be a branch no envelope
// can reach.
func num(payload map[string]any, key string) int {
	switch v := payload[key].(type) {
	case int:
		return v
	case float64:
		return int(v)
	}
	return 0
}

// fraction reads a fractional value, for the one payload field that is money.
//
// SEPARATE FROM num rather than a widening of it: num TRUNCATES, which is
// correct for a token count and silently wrong for a price — every phase that
// cost less than a dollar would report zero, which is most of them.
func fraction(payload map[string]any, key string) float64 {
	switch v := payload[key].(type) {
	case float64:
		return v
	case int:
		return float64(v)
	}
	return 0
}

func flag(payload map[string]any, key string) bool {
	b, _ := payload[key].(bool)
	return b
}

func mapping(payload map[string]any, key string) map[string]any {
	m, _ := payload[key].(map[string]any)
	return m
}

func list(payload map[string]any, key string) []any {
	l, _ := payload[key].([]any)
	return l
}
