// Package turnctx carries what a turn IS, as an explicit argument.
//
// A turn has five values that want to travel ambiently — the work key, the
// config pin, the LLM seat, the phase recorder and the log fields — and each
// makes the same case for itself: "the consumer is a leaf and the intermediate
// frames have no business knowing". That case is sound for a leaf value and
// wrong for everything else, and in Go it is worse than wrong: a goroutine
// SHARES whatever it captured, for as long as it runs, including after the
// turn that created it has finished. There is no copy-on-spawn to bound it, so
// what would elsewhere merely obscure a dependency is a live data race.
//
// So a turn's inputs are an argument: [Turn], which the package name already
// qualifies.
//
// # Two identities, never one
//
// A turn carries BOTH a [Turn.RunID] and a [Turn.WorkKey], and collapsing them
// is the mistake ADR-0017 exists to stop being made again. They were one value
// once — the field was called ID and documented as the work key — and the
// consequence was that a redelivered trigger re-ran under the identity the
// failed attempt already occupied: its phases, its live row and its sandbox
// run all landed on top of the previous attempt's, so the retry was invisible
// while it ran and indistinguishable from the failure afterwards.
//
// # What is still allowed to be ambient, and the bar it clears
//
// Two values, each read by a genuine leaf called from code with no turn
// concept at all, each IMMUTABLE, and each failing SAFE when absent — nothing
// branches on their presence to decide correctness:
//
//   - the log fields, which decorate a line or do not.
//   - the seat handle a model call belongs to (llm.WithSeat). Absent resolves
//     to a named "shared" rather than an empty string, because the value
//     becomes a home directory and auxiliary work — summarisation, the
//     relevance filter — legitimately arrives unbound.
//
// The work key used to be a third, on the reasoning that store writers read it
// from frames below the dispatch. They do not: the writes it guards run in the
// reflection pass, a queue consumer on whichever node wins the delivery, and
// they read the key off the event payload. The ambient channel had no
// production reader at all and is gone; the key travels here, on [Turn].
//
// The config pin is deliberately NOT one of them: a turn reading config through
// an ambient channel is how a mid-turn reload gets observed halfway, which is
// the failure immutable epochs exist to remove. Neither is the phase recorder,
// whose whole job is to attribute spend to the phase that incurred it — an
// ambient one attributes it to whichever phase last wrote the context.
//
// # What a turn's carried state may be
//
// [Lookups], [Holds], [CallLog] and [Seen] are shared by every Turn derived
// from one and start empty or seeded on a resumed segment. None authorizes
// anything: the node answering each later read judges the asker again. Seen
// is never written to a row, a log or a trace, so a server's output still
// reaches no record (ADR-0107). A seat's principal comes from [SeatPrincipal]
// alone, so what a seat is offered and what its calls are decided as cannot
// differ.
package turnctx

import (
	"fmt"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/auxspend"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/provenance"
)

