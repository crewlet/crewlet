package meet

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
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
	// Participants is every seat in the meet, the caller first, then each
	// called seat and each called run of the caller's seat. NO TRANSITION MOVES
	// ONE: the stored record names a participant by its place ([coord.MeetWord]).
	Participants []Participant

	// Seq numbers every message, the engine's and people's included, so one order
	// holds for every reader; Used counts the participants' own against Budget.
	Seq    int
	Budget int
	Used   int
	// People is who spoke in it from outside it, whoever spoke last at the end, and
	// Steered how many messages people sent it ([Meet.Steer]).
	People  []Person
	Steered int

	// ClosedBy is the key of the participant that closed it without the rest
	// ([Meet.CloseNow]), empty for the engine.
	ClosedBy    string
	CloseReason CloseReason
	// Outcome is the outcome standing in it, nil while nobody has put one.
	Outcome *Outcome
	// OutcomePosted is where the outcome was posted, nil while no post the
	// engine carried cites the meet ([Meet.PostOutcome]).
	OutcomePosted *Ref
	// Unsent is every word of the engine's still owed to somebody, oldest first.
	Unsent []Word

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

// Participant is one seat of a meet, or one run of the caller's seat, and
// where it stands. [Participant.Key] names it.
type Participant struct {
	Seat string
	// Run is the turn id of a run participant: a run of the caller's seat the
	// call named, which joins in that run and is never started. Empty for a
	// seat participant. A run's turn id is the run's for every launch, as
	// `list_runs` shows it.
	Run string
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
	// Session is the turn of the seat whose session it is met in, where that is on other
	// work than the caller's or in another conversation: a turn started for it goes on
	// there and is charged to that work's item. Empty for the meet's own conversation.
	Session string
	// ClaimedBy is the holder that claimed a called seat's slot.
	ClaimedBy *Claim
	// Since is the seq at its latest join, which its start tells it
	// ([types.MeetMessage.Since]); Spoke the seq of its last message, and Asked
	// of the last message that asked it: whether it is done, for the outcome's,
	// and whether the outcome stands, for anything said to the outcome's writer.
	Since int
	Spoke int
	Asked int
	// Done is the seq the meet had reached as it last said it was done, 0 once it
	// says what is missing ([Meet.IsDone]).
	Done int
	// Unread is the seq of the last message said to it, which only a joined one is,
	// until its run is known to have been handed all that was: as it joins, and as it
	// waits or ends the meet having read it ([Meet.Wait], [Meet.HoldUnread]). UNTIL
	// THEN THE RUN MAY HAVE BEEN HANDED IT, which its row says and not the record.
	Unread int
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

// Participant is the entry key names ([Participant.Key]), and whether the
// meet has one.
func (m Meet) Participant(key string) (Participant, bool) {
	i := m.indexOf(key)
	if i < 0 {
		return Participant{}, false
	}
	return m.Participants[i], true
}

// indexOf is key's index among the participants, -1 for none.
func (m Meet) indexOf(key string) int {
	return slices.IndexFunc(m.Participants, func(p Participant) bool { return p.Key() == key })
}

// Key names p in its meet: its seat's handle for a seat participant, and
// `<seat>/<turn id>` for a run participant. A handle never holds "/"
// ([iam.ValidSeatHandle]), so no run's key is a seat's. Every transition, a
// message's addressees and its writer name a participant by its key.
func (p Participant) Key() string {
	if p.Run == "" {
		return p.Seat
	}
	return p.Seat + "/" + p.Run
}

// ParseKey is the seat and run a participant's key names, run empty for a
// seat's: refused where the seat half is no handle or a run half is empty.
func ParseKey(key string) (seat, run string, err error) {
	seat, run, isRun := strings.Cut(key, "/")
	switch {
	case !iam.ValidSeatHandle(seat):
		return "", "", fmt.Errorf("meet: %q names no participant: its seat is no seat handle", key)
	case isRun && run == "":
		return "", "", fmt.Errorf("meet: %q names no participant: its run is empty", key)
	}
	return seat, run, nil
}

// The numbers; the package doc has the whole argument for each.
const (
	// MessageBudget is how many messages the participants may send: an
	// exchange that needs more is a discussion for the work, where people
	// see it.
	MessageBudget = 16
	// MaxColleagues is how many participants a call names beside the
	// caller, its seats and its own runs together: eight in all, a seat's
	// most runs around it (sandbox.MaxRunsAround), and each speaking once
	// spends half the budget.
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
	// MaxSteers is how many messages people may send one meet: as many as notes one
	// turn takes (internal/agent/steer's MaxTurnNotes), for its reason. More is a
	// conversation, which belongs on the work.
	MaxSteers = 10
	// AnswerWait is how long a wait in a meet may rest on a person's answer alone, from
	// the message that asked them: the length of one wait call
	// (internal/agent/builtin's waitCallBound), so an agent waits for somebody who may
	// be gone once.
	AnswerWait = 4 * time.Minute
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

// States is every state this build knows, in the order a seat moves through
// them; the dashboard's list is held to it (`TestTheDashboardKnowsEveryMeetCode`).
var States = []State{StateCalled, StateJoined, StateDeclined, StateLeft}

// Valid reports a state this build knows.
func (s State) Valid() bool { return slices.Contains(States, s) }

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
	// ReasonNoRoom: there is no room for another of its runs now, on its node or in the
	// quota of its boxes' namespace.
	ReasonNoRoom Reason = "no_room"
	// ReasonBusyOnWork: its run on this work cannot take a message now: it waits for a
	// person to approve a call or for another run, is finishing, or reads no notes.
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
	// ReasonFinishingWork and ReasonSavingUsage: it decides for itself what it
	// takes on while it works (`sandbox.concurrency: auto`), and finishes what
	// it is working on first, or keeps what is left of its usage for that.
	ReasonFinishingWork Reason = "finishing_work"
	ReasonSavingUsage   Reason = "saving_usage"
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
	ReasonModelsAtLimit, ReasonAtCapacity, ReasonNoRoom, ReasonBusyOnWork, ReasonDepth, ReasonNotReachable,
	ReasonUnavailable, ReasonNoNode, ReasonConversationHeld, ReasonFinishingWork, ReasonSavingUsage,
	ReasonEnded, ReasonLost, ReasonStopped, ReasonLeft}

// Valid reports a reason this build knows.
func (r Reason) Valid() bool { return slices.Contains(Reasons, r) }

// CloseReason is why a meet closed.
type CloseReason string

// The ways a meet closes.
const (
	// CloseOutcome: everyone still in it was done with its outcome, or one of
	// them closed it on that without the rest ([Meet.ClosedBy]).
	CloseOutcome CloseReason = "outcome"
	// CloseBudget: its messages reached the budget.
	CloseBudget CloseReason = "budget"
	// CloseIdle: nothing was said in it for [IdleClose].
	CloseIdle CloseReason = "idle"
	// CloseEveryoneLeft: the seats it was for all left it.
	CloseEveryoneLeft CloseReason = "everyone_left"
)

// CloseReasons is every close reason this build knows, each a sentence on the
// dashboard (`TestTheDashboardKnowsEveryMeetCode`).
var CloseReasons = []CloseReason{CloseOutcome, CloseBudget, CloseIdle, CloseEveryoneLeft}

// Valid reports a close reason this build knows.
func (c CloseReason) Valid() bool { return slices.Contains(CloseReasons, c) }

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
	// allows. Post the outcome where the work lives.
	ErrBudgetSpent = errors.New("meet: the meet's messages are spent; post the outcome where the work lives")
	// ErrSteersSpent: people have sent the meet every message it takes from them.
	// Write the rest where the work lives.
	ErrSteersSpent = errors.New("meet: the meet has every message it takes from people; write the rest where the " +
		"work lives")
	// ErrNoOutcome: nobody has put an outcome to the meet, so there is none to be
	// done with, to close it on or to post. Put one first.
	ErrNoOutcome = errors.New("meet: no outcome stands in the meet; put one first")
	// ErrOutcomeStands: another participant's outcome stands, and only its writer
	// puts another while it is in the meet. Say what is missing in it.
	ErrOutcomeStands = errors.New("meet: another participant's outcome stands in the meet; say whether you are " +
		"done with it, or what is missing")
	// ErrNoChange: the transition would change nothing (a seat leaving a meet
	// it already left). Nothing is written and nothing is published.
	ErrNoChange = errors.New("meet: nothing to change")
)
