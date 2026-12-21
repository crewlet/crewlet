package meet

import (
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/named"
)

// Meet is one meet's record (package doc).
type Meet struct {
	ID uuid.UUID
	// Work is what the meet is about, a ref a page can open; zero for none.
	Work Ref
	// Summary is the meet's title, the caller's words, redacted: the one
	// exception to the record holding no words, because every list of meets
	// needs a title and [MaxSummaryRunes] keeps it short.
	Summary string `untrusted:"name"`
	// Conversation is the identity key a turn the meet starts continues: the
	// caller's conversation, else its item's, else `meet:<id>`.
	Conversation string
	// WorkItem and Basis are the item every turn the meet starts is charged to
	// and why ([types.BasisCalledBy]); WorkingFor is whom the caller works
	// for, and so every turn the meet starts.
	WorkItem   *types.WorkItem
	Basis      types.WorkItemBasis
	WorkingFor *types.WorkingFor

	Caller Caller
	// Depth is the call's delegation depth, charged once at the call.
	Depth int
	// Participants is every seat in the meet, the caller first.
	Participants []Participant

	// Seq numbers every message, the engine's included, so one order holds for
	// every reader; Used counts the participants' own against Budget.
	Seq    int
	Budget int
	Used   int

	// ClosedBy is the seat that closed it, empty for the engine.
	ClosedBy    string
	CloseReason CloseReason
	// OutcomePosted is where the closing seat posted the outcome.
	OutcomePosted *Ref
	Confirmations []Confirmation

	OpenedAt time.Time
	// LastAt is the instant of its latest message, what the idle close reads.
	LastAt   time.Time
	ClosedAt time.Time
}

// Ref is an object a meet names: a named kind and its id in that kind's
// grammar, so the dashboard links it as it links every sentence's refs.
type Ref struct {
	Kind named.Kind
	ID   string
}

// Caller is the turn that called a meet.
type Caller struct {
	Seat     string
	TurnID   string
	LaunchID string
}

// Participant is one seat of a meet and where it stands.
type Participant struct {
	Seat string
	// Needed is whether the caller needs the seat: a needed seat that cannot
	// join starts nothing.
	Needed bool
	State  State
	// How, LaunchID and TurnID are the run a joined seat is in; a started
	// one's are filled at its launch.
	How      How
	Reason   Reason
	LaunchID string
	TurnID   string
	// ClaimedBy is the holder that claimed a called seat's slot.
	ClaimedBy *Claim
	// Since is the seq at its latest join; Spoke the seq of its last message,
	// and Asked of the last message that asked it.
	Since int
	Spoke int
	Asked int
	// Waiting is its run's wait on the meet.
	Waiting *Waiting
	// At is the instant of its latest change.
	At time.Time
}

// Claim is a holder's claim on a seat's slot: its node and its tenure.
type Claim struct {
	Node  string
	Epoch int64
}

// Waiting is a run's wait on a meet: its job, and when its wait call ends; a
// zero Until is a run parked on the meet.
type Waiting struct {
	Job   string
	Until time.Time
}

// Confirmation is one participant's word on a closed meet's outcome. Its
// reason is words, so it is on the `meet_confirmed` row alone.
type Confirmation struct {
	Seat    string
	Verdict Verdict
	At      time.Time
}

// Call is what a call asks for: who calls, the title, what the meet is about,
// the conversation its turns continue and the call's depth. It is also what a
// holder decides a seat's room from.
type Call struct {
	Caller       Caller
	Summary      string `untrusted:"name"`
	Work         Ref
	Conversation string
	Depth        int
}

// Open reports whether the meet still carries messages.
func (m Meet) Open() bool { return m.ClosedAt.IsZero() }

// Participant is seat's entry, and whether the meet has one.
func (m Meet) Participant(seat string) (Participant, bool) {
	i := m.indexOf(seat)
	if i < 0 {
		return Participant{}, false
	}
	return m.Participants[i], true
}

// indexOf is seat's index among the participants, -1 for none.
func (m Meet) indexOf(seat string) int {
	return slices.IndexFunc(m.Participants, func(p Participant) bool { return p.Seat == seat })
}

// The numbers; the package doc has the whole argument for each.
const (
	// MessageBudget is how many messages the participants may send: an
	// exchange that needs more is a discussion for the work, where people
	// see it.
	MessageBudget = 16
	// MaxColleagues is how many seats a call names beside the caller: eight
	// seats in all, a seat's most runs around it (sandbox.MaxRunsAround), and
	// each speaking once spends half the budget.
	MaxColleagues = 7
	// MaxSummaryRunes is the most a title holds: a line in a list.
	MaxSummaryRunes = 200
	// IdleClose is how long a meet goes without a message before the engine
	// closes it: twice the longest silence of a message still on its way, a
	// delivery a dead node held unacknowledged (the ack wait,
	// jetstream.DefaultAckWait, 30 min, then the next holder's lease and
	// dispatch). Closing early drops a message on its way; closing late only
	// delays the close.
	IdleClose = time.Hour
	// Retention is how long a closed meet's record is kept: a week, long
	// enough for an operator to reconstruct a meet after a weekend.
	Retention = 7 * 24 * time.Hour
)

// State is where a seat stands in a meet.
type State string

// The states a participant moves through.
const (
	// StateCalled: called and not yet in it; a holder may have claimed its
	// slot.
	StateCalled State = "called"
	// StateJoined: in it, in the run it names.
	StateJoined State = "joined"
	// StateDeclined: it could not be in it, and why.
	StateDeclined State = "declined"
	// StateLeft: it was in it, or called, and is no longer, and why.
	StateLeft State = "left"
)