// Turn is everything a turn's own code needs, and nothing else.
//
// IMMUTABLE after construction: derive a new one, since a tool that could
// rewrite its seat would make every authorization decision a suggestion. What
// it POINTS AT that changes: [Turn.Written], [Turn.Calls], [Turn.AuxSpend],
// [Turn.Holds] and [Turn.Told] only grow and authorize nothing; [Turn.Lookups] authorizes
// nothing either (each read is judged again where answered); [Turn.Budget] only
// learns that a window is full, so a tool holding it can make a call refuse
// sooner, never later.
//
// A goroutine capturing a Turn past the turn is a bug no linter sees, so a Turn
// is PASSED, never stored in a field that outlives a turn; copy what you need.
type Turn struct {
	// RunID names THIS EXECUTION of the turn, and nothing else. Minted
	// fresh every time the engine runs a turn, so two runs of one trigger
	// — which redelivery makes ordinary — are two different values.
	//
	// It is what every event's `turn_id` carries, what a detached sandbox
	// run and an MCP bridge session are keyed on, and what a reader means
	// when they say "open this turn". See ADR-0017.
	RunID string

	// WorkKey identifies the UNIT OF WORK this turn did — the set of
	// trigger events it was dispatched for, stable across a re-run and
	// across nodes. See [internal/workkey].
	//
	// It is what a write must be idempotent against: only a key surviving a
	// re-run collapses its repeated comment or tracker operation. EMPTY means
	// "no ledgerable trigger" (a sub-agent), with no cross-run duplicate. A
	// scheduled fire is ledgerable (internal/agent/inbox's ledgered set), so its
	// key derives from the fire, and a merged run's from every fire it stands for.
	WorkKey string

	// WorkSince is when that unit of work BEGAN: the earliest instant at
	// which any trigger event the key is derived from was created. Zero
	// exactly when WorkKey is empty.
	//
	// It travels with the key because it is half of the same identity. An
	// idempotent write derived from the key carries this instant as its
	// mint time, and the state log answers `unknown` rather than deciding
	// again an operation minted before its node's operation ledger may
	// have lost rows to the ledger's sweep — so a re-run must reproduce
	// the instant exactly, as it reproduces the key, and neither may move
	// with the run. It is derived from the
	// SAME events the key is, for that reason (inbox.WorkSinceFor).
	WorkSince time.Time

	// RebasedTo is the instant every operation id this turn derives carries IN
	// PLACE OF the start of its seed identity (WorkSince, or the run's start
	// without a work key); zero when the ids carry that start, i.e. work began
	// within the state log's mint horizon.
	//
	// Set when work began longer ago than the operation ledger remembers: an
	// operation minted before a swept ledger row is answered `unknown` and never
	// published, so every write would be lost. The engine decides it per attempt
	// against its own clock and records it in the coordination store under the
	// ids' seed, so re-runs and resumes inherit it while recent enough
	// (statelog.MintAt). A SEPARATE FIELD, not a new WorkSince: a turn without a
	// work key mints at the run's start, and a resumed one is as old.
	RebasedTo time.Time

	// Seat is who is acting. THE authorization fact: a tool that speaks
	// for a seat — asking a colleague, marking an onboarding step, writing
	// a diary entry — reads it from here and never from its arguments,
	// which the model controls.
	Seat *org.Role

	// Org is the company this turn is running in, pinned. Read from the
	// epoch the turn started under, so a colleague lookup mid-turn cannot
	// resolve against a roster that changed underneath it.
	Org *org.Organization

	// Withheld reports whether a human seat's contact identities are
	// withheld — its holder suspended, retired or removed, by the identity
	// directory's reading the party registry was built from. Pinned with
	// the org and for the org's reason: it is what a roster and a colleague
	// lookup leave out, and a turn that could see a person's accounts on
	// one tool call and not the next would be addressing a moving target.
	//
	// ONE READING FOR THE WHOLE ENGINE: an inbound message from a withheld
	// holder already resolves to an outside party, and an agent that could
	// still find their Slack id in its roster would go on DMing somebody the
	// company has off-boarded. Nil withholds nothing, which is a surface
	// built outside a turn.
	Withheld func(handle string) bool

	// Depth is the delegation depth this turn inherited, and Chain is who
	// it came through. Both travel on the work this turn starts — an A2A
	// ask, a detached executor — so the turn that work wakes inherits
	// them and is refused at the cap before it runs, rather than the loop
	// being discovered at runtime. A delegate worker is not a turn and
	// inherits neither: it is a leaf that contacts nobody, which is what
	// bounds that construct (see internal/agent/subagent).
	Depth int
	Chain []string

	// WorkItem is the one work item this turn is charged to, as the engine
	// resolved it at dispatch — and nil for a turn nothing at dispatch
	// named an item for, which is the ordinary case for a chat wake.
	// WorkItemBasis is the rule that named it, empty with it.
	//
	// ONE ITEM, never several, and never changed by the turn. A turn that
	// touches three tasks is charged to the one it was woken for; one woken
	// for nothing may still be charged at completion, by what [Written]
	// recorded, but that is a conclusion drawn after the turn and not
	// something a tool reads mid-turn.
	WorkItem      *types.WorkItem
	WorkItemBasis types.WorkItemBasis

	// Answered are the comments answering a question of the seat's whose
	// deliveries woke the turn, by id: what a call the turn holds for approval
	// may say it carries out. Empty for a turn no answer woke.
	Answered []string

	// Written records the work items this turn's own writes committed to,
	// shared by every tool call and every delegate worker of the turn — see
	// [Written] for why it is the one mutable thing a Turn points at.
	Written *Written

	// Told is where on the access log the turn was told through, settled by
	// its first note or its first launch; nil reads as unknown ([Told]).
	Told *Told

	// ConversationKey is the conversation this turn is serving — the Slack
	// thread, the issue, the page — or empty for a trigger that has none.
	//
	// It travels because work this turn STARTS can outlive it and still owe
	// that conversation an answer: a detached executor is collected in
	// another process, days later, and what it reports has to land where
	// the task came from. The resume cannot recover this by looking at the
	// trigger, which may be long gone, so the launch writes it onto the
	// run's own row and the resumed turn reads it back.
	//
	// THE DURABLE IDENTITY, which for a direct message is the whole DM
	// channel rather than whichever thread the trigger arrived in.
	ConversationKey string

	// PartitionKey is the inbox partition the trigger arrived in, which is
	// the identity above or a finer cut of it.
	//
	// It travels for the same reason and no other: a detached run's row
	// states the batch it was launched from beside the conversation it is
	// answered on, and the launch is the only frame that can put either on
	// the row. Carried as a second field rather than collapsed into one,
	// because the two differ for exactly the surface a clarification is
	// most often asked on — a direct message — and one value answering
	// both questions is the defect this pair was split out of: filed under
	// the batch, a DM's coding work landed in a ledger row the next turn
	// never read, and matched on it the person's answer reached nobody.
	PartitionKey string

	// Transport is the chat backend the trigger arrived on (`slack`) — the
	// [notify.TransportField] stamp — and empty for a turn no chat message
	// woke. It travels beside the conversation so a task this turn files can
	// say which surface it came from: the conversation identity names a
	// thread, and only this names the product a person would recognise it by.
	Transport string

	// Task is the ask this turn is working on, as its executor is briefed
	// with it (somebody else's words in it fenced under [Turn.Boundary]),
	// and Reply says who is waiting for it — [turn.Reply]'s wire value,
	// carried as a plain string so this package does not import the turn
	// engine it is carried through.
	//
	// Both travel for the same reason the two conversation values do: work
	// this turn STARTS can outlive it. A detached executor is collected in
	// another process, days later, with no trigger left to re-read — so the
	// launch writes both onto the run's row, and without them the resumed
	// turn would come back with no brief and free to end in silence on a
	// request somebody is still waiting for.
	Task  string
	Reply string

	// Title is what a person reads this turn's work by: what the turn was
	// asked, in its trigger's own words, redacted and with no fence (the
	// turn's record of it, [types.TurnCompleted.Ask]), or where the trigger
	// stated no ask, the line a feed shows the trigger by
	// ([types.Trigger.Summary]). No model reads it. The executor the turn
	// launches is listed under it (the run's description and its label), on
	// the dashboard and in its announcement alike, where [Turn.Task], the
	// model's brief, would show a person the fence lines and the escapes
	// that are written for a model alone. A resumed segment carries the line
	// its run is already listed under.
	Title string

	// Requester is the handle of the seat whose message, notice or ask woke
	// this turn, and empty when no seat did — a schedule, a sender the org
	// does not know. Carried for the reason Task and Reply are: an executor
	// this turn detaches can stop to ask "the requester" a question days
	// later, on another node, and the launch is the only frame that can put
	// who that is on the run's row. A handle is immutable (ADR-0013), so the
	// row names the same seat for as long as the seat exists.
	Requester string

	// RequesterLogin is the credential acting as no seat — a Tier A token, a
	// service account — whose write woke this turn, by its login, and
	// RequesterApps the apps every one of its writes in the trigger carried,
	// as the node that took them resolved them. Empty wherever Requester is
	// set, and for a turn no credential woke.
	//
	// NOT Requester: that is a seat a question is put to, and a credential is
	// nobody to ask. What it is for is the turn's ceiling (ADR-0109): every
	// call is decided for the credential too, with these apps narrowed again
	// by what the node running the call resolves the login to — so a token
	// narrowed or removed after it wrote narrows the turn at its next call,
	// and one a node's Tier A gives wider grants never widens it.
	RequesterLogin string
	RequesterApps  []iam.Grant

	// WorkingFor is who the turn works for when a colleague's ask, the
	// answer to this seat's own ask, or a colleague's write on Worklet,
	// Doclet, Chatlet or Gitlet handed it on ([types.WorkingFor]): the
	// requester ceiling is theirs whoever asked, answered or wrote, read
	// before Requester. Nil for a turn no hand-on woke, and for one handed on
	// by a colleague working for itself. Carried on the run's row with
	// Requester.
	WorkingFor *types.WorkingFor

	// Senders are the parties who triggered this turn, in the order they
	// spoke — the same people the turn-start memory filter was told about,
	// carried so a tool that re-runs that filter mid-turn (refresh_memory)
	// can tell it too: the filter's one hard rule is per subject — a
	// preference about somebody not party to the task does not apply — and
	// a filter that does not know who is asking cannot enforce it. Empty
	// for a turn no identifiable sender woke. A resumed turn re-reads no
	// trigger, so it reads them off the interactions its turn PARKED with
	// (execstate.State.Interactions).
	Senders []types.CanonicalIdentity

	// Phase is the phase session this value was bound for, and empty on
	// the Turn the engine built for the whole turn. Set only through
	// [Turn.InPhase], by the frame that builds a phase's tool surface, so
	// a tool reporting what it did can say WHICH phase did it — a read in
	// the executor and one in a delegate worker are different acts — without
	// the phase travelling ambiently, which is exactly what this package
	// refuses (an ambient phase attributes a call to whichever phase last
	// wrote the context).
	Phase types.Phase

	// Deadline is the instant the turn's wall-clock cap ends — a scheduled
	// fire's cap from the moment the turn began — and zero when it has none.
	// Fixed once, when the turn begins, and carried across every park
	// (execstate.State.Deadline), so each segment, and each run the turn
	// launches, is held to the same instant: a launch stamps it on the run's
	// row, and the poll ends a run that passes it (turn.Settings.Deadline).
	Deadline fleettime.Deadline

	// Calls is what this run has called so far, which a derived operation
	// id reads its repeat count from — see [CallLog].
	//
	// One of the parts of a turn that change, and only by growing: the
	// tool surface appends each call it made, and nothing can rewrite or
	// drop an entry, so no authorization decision reads it and nothing a
	// model says reaches it but the calls it actually made.
	Calls *CallLog

	// Lookups is what this turn has looked up by name once — a code tool's
	// repository — so a later call reuses it rather than paying the lookup's
	// barrier again; see [Lookups]. Shared by every Turn derived from this
	// one, like Calls. Nil keeps nothing, so every call looks up afresh —
	// a turn built outside the engine.
	Lookups *Lookups

	// Seen is what this turn's tool calls answered, which a tool that cites
	// an earlier call reads the cited answer from; see [Seen]. Shared by
	// every Turn derived from this one, like Calls. Only grows, and nothing
	// a model says reaches it but the answers its calls were given. Nil has
	// seen nothing, so every citation is refused.
	Seen *Seen

	// Holds is what this turn has named that an expiry could take from under
	// it — the scratch repositories its code tools reached — and where its
	// hold on each is kept: in this process, and on the run row once the turn
	// has one; see [Holds]. Shared by every Turn derived from this one, like
	// Calls, so a delegated worker's hold is its parent's. Only grows, and
	// authorizes nothing. The engine builds every seat's turn with one; nil
	// holds nothing, and a code tool asked to reach a scratch repository for
	// such a turn refuses rather than reach it unheld.
	Holds *Holds

	// AuxSpend is what this turn SEGMENT's auxiliary calls have cost so far
	// — its turn-start context, every rewrite its ledgers, its judge's
	// evidence and its tools asked for, a worker's answer condensed for it —
	// which the segment's charge to its work item adds at the end
	// (ADR-0022). Every call reaches it through [Turn.Aux], the attribution
	// the auxiliary seam files the call under.
	//
	// A part of a turn that changes, and like the other two only by
	// growing: the seam adds what a call cost after it returned, and nothing
	// reads it to decide anything but the charge. Nil outside a turn, which
	// tallies nothing.
	AuxSpend *auxspend.Tally

	// Budget is the meter this turn segment's rounds are charged through,
	// which every in-turn auxiliary call is charged through too and asks
	// before it is made ([auxspend.Budget]): a window an auxiliary call
	// fills is then one the segment's next round is held on rather than
	// sent, billed and refused, and a call made once a window is full is
	// not made at all. Every call reaches it through [Turn.Aux].
	//
	// The last part of a turn that changes, and only toward refusing: it
	// learns of full windows and forgets one only when the window turns
	// over. Nil outside a turn, and wherever there is no counter to charge
	// — the seat's spend is then charged, or not, as before.
	Budget auxspend.Budget

	// Boundary is the token every fence this turn writes carries: around
	// the chat thread its prompt was handed and around every page body,
	// comment and file its tools read that somebody else wrote (see
	// [provenance.Fence]). Minted once per turn segment from crypto/rand,
	// beside the run's other identities, and read through
	// [Turn.FenceBoundary].
	//
	// ONE TOKEN FOR THE SEGMENT rather than one per read, so a model pairing
	// an opening line with its closer meets one token, not a dozen. A resumed
	// segment mints its own: fences already in the parked conversation keep
	// theirs, and their content had every token removed either way.
	Boundary provenance.Boundary
}

