package coord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/iam"
)

// Meet is one live exchange between agent seats, as the FLEET records it
// (internal/meet holds its rules).
//
// AN AUTHORIZATION AND ACCOUNTING RECORD, NEVER A TRANSPORT, so it holds no
// words: the summary, every message, the outcome and an objection's reason
// ride the events and the sessions that read them. What it holds is who is in
// it and how, what it is charged to, how far its messages have counted, and
// how it ended. Shared because its seats are on different nodes, and every
// node holding one decides from it whether a message reaches its run.
type Meet struct {
	ID uuid.UUID `json:"id"`

	// Work is what the meet is about, as a reference a page can open (a
	// named kind and its id); zero for a meet about no work.
	Work MeetRef `json:"work,omitzero"`
	// Conversation is the identity key a turn the meet starts continues: the
	// caller's conversation, else its item's, else `meet:<id>`.
	Conversation string `json:"conversation,omitempty"`
	// WorkItem and Basis are the item every turn the meet starts is charged
	// to and the rule that charged it ([MeetBasisCalledBy]), and WorkingFor
	// whom the caller's turn works for, and so every turn the meet starts:
	// each empty for none. JSON that internal/meet types as the events'
	// types.WorkItem and types.WorkingFor, because coord knows neither and a
	// key a newer build adds to them must ride an older node's write whole;
	// coord bounds only their bytes.
	WorkItem   json.RawMessage `json:"work_item,omitempty"`
	Basis      string          `json:"basis,omitempty"`
	WorkingFor json.RawMessage `json:"working_for,omitempty"`

	Caller MeetCaller `json:"caller"`
	// Depth is the call's delegation depth, charged once at the call.
	Depth int `json:"depth"`

	// Participants is every seat called, the caller's own included, by seat.
	Participants []MeetParticipant `json:"participants"`

	// Seq numbers every message, the engine's included, so one order holds
	// for every reader; Used counts the participants' own against Budget.
	Seq    int `json:"seq"`
	Used   int `json:"used"`
	Budget int `json:"budget"`

	// CloseReason, ClosedBy (a seat, empty for the engine) and OutcomePosted
	// (where the outcome was posted, zero for none) say how it ended.
	CloseReason   MeetCloseReason `json:"close_reason,omitempty"`
	ClosedBy      string          `json:"closed_by,omitempty"`
	OutcomePosted MeetRef         `json:"outcome_posted,omitzero"`
	// Confirmations is each participant's word on the outcome, by seat.
	Confirmations []MeetConfirmation `json:"confirmations,omitempty"`

	OpenedAt time.Time `json:"opened_at"`
	LastAt   time.Time `json:"last_at"`
	// ClosedAt is zero while open: a zero time rather than a status, so
	// "when did it close" and "is it closed" cannot disagree.
	ClosedAt time.Time `json:"closed_at,omitzero"`
}

// MeetRef is an object a meet names: a named kind (internal/named) and its id.
type MeetRef struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// MeetCaller is the turn that called a meet.
type MeetCaller struct {
	Seat   string `json:"seat"`
	Turn   string `json:"turn"`
	Launch string `json:"launch,omitempty"`
}

// MeetParticipant is one seat of a meet and where it stands.
type MeetParticipant struct {
	Seat string `json:"seat"`
	// Needed is whether the caller needs the seat: a needed seat that cannot
	// join starts nothing.
	Needed bool      `json:"needed,omitempty"`
	State  MeetState `json:"state"`
	// How, Launch and Turn are the run a joined seat is in; Launch and Turn
	// are filled at launch for a started one.
	How    MeetHow `json:"how,omitempty"`
	Launch string  `json:"launch,omitempty"`
	Turn   string  `json:"turn,omitempty"`
	// ClaimedBy is the holder that claimed a called seat's slot.
	ClaimedBy MeetClaim `json:"claimed_by,omitzero"`
	// Reason is why a declined seat could not be in it, or why it left.
	Reason MeetReason `json:"reason,omitempty"`
	// Since is the seq at its latest join; Spoke the seq of its last message
	// and Asked of the last that asked it, zero for none.
	Since int `json:"since,omitempty"`
	Spoke int `json:"spoke,omitempty"`
	Asked int `json:"asked,omitempty"`
	// Waiting is its run's wait on the meet, zero for none.
	Waiting MeetWaiting `json:"waiting,omitzero"`
	// At is the instant of its last change.
	At time.Time `json:"at"`
}

// MeetClaim is a holder's claim on a seat's slot: its node and its tenure.
type MeetClaim struct {
	Node  string `json:"node"`
	Epoch int64  `json:"epoch"`
}

// MeetWaiting is a run's wait on a meet: its job, and when the held call ends
// (zero for a run parked on it).
type MeetWaiting struct {
	Job   string    `json:"job"`
	Until time.Time `json:"until,omitzero"`
}