// Valid reports a state this build knows.
func (s State) Valid() bool {
	return slices.Contains([]State{StateCalled, StateJoined, StateDeclined, StateLeft}, s)
}

// in reports a state whose seat still takes part: called or joined.
func (s State) in() bool { return s == StateCalled || s == StateJoined }

// How is how a joined seat is in a meet.
type How string

// The ways a seat joins.
const (
	// HowRun: a run of the seat already on the work joined in that run.
	HowRun How = "run"
	// HowStarted: the call started a turn of the seat for the meet.
	HowStarted How = "started"
)

// Valid reports a way of joining this build knows.
func (h How) Valid() bool { return h == HowRun || h == HowStarted }

// Reason is why a seat could not be in a meet, or why it left one: a code,
// never words, so the record holds none and every reader words it alike.
type Reason string

// Why a seat could not be in a meet.
const (
	ReasonPaused        Reason = "paused"
	ReasonCompanyHeld   Reason = "company_held"
	ReasonNoTurnEngine  Reason = "no_turn_engine"
	ReasonOutOfBudget   Reason = "out_of_budget"
	ReasonModelsAtLimit Reason = "models_at_limit"
	ReasonAtCapacity    Reason = "at_capacity"
	// ReasonBusyOnWork: its run on this work cannot take a message now:
	// parked on a person, or a harness that reads no notes.
	ReasonBusyOnWork Reason = "busy_on_work"
	// ReasonDepth: the call is at the delegation depth cap.
	ReasonDepth Reason = "depth"
	// ReasonNotReachable: the chart does not let the caller reach it, or it
	// is a person's seat or the caller's own.
	ReasonNotReachable Reason = "not_reachable"
	// ReasonUnavailable: what decides it could not be read (its pause, the
	// store), so it is not in it rather than in it unchecked.
	ReasonUnavailable Reason = "unavailable"
	// ReasonNoNode: no node holds the seat.
	ReasonNoNode Reason = "no_node"
	// ReasonConversationHeld: a person holds the conversation its turn would
	// continue, so none starts in it (not unavailable: the hold was read).
	ReasonConversationHeld Reason = "conversation_held"
)

// Why a seat left a meet.
const (
	// ReasonEnded: its run ended.
	ReasonEnded Reason = "ended"
	// ReasonLost: its run was lost.
	ReasonLost Reason = "lost"
	// ReasonStopped: somebody stopped its run.
	ReasonStopped Reason = "stopped"
	// ReasonLeft: it left of its own accord.
	ReasonLeft Reason = "left"
)

// Reasons is every reason this build knows, the set a reader that words one
// is held to.
var Reasons = []Reason{ReasonPaused, ReasonCompanyHeld, ReasonNoTurnEngine, ReasonOutOfBudget,
	ReasonModelsAtLimit, ReasonAtCapacity, ReasonBusyOnWork, ReasonDepth, ReasonNotReachable,
	ReasonUnavailable, ReasonNoNode, ReasonConversationHeld, ReasonEnded, ReasonLost, ReasonStopped, ReasonLeft}

// Valid reports a reason this build knows.
func (r Reason) Valid() bool { return slices.Contains(Reasons, r) }

// CloseReason is why a meet closed.
type CloseReason string

// The ways a meet closes.
const (
	// CloseOutcome: a participant closed it, to post the outcome.
	CloseOutcome CloseReason = "outcome"
	// CloseBudget: its messages reached the budget.
	CloseBudget CloseReason = "budget"
	// CloseIdle: nothing was said in it for [IdleClose].
	CloseIdle CloseReason = "idle"
	// CloseEveryoneLeft: the seats it was for all left it.
	CloseEveryoneLeft CloseReason = "everyone_left"
)

// Valid reports a close reason this build knows.
func (c CloseReason) Valid() bool {
	return slices.Contains([]CloseReason{CloseOutcome, CloseBudget, CloseIdle, CloseEveryoneLeft}, c)
}

// Verdict is a participant's word on a closed meet's outcome.
type Verdict string

// A participant confirms the outcome, or objects to it.
const (
	VerdictConfirm Verdict = "confirm"
	VerdictObject  Verdict = "object"
)

// Valid reports a verdict this build knows.
func (v Verdict) Valid() bool { return v == VerdictConfirm || v == VerdictObject }

// The refusals, each [errors.Is]-comparable; a tool words them for its agent.
var (
	// ErrNoMeet: no meet has the id, or it was deleted after its retention.
	// Check the id the call answered.
	ErrNoMeet = errors.New("meet: no such meet; check the id the call answered")
	// ErrClosed: the meet is closed and carries no more messages. Call a new
	// meet, or write where the work lives.
	ErrClosed = errors.New("meet: the meet is closed; call a new one or write where the work lives")
	// ErrNotParticipant: the seat is not in the meet. Only a seat the call
	// named takes part.
	ErrNotParticipant = errors.New("meet: the seat is not in this meet; only a seat the call named takes part")
	// ErrBudgetSpent: the participants have sent every message the meet
	// allows. Close it and post the outcome where the work lives.
	ErrBudgetSpent = errors.New("meet: the meet's messages are spent; close it and post the outcome where " +
		"the work lives")
	// ErrAlreadyConfirmed: the seat has already given its word on the outcome.
	ErrAlreadyConfirmed = errors.New("meet: the seat has already answered the outcome")
	// ErrNotClosed: the meet is still open, so it has no outcome to answer
	// yet. Close it first.
	ErrNotClosed = errors.New("meet: the meet is still open; its outcome is answered once it is closed")
	// ErrNoChange: the transition would change nothing (a seat leaving a meet
	// it already left). Nothing is written and nothing is published.
	ErrNoChange = errors.New("meet: nothing to change")
)