// FenceBoundary is the token this turn's fences carry: [Turn.Boundary], or a
// fresh one for each call where there is none.
//
// FRESH RATHER THAN EMPTY, because a fence written with an empty token is one
// any guess closes. Nil is a tool surface built outside a turn (an operator's
// assistant calling a read over the stateless operator surface, where each
// call is its own reading), and there a token per call is exactly as strong.
func (t *Turn) FenceBoundary() provenance.Boundary {
	if t == nil || !t.Boundary.Valid() {
		return provenance.NewBoundary()
	}
	return t.Boundary
}

// Aux is the attribution an auxiliary call made for this turn states: the
// TURN stage — part of the turn's cost and charged to its work item — this
// run, its unit of work, the segment's tally and its budget meter, with the
// call's own purpose added by the caller ([auxspend.Use.For]).
//
// AN ARGUMENT, never the context, for this package's own reason: a rewrite
// started by a goroutine that outlives the turn would otherwise be charged to
// whichever turn last wrote the context. Nil — a tool surface built outside a
// turn — is the turn stage with no run, which files the call on the seat's day
// alone.
func (t *Turn) Aux() auxspend.Use {
	if t == nil {
		return auxspend.Use{Stage: types.AuxStageTurn}
	}
	return auxspend.Use{Stage: types.AuxStageTurn, TurnID: t.RunID, WorkKey: t.WorkKey,
		Tally: t.AuxSpend, Budget: t.Budget}
}