// MeetConfirmation is one participant's word on a closed meet's outcome. Its
// reason is words, so it is on the `meet_confirmed` row alone.
type MeetConfirmation struct {
	Seat    string      `json:"seat"`
	Verdict MeetVerdict `json:"verdict"`
	At      time.Time   `json:"at"`
}

// Open reports whether the meet still carries messages.
func (m Meet) Open() bool { return m.ClosedAt.IsZero() }

// Participant is seat's entry, and whether the meet has one.
func (m Meet) Participant(seat string) (MeetParticipant, bool) {
	i := slices.IndexFunc(m.Participants, func(p MeetParticipant) bool { return p.Seat == seat })
	if i < 0 {
		return MeetParticipant{}, false
	}
	return m.Participants[i], true
}

// Clone is m with nothing shared with it and every instant in UTC: what a
// store hands out, so a caller changing what it read changes nothing stored.
func (m Meet) Clone() Meet {
	m.WorkItem = slices.Clone(m.WorkItem)
	m.WorkingFor = slices.Clone(m.WorkingFor)
	m.Participants = slices.Clone(m.Participants)
	for i := range m.Participants {
		p := &m.Participants[i]
		p.At = p.At.UTC()
		p.Waiting.Until = utcOrZero(p.Waiting.Until)
	}
	m.Confirmations = slices.Clone(m.Confirmations)
	for i := range m.Confirmations {
		m.Confirmations[i].At = m.Confirmations[i].At.UTC()
	}
	m.OpenedAt, m.LastAt, m.ClosedAt = m.OpenedAt.UTC(), m.LastAt.UTC(), utcOrZero(m.ClosedAt)
	return m
}

// utcOrZero is t in UTC, the zero time left zero.
func utcOrZero(t time.Time) time.Time {
	if t.IsZero() {
		return time.Time{}
	}
	return t.UTC()
}

// MeetState is where a seat stands in a meet.
type MeetState string

// The states a participant moves through.
const (
	// MeetCalled: called, not yet in it; a holder may have claimed its slot.
	MeetCalled MeetState = "called"
	// MeetJoined: in it, with the run it is in.
	MeetJoined MeetState = "joined"
	// MeetDeclined: it could not be in it, and why.
	MeetDeclined MeetState = "declined"
	// MeetLeft: it was in it and is no longer, and why.
	MeetLeft MeetState = "left"
)

// Valid reports a state this build knows.
func (s MeetState) Valid() bool {
	return slices.Contains([]MeetState{MeetCalled, MeetJoined, MeetDeclined, MeetLeft}, s)
}

// MeetHow is how a joined seat is in a meet.
type MeetHow string

// The ways a seat joins.
const (
	// MeetByRun: a run of the seat already on the work joined in that run.
	MeetByRun MeetHow = "run"
	// MeetStarted: the call started a turn of the seat for the meet.
	MeetStarted MeetHow = "started"
)

// Valid reports a way of joining this build knows.
func (h MeetHow) Valid() bool { return h == MeetByRun || h == MeetStarted }

// MeetReason is why a seat could not be in a meet, or why it left one: a
// code, never words, so the record holds none and a reader words it.
type MeetReason string

// Why a seat could not be in a meet.
const (
	MeetPaused        MeetReason = "paused"
	MeetCompanyHeld   MeetReason = "company_held"
	MeetNoTurnEngine  MeetReason = "no_turn_engine"
	MeetOutOfBudget   MeetReason = "out_of_budget"
	MeetModelsAtLimit MeetReason = "models_at_limit"
	MeetAtCapacity    MeetReason = "at_capacity"
	// MeetBusyOnWork: its run on this work cannot take a message now: parked
	// on a person, or a harness that reads no notes.
	MeetBusyOnWork MeetReason = "busy_on_work"
	// MeetDepth: the call is at the delegation depth cap.
	MeetDepth MeetReason = "depth"
	// MeetNotReachable: the chart does not let the caller reach it, or it is
	// a person's seat or the caller's own.
	MeetNotReachable MeetReason = "not_reachable"
	// MeetUnavailable: what decides it could not be read (its pause, the
	// store), so it is not in it rather than in it unchecked.
	MeetUnavailable MeetReason = "unavailable"
	// MeetNoNode: no node holds the seat.
	MeetNoNode MeetReason = "no_node"
)

// Why a seat left a meet.
const (
	// MeetEnded: its run ended.
	MeetEnded MeetReason = "ended"
	// MeetLost: its run was lost.
	MeetLost MeetReason = "lost"
	// MeetStopped: somebody stopped its run.
	MeetStopped MeetReason = "stopped"
	// MeetLeftByChoice: it left of its own accord.
	MeetLeftByChoice MeetReason = "left"
)