// InPhase derives the Turn a phase session's tools see: this one, naming the
// phase.
//
// A COPY rather than a write, because a Turn is immutable and the executor, the
// reviewer and every delegate worker of one turn hold it at once. Everything
// the copy points at is shared with the original — [Turn.Written] above all,
// which is one set for the whole turn however many phases write into it, and
// [Turn.Calls], which is one log for the run. Nil in, nil out, for a surface
// built outside a turn.
func (t *Turn) InPhase(phase types.Phase) *Turn {
	if t == nil {
		return nil
	}
	bound := *t
	bound.Phase = phase
	return &bound
}

// WithAuxSpend derives the Turn for calls a DIFFERENT segment pays for: this
// one, its auxiliary calls tallied on spend rather than on [Turn.AuxSpend].
//
// One caller: an executor hands its tool surface to its harness over the
// bridge, and the harness keeps calling after the launching segment ended and
// charged its spend, so tallied there those calls would add to a number nothing
// reads again. A copy, for [Turn.InPhase]'s reason; nil in, nil out.
//
// [Turn.Budget] is KEPT: the counters are the seat's and company's whichever
// segment pays, and the harness's workers already charge the launching
// segment's meter.
func (t *Turn) WithAuxSpend(spend *auxspend.Tally) *Turn {
	if t == nil {
		return nil
	}
	bound := *t
	bound.AuxSpend = spend
	return &bound
}

// CallLog is this run's call log, or nil outside a turn — see [Turn.Calls].
func (t *Turn) CallLog() *CallLog {
	if t == nil {
		return nil
	}
	return t.Calls
}

// Holding is this turn's holds, or nil outside a turn — see [Turn.Holds]. A
// nil set holds nothing and refuses a Take.
func (t *Turn) Holding() *Holds {
	if t == nil {
		return nil
	}
	return t.Holds
}

// LookedUp is this turn's lookups, or nil outside a turn — see
// [Turn.Lookups]. A nil set answers every Load as a miss.
func (t *Turn) LookedUp() *Lookups {
	if t == nil {
		return nil
	}
	return t.Lookups
}

// Answers is what this turn's calls answered, or nil outside a turn; see
// [Turn.Seen]. A nil record has seen no call.
func (t *Turn) Answers() *Seen {
	if t == nil {
		return nil
	}
	return t.Seen
}

// WithCalls is this turn with calls as its log — a delegated worker's view of
// the run, on a fork of the run's own log ([CallLog.Fork]).
//
// A DERIVED TURN, never this one changed: a worker's calls must not reach the
// parent's log until its wave is done.
func (t *Turn) WithCalls(calls *CallLog) *Turn {
	if t == nil {
		return nil
	}
	derived := *t
	derived.Calls = calls
	return &derived
}