// MeetReasons is every reason this build knows, the set a reader that words
// one is held to.
var MeetReasons = []MeetReason{MeetPaused, MeetCompanyHeld, MeetNoTurnEngine, MeetOutOfBudget,
	MeetModelsAtLimit, MeetAtCapacity, MeetBusyOnWork, MeetDepth, MeetNotReachable, MeetUnavailable,
	MeetNoNode, MeetEnded, MeetLost, MeetStopped, MeetLeftByChoice}

// Valid reports a reason this build knows.
func (r MeetReason) Valid() bool { return slices.Contains(MeetReasons, r) }

// MeetVerdict is a participant's word on a closed meet's outcome.
type MeetVerdict string

// A participant confirms the outcome, or objects to it.
const (
	MeetConfirm MeetVerdict = "confirm"
	MeetObject  MeetVerdict = "object"
)

// Valid reports a verdict this build knows.
func (v MeetVerdict) Valid() bool { return v == MeetConfirm || v == MeetObject }

// MeetCloseReason is why a meet closed.
type MeetCloseReason string

// The ways a meet closes.
const (
	// MeetClosedWithOutcome: a participant closed it with the outcome.
	MeetClosedWithOutcome MeetCloseReason = "outcome"
	// MeetClosedAtBudget: its messages reached the budget.
	MeetClosedAtBudget MeetCloseReason = "budget"
	// MeetClosedIdle: nothing was said in it for the idle close's while.
	MeetClosedIdle MeetCloseReason = "idle"
	// MeetClosedEveryoneLeft: no participant was left in it.
	MeetClosedEveryoneLeft MeetCloseReason = "everyone_left"
)

// Valid reports a close reason this build knows.
func (c MeetCloseReason) Valid() bool {
	return slices.Contains([]MeetCloseReason{MeetClosedWithOutcome, MeetClosedAtBudget, MeetClosedIdle,
		MeetClosedEveryoneLeft}, c)
}

// MeetBasisCalledBy is the basis a turn a meet starts is charged to its item
// under: the item the calling turn was on (internal/events/types'
// WorkItemBasis spells it too).
const MeetBasisCalledBy = "called_by"

// WHAT A MEET'S RECORD MAY HOLD: its widest is a small value read at the term
// ([SmallValueBytes]); internal/coord/kv's widest-record test weighs it.

// MaxMeetParticipants is the most seats one meet holds, the caller's own
// included. EIGHT: every message is a prompt in each recipient's session, so
// past a handful of seats an exchange is a discussion that belongs on the
// work, where people see it; and eight at their widest keep the record a
// small value.
const MaxMeetParticipants = 8

// MaxMeetCodeBytes is the most a code a meet holds takes: a state, a way of
// joining, a reason, a verdict, a close reason, a basis or a ref's kind, each
// a word this package or internal/named defines, the longest fifteen bytes.
const MaxMeetCodeBytes = 32

// MaxMeetIDBytes is the most an identifier a meet holds takes: a turn's, a
// launch's or a job's, each a UUID or an engine-minted key of one.
const MaxMeetIDBytes = 128

// MaxMeetRefBytes is the most a ref's id takes: a work item's id or key, a
// change's `<repository>!<number>`, a page's or a room's id.
const MaxMeetRefBytes = 256

// MaxMeetWorkItemBytes is the most the work item takes as stored: a backend,
// an id, a key and a project.
const MaxMeetWorkItemBytes = 1 << 10

// MaxMeetWorkingForBytes is the most whom the caller works for takes as
// stored: a kind, a seat handle or a login, and two lists of iam's few grants.
const MaxMeetWorkingForBytes = 1 << 10