// Handle is the acting seat's handle, or "" when there is no seat.
//
// The nil check is not defensive noise: a tool surface built outside a turn —
// a validate command, a test driving a runner directly — legitimately has no
// seat, and a tool that speaks for one must refuse rather than panic.
func (t *Turn) Handle() string {
	if t == nil || t.Seat == nil {
		return ""
	}
	return t.Seat.Handle()
}

// Role is the acting seat's role name, or "".
func (t *Turn) Role() string {
	if t == nil || t.Seat == nil {
		return ""
	}
	return t.Seat.Name
}

// WithholdsContacts reports whether a human seat's contact identities are
// withheld on this turn — see [Turn.Withheld]. Nil-safe, and a method value
// rather than the field so a caller passing it on never hands a nil func to
// somebody who will call it.
func (t *Turn) WithholdsContacts(handle string) bool {
	return t != nil && t.Withheld != nil && t.Withheld(handle)
}

// AgentID is the acting seat's derived agent id, or "".
//
// Derived, not carried: it is a pure function of the org's name and the seat's
// handle, and a carried copy could disagree with the seat beside it. Empty for a
// human seat, which has no agent id (see [org.Organization.AgentIDFor]), and
// outside a turn. The sub-agent fan-out publishes events addressed by agent id
// too, and needs it from here so a `provider_fallback` inside a delegate call
// does not go out with the promoted column empty.
func (t *Turn) AgentID() string {
	if t == nil || t.Seat == nil || t.Org == nil {
		return ""
	}
	id, ok := t.Org.AgentIDFor(t.Seat)
	if !ok {
		return ""
	}
	return id.String()
}

// ErrNoSeat is what a seat-scoped tool returns when it was called outside a
// turn. Its own error rather than a string, so a caller can tell "this tool is
// unusable here" from "this tool ran and failed".
var ErrNoSeat = fmt.Errorf("turnctx: no acting seat")

// RequireSeat reports the acting seat, or ErrNoSeat.
func (t *Turn) RequireSeat() (*org.Role, error) {
	if t == nil || t.Seat == nil {
		return nil, ErrNoSeat
	}
	return t.Seat, nil
}

// MaxWritten is how many distinct work items [Written] lists before it stops
// listing them and records only that there were more.
//
// 128 IS A BULK OPERATION'S THRESHOLD: a run that wrote a different item on
// each of a hundred harness turns is still listed in full, with room left for
// what the onboarding pass wrote before it, and a turn past 128 is a relabel
// or a sweep whose list nobody reads item by item. The bound is what keeps
// such a fan-out from growing one turn's record, and the parked run's row that
// carries it, without limit — which matters the more because a run takes as
// many turns as its harness judges it needs unless its company sets a cap.
// The answer the set exists for survives the cap untouched: "exactly one" is
// a question about the first two.
const MaxWritten = 128

// Written is the set of work items a turn's writes committed to, in the order
// each was first written. Shared, not copied (see [Turn]): it authorizes
// nothing and only grows. Concurrent tool calls and delegate workers write to
// it, and "did this turn write to exactly one item" asks about all, hence the
// lock.
//
// THE REF IS THE IDENTITY ([types.WorkItem.Ref]): the same item written under
// two keys, before and after a project rename, is one item.
//
// The zero value is an empty set. A NIL *Written records and reports nothing,
// which a surface built outside a turn legitimately has.
type Written struct {
	mu    sync.Mutex
	refs  map[string]struct{}
	items []types.WorkItem
	many  bool

	// changes are the kinds of change the writes committed ([Written.Commit]).
	changes []types.CommittedChange

	// records are the records the writes created or wrote ([Written.Wrote]).
	records []types.WrittenRecord
}

// WrittenFrom rebuilds a set a suspended turn carried across its park: the
// items it listed, in their order, and whether it had already written more.
//
// A RESUMED TURN IS THE SAME TURN, so its set continues rather than starting
// empty — see execstate.State.Written for what an empty start cost.
func WrittenFrom(items []types.WorkItem, many bool, changes ...types.CommittedChange) *Written {
	w := &Written{}
	for _, item := range items {
		w.Add(item)
	}
	for _, c := range changes {
		w.Commit(c)
	}
	if many {
		w.mu.Lock()
		w.many = true
		w.mu.Unlock()
	}
	return w
}

// Add records one committed write to item. An item with no id names nothing
// and is not recorded; one already recorded is not recorded again; one past
// [MaxWritten] marks the set as having more than it lists.
func (w *Written) Add(item types.WorkItem) {
	if w == nil || item.ID == "" {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	// A RECORD OF ITS OWN, past [MaxWritten] too: the run's router asks whether
	// a wake is about this item, not how many items the turn wrote.
	w.records, _ = types.FoldWritten(w.records, types.ItemWritten(item))
	ref := item.Ref()
	if _, seen := w.refs[ref]; seen {
		return
	}
	if len(w.items) >= MaxWritten {
		w.many = true
		return
	}
	if w.refs == nil {
		w.refs = map[string]struct{}{}
	}
	w.refs[ref] = struct{}{}
	w.items = append(w.items, item)
}

// Items reports the items recorded, in first-write order, and whether the turn
// wrote to more than [MaxWritten] of them — in which case the list is its first
// MaxWritten and not the whole.
func (w *Written) Items() (items []types.WorkItem, many bool) {
	if w == nil {
		return nil, false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]types.WorkItem(nil), w.items...), w.many
}

// Sole reports the one item the turn wrote to, and false when it wrote to
// none or to more than one. A set past its cap wrote to many by definition.
func (w *Written) Sole() (types.WorkItem, bool) {
	if w == nil {
		return types.WorkItem{}, false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.many || len(w.items) != 1 {
		return types.WorkItem{}, false
	}
	return w.items[0], true
}