// Check refuses a meet that names no id, holds more seats than
// [MaxMeetParticipants], names a seat twice, or has a field past its bound
// as stored ([ErrValueTooLarge]). An unknown code is NOT refused: a newer
// build's reason rides this build's writes whole, as any enum off the wire.
func (m Meet) Check() error {
	switch {
	case m.ID == uuid.Nil:
		return errors.New("coord: a meet needs an id")
	case len(m.Participants) > MaxMeetParticipants:
		return fmt.Errorf("%w: a meet of %d seats, past the %d it holds", ErrValueTooLarge,
			len(m.Participants), MaxMeetParticipants)
	case len(m.Confirmations) > MaxMeetParticipants:
		return fmt.Errorf("%w: a meet of %d confirmations, past the %d it holds", ErrValueTooLarge,
			len(m.Confirmations), MaxMeetParticipants)
	}
	fields := []struct {
		field, value string
		max          int
	}{
		{"work's kind", m.Work.Kind, MaxMeetCodeBytes}, {"work's id", m.Work.ID, MaxMeetRefBytes},
		{"conversation", m.Conversation, MaxConversationIDBytes}, {"basis", m.Basis, MaxMeetCodeBytes},
		{"caller's seat", m.Caller.Seat, iam.MaxLogin}, {"caller's turn", m.Caller.Turn, MaxMeetIDBytes},
		{"caller's launch", m.Caller.Launch, MaxMeetIDBytes},
		{"close reason", string(m.CloseReason), MaxMeetCodeBytes}, {"closer", m.ClosedBy, iam.MaxLogin},
		{"outcome's kind", m.OutcomePosted.Kind, MaxMeetCodeBytes},
		{"outcome's id", m.OutcomePosted.ID, MaxMeetRefBytes},
	}
	for _, f := range fields {
		if err := holdField("a meet", f.field, f.value, f.max); err != nil {
			return err
		}
	}
	if n := encodedJSON(m.WorkItem); n > MaxMeetWorkItemBytes {
		return fmt.Errorf("%w: a meet's work item of %d bytes as stored, past the %d it holds",
			ErrValueTooLarge, n, MaxMeetWorkItemBytes)
	}
	if n := encodedJSON(m.WorkingFor); n > MaxMeetWorkingForBytes {
		return fmt.Errorf("%w: a meet's requester of %d bytes as stored, past the %d it holds",
			ErrValueTooLarge, n, MaxMeetWorkingForBytes)
	}
	seen := map[string]bool{}
	for _, p := range m.Participants {
		if err := p.check(); err != nil {
			return err
		}
		if seen[p.Seat] {
			return fmt.Errorf("coord: a meet names the seat %q twice", p.Seat)
		}
		seen[p.Seat] = true
	}
	confirmed := map[string]bool{}
	for _, c := range m.Confirmations {
		if err := holdField("a meet's confirmation", "seat", c.Seat, iam.MaxLogin); err != nil {
			return err
		}
		if err := holdField("a meet's confirmation", "verdict", string(c.Verdict), MaxMeetCodeBytes); err != nil {
			return err
		}
		if confirmed[c.Seat] {
			return fmt.Errorf("coord: a meet holds the seat %q's word twice", c.Seat)
		}
		confirmed[c.Seat] = true
	}
	return nil
}

// check refuses a participant with a field past its bound as stored.
func (p MeetParticipant) check() error {
	for _, f := range []struct {
		field, value string
		max          int
	}{
		{"seat", p.Seat, iam.MaxLogin}, {"state", string(p.State), MaxMeetCodeBytes},
		{"way of joining", string(p.How), MaxMeetCodeBytes}, {"launch", p.Launch, MaxMeetIDBytes},
		{"turn", p.Turn, MaxMeetIDBytes}, {"claiming node", p.ClaimedBy.Node, MaxNodeIDBytes},
		{"reason", string(p.Reason), MaxMeetCodeBytes}, {"waiting job", p.Waiting.Job, MaxMeetIDBytes},
	} {
		if err := holdField("a meet's participant", f.field, f.value, f.max); err != nil {
			return err
		}
	}
	return nil
}

// Meets is the fleet's record of the meets between agent seats.
//
// RAISES rather than answering empty, everywhere, as [Channels] does: "no
// such meet" refuses a message, and "the store could not be read" is a round
// to retry. Every write is a compare-and-swap on the record's revision.
type Meets interface {
	// CreateMeet records a new meet, IGNORING an id that already exists and
	// answering false: the id is minted per call, so a collision is a retried
	// write of one call, and overwriting would reset a meet already carrying
	// messages. A meet [Meet.Check] refuses is an error, nothing written.
	CreateMeet(ctx context.Context, m Meet) (bool, error)

	// Meet reads one record, reporting whether it exists.
	Meet(ctx context.Context, id uuid.UUID) (Meet, bool, error)

	// UpdateMeet writes apply's answer to the stored meet under a
	// compare-and-swap on its revision, asked again on a conflict, and
	// returns what it wrote. apply may be called more than once and is
	// handed a copy each time. Its error, or a meet [Meet.Check] refuses,
	// aborts with nothing written and is returned as it is. A meet not there
	// is false and no error, apply never called.
	UpdateMeet(ctx context.Context, id uuid.UUID, apply func(Meet) (Meet, error)) (Meet, bool, error)

	// OpenMeets returns every meet still open, by id: the idle close's read,
	// and a seat's open meets.
	OpenMeets(ctx context.Context) ([]Meet, error)

	// AllMeets returns every meet this store still holds, open and closed, by
	// id: a read surface's, apart from OpenMeets for [Channels.AllChannels]'
	// reason.
	AllMeets(ctx context.Context) ([]Meet, error)

	// PurgeMeets deletes meets closed before cutoff, returning the count. An
	// open meet is never purged however old: its seats still act on it.
	PurgeMeets(ctx context.Context, cutoff time.Time) (int64, error)
}
