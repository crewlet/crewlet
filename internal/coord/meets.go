package coord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/iam"
)

// Meet is one live exchange between agent seats, as the FLEET stores it:
// internal/meet's record, in the shape this package bounds, every code a string
// (internal/meet holds the vocabularies and the rules).
//
// AN AUTHORIZATION AND ACCOUNTING RECORD, NEVER A TRANSPORT, so it holds no
// words but its title (Summary, short, redacted where meet writes it): every
// message, the outcome among them, rides the events and the sessions that read
// them. Shared because its seats are on different nodes, and the node holding
// each decides from it whether a message reaches its run.
type Meet struct {
	ID uuid.UUID `json:"id"`

	// Work is what the meet is about, as a reference a page can open (a
	// named kind and its id); zero for a meet about no work.
	Work MeetRef `json:"work,omitzero"`
	// Summary is the meet's title, the caller's words: the one exception to
	// the record holding no words, since every list of meets needs a title.
	// Bounded by [MaxMeetSummaryBytes].
	Summary string `json:"summary,omitempty" untrusted:"name"`
	// Conversation is the identity key a turn the meet starts continues.
	Conversation string `json:"conversation,omitempty"`
	// WorkItem and Basis are the item every turn the meet starts is charged
	// to and the rule that charged it, and WorkingFor whom the caller works
	// for: JSON internal/meet types as types.WorkItem and types.WorkingFor,
	// which coord cannot import (they import coord), so it bounds their bytes.
	WorkItem   json.RawMessage `json:"work_item,omitempty"`
	Basis      string          `json:"basis,omitempty"`
	WorkingFor json.RawMessage `json:"working_for,omitempty"`

	Caller MeetCaller `json:"caller"`
	Depth  int        `json:"depth"`
	// Participants is every seat called, the caller's own included.
	Participants []MeetParticipant `json:"participants,omitempty"`

	Seq    int `json:"seq"`
	Budget int `json:"budget"`
	Used   int `json:"used"`

	// People is who spoke in it from outside it, and Steered how many messages
	// people sent it.
	People  []MeetPerson `json:"people,omitempty"`
	Steered int          `json:"steered,omitempty"`

	ClosedBy    string `json:"closed_by,omitempty"`
	CloseReason string `json:"close_reason,omitempty"`
	// Outcome is the outcome standing in it, nil while nobody has put one.
	Outcome       *MeetOutcome `json:"outcome,omitempty"`
	OutcomePosted *MeetRef     `json:"outcome_posted,omitempty"`
	// Unsent is every word of the engine's numbered in the meet and not yet
	// sent to everybody it is for, oldest first.
	Unsent []MeetWord `json:"unsent,omitempty"`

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
	Seat     string `json:"seat"`
	TurnID   string `json:"turn_id,omitempty"`
	LaunchID string `json:"launch_id,omitempty"`
}

// MeetParticipant is one seat of a meet and where it stands.
type MeetParticipant struct {
	Seat string `json:"seat"`
	// Run is a run participant's turn id, empty for a seat's.
	Run      string `json:"run,omitempty"`
	Needed   bool   `json:"needed,omitempty"`
	State    string `json:"state"`
	How      string `json:"how,omitempty"`
	Reason   string `json:"reason,omitempty"`
	LaunchID string `json:"launch_id,omitempty"`
	TurnID   string `json:"turn_id,omitempty"`
	// Session is the turn of the seat whose session it is met in, empty for the meet's
	// own conversation and for a run, which is met in itself.
	Session string `json:"session,omitempty"`
	// ClaimedBy is the holder that claimed a called seat's slot.
	ClaimedBy *MeetClaim `json:"claimed_by,omitempty"`
	Since     int        `json:"since,omitempty"`
	Spoke     int        `json:"spoke,omitempty"`
	Asked     int        `json:"asked,omitempty"`
	// Done is the number the meet had reached as it last said it was done.
	Done int `json:"done,omitempty"`
	// Unread is the number of the last message said to it, until its run is known
	// to have been handed all that was.
	Unread int `json:"unread,omitempty"`
	// Waiting is its run's wait on the meet.
	Waiting *MeetWaiting `json:"waiting,omitempty"`
	At      time.Time    `json:"at"`
}

// MeetClaim is a holder's claim on a seat's slot: its node and its tenure.
type MeetClaim struct {
	Node  string `json:"node"`
	Epoch int64  `json:"epoch"`
}

// MeetWaiting is a run's wait on a meet: its job, and when the wait call ends
// (zero for a run parked on it).
type MeetWaiting struct {
	Job   string    `json:"job"`
	Until time.Time `json:"until,omitzero"`
}

// MeetPerson is a person who spoke in a meet, never one of its participants: under
// their seat's handle, or their login where they hold none, which Kind tells apart.
type MeetPerson struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
	// Spoke is the number of their last message, At when they sent it and Request
	// the request that did.
	Spoke   int       `json:"spoke"`
	At      time.Time `json:"at"`
	Request uuid.UUID `json:"request"`
	// Asked is the number of the last message that asked them for an answer since,
	// and AskedAt when it was sent.
	Asked   int       `json:"asked,omitempty"`
	AskedAt time.Time `json:"asked_at,omitzero"`
}

// MeetOutcome is the outcome standing in a meet: the number of the message that
// says it, its writer by its PLACE in [Meet.Participants], as a [MeetWord] names
// one, and when.
type MeetOutcome struct {
	Seq int       `json:"seq"`
	By  int       `json:"by"`
	At  time.Time `json:"at"`
}

// MeetWord is a word of the engine's still to be sent: what it says as a code,
// never its text, which is read off the record. A participant is named by its
// PLACE in [Meet.Participants], which no write changes.
type MeetWord struct {
	Seq    int    `json:"seq"`
	Kind   string `json:"kind"`
	About  int    `json:"about,omitempty"`
	Reason string `json:"reason,omitempty"`
	// To holds bit i for the participant at place i still to be told.
	To uint16 `json:"to,omitempty"`
	// Recorded is whether its audit rows are published.
	Recorded bool      `json:"recorded,omitempty"`
	At       time.Time `json:"at"`
}

// Open reports whether the meet still carries messages.
func (m Meet) Open() bool { return m.ClosedAt.IsZero() }

// Unsettled reports whether the meet is open, or owes somebody a word.
func (m Meet) Unsettled() bool { return m.Open() || len(m.Unsent) > 0 }

// Clone is m with nothing shared with it and every instant in UTC: what a
// store hands out, so a caller changing what it read changes nothing stored.
func (m Meet) Clone() Meet {
	m.WorkItem = slices.Clone(m.WorkItem)
	m.WorkingFor = slices.Clone(m.WorkingFor)
	if m.Outcome != nil {
		outcome := *m.Outcome
		outcome.At = outcome.At.UTC()
		m.Outcome = &outcome
	}
	if m.OutcomePosted != nil {
		posted := *m.OutcomePosted
		m.OutcomePosted = &posted
	}
	m.Participants = slices.Clone(m.Participants)
	for i := range m.Participants {
		p := &m.Participants[i]
		p.At = p.At.UTC()
		if p.ClaimedBy != nil {
			claim := *p.ClaimedBy
			p.ClaimedBy = &claim
		}
		if p.Waiting != nil {
			waiting := *p.Waiting
			waiting.Until = utcOrZero(waiting.Until)
			p.Waiting = &waiting
		}
	}
	m.People = slices.Clone(m.People)
	for i := range m.People {
		m.People[i].At, m.People[i].AskedAt = m.People[i].At.UTC(), utcOrZero(m.People[i].AskedAt)
	}
	m.Unsent = slices.Clone(m.Unsent)
	for i := range m.Unsent {
		m.Unsent[i].At = m.Unsent[i].At.UTC()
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

// WHAT A MEET'S RECORD MAY HOLD: its widest is a small value read at the term
// ([SmallValueBytes]); internal/coord/kv's widest-record test weighs it.

// MaxMeetParticipants is the most participants one meet holds, seats and runs
// together, the caller's own included: internal/meet's MaxColleagues and the
// caller, which its tests hold this to.
const MaxMeetParticipants = 8

// MaxMeetSummaryBytes is the most the title takes as stored: internal/meet's
// 200 runes at the six bytes JSON writes the most-escaping one in.
const MaxMeetSummaryBytes = 200 * 6

// MaxMeetCodeBytes is the most a code a meet holds takes: a state, a way of
// joining, a reason, a close reason, a basis or a ref's kind, each a word
// internal/meet, internal/events/types or internal/named defines, the longest
// fifteen bytes.
const MaxMeetCodeBytes = 32

// MaxMeetIDBytes is the most an identifier a meet holds takes: a turn's, a
// launch's or a job's, each a UUID or an engine-minted key of one.
const MaxMeetIDBytes = 64

// MaxMeetUnsent is the most words a meet holds unsent: one that each participant is
// out and the close, nine, fit it whatever else is owed. For room internal/meet
// lets go a word that a run goes on in a fresh session, then one a newer word
// says again.
const MaxMeetUnsent = 10

// MaxMeetPeople is the most people a meet's record names: what its widest has room
// for. For room internal/meet lets go the one who spoke longest ago.
const MaxMeetPeople = 4

// MaxMeetSeq is the most a message's number takes: ten digits, where no meet comes
// near four, its members having a budget of sixteen. Each participant holds five such
// numbers, and the widest record must fit its key's class.
const MaxMeetSeq = math.MaxInt32

// MaxMeetRunBytes is the most the turn a participant is, or is met in the
// session of, takes: a UUID's 36, as the engine mints every turn id. Held apart
// from [MaxMeetIDBytes] since every participant may carry one of the two and the
// widest record must fit its key's class.
const MaxMeetRunBytes = 36

// MaxMeetKeyBytes is the most a participant's key takes, as the closer is
// named: a seat handle, or one, a slash and a run's turn id.
const MaxMeetKeyBytes = iam.MaxLogin + 1 + MaxMeetRunBytes

// MaxMeetRefBytes is the most a ref's id takes: a work item's id or key, a
// change's `<repository>!<number>`, a page's or a room's id.
const MaxMeetRefBytes = 256

// MaxMeetWorkItemBytes is the most the work item takes as stored: a backend,
// an id, a key and a project.
const MaxMeetWorkItemBytes = 1 << 10

// MaxMeetWorkingForBytes is the most whom the caller works for takes as
// stored: a kind, a seat handle or a login, and two lists of iam's few grants.
const MaxMeetWorkingForBytes = 1 << 10

// Check refuses a meet that names no id, holds more participants than
// [MaxMeetParticipants], names one twice (a seat, or a run of it) or as a run met
// in another turn's session, or has a field past its bound as stored
// ([ErrValueTooLarge]). It reads no code: internal/meet holds the
// vocabularies, and a newer build's code rides this build's writes whole.
func (m Meet) Check() error {
	switch {
	case m.ID == uuid.Nil:
		return errors.New("coord: a meet needs an id")
	case len(m.Participants) > MaxMeetParticipants:
		return fmt.Errorf("%w: a meet of %d participants, past the %d it holds", ErrValueTooLarge,
			len(m.Participants), MaxMeetParticipants)
	case len(m.Unsent) > MaxMeetUnsent:
		return fmt.Errorf("%w: a meet of %d words unsent, past the %d it holds", ErrValueTooLarge,
			len(m.Unsent), MaxMeetUnsent)
	case len(m.People) > MaxMeetPeople:
		return fmt.Errorf("%w: a meet naming %d people, past the %d it holds", ErrValueTooLarge, len(m.People),
			MaxMeetPeople)
	}
	if err := holdSeq("a meet", "last message", m.Seq); err != nil {
		return err
	}
	if err := holdSeq("a meet", "count of messages from people", m.Steered); err != nil {
		return err
	}
	if o := m.Outcome; o != nil {
		if o.By < 0 || o.By >= len(m.Participants) {
			return fmt.Errorf("%w: a meet's outcome is by place %d, past its %d participants", ErrValueTooLarge, o.By,
				len(m.Participants))
		}
		if err := holdSeq("a meet", "outcome", o.Seq); err != nil {
			return err
		}
	}
	var posted MeetRef
	if m.OutcomePosted != nil {
		posted = *m.OutcomePosted
	}
	fields := []struct {
		field, value string
		max          int
	}{
		{"work's kind", m.Work.Kind, MaxMeetCodeBytes}, {"work's id", m.Work.ID, MaxMeetRefBytes},
		{"summary", m.Summary, MaxMeetSummaryBytes},
		{"conversation", m.Conversation, MaxConversationIDBytes}, {"basis", m.Basis, MaxMeetCodeBytes},
		{"caller's seat", m.Caller.Seat, iam.MaxLogin}, {"caller's turn", m.Caller.TurnID, MaxMeetIDBytes},
		{"caller's launch", m.Caller.LaunchID, MaxMeetIDBytes},
		{"close reason", m.CloseReason, MaxMeetCodeBytes}, {"closer", m.ClosedBy, MaxMeetKeyBytes},
		{"post's kind", posted.Kind, MaxMeetCodeBytes}, {"post's id", posted.ID, MaxMeetRefBytes},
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
		key := p.Seat + "/" + p.Run
		if seen[key] {
			return fmt.Errorf("coord: a meet names the participant %q (run %q) twice", p.Seat, p.Run)
		}
		seen[key] = true
	}
	for _, p := range m.People {
		if err := p.check(); err != nil {
			return err
		}
	}
	for _, w := range m.Unsent {
		if err := w.check(len(m.Participants)); err != nil {
			return err
		}
	}
	return nil
}

// check refuses a person with a field past its bound as stored.
func (p MeetPerson) check() error {
	if err := holdField("a meet's person", "kind", p.Kind, MaxMeetCodeBytes); err != nil {
		return err
	}
	if err := holdField("a meet's person", "name", p.Name, iam.MaxLogin); err != nil {
		return err
	}
	if err := holdSeq("a meet's person", "last message spoken", p.Spoke); err != nil {
		return err
	}
	return holdSeq("a meet's person", "last message asking them", p.Asked)
}

// check refuses a word that names a place past the meet's participants, or has
// a code past its bound as stored.
func (w MeetWord) check(participants int) error {
	if w.About < 0 || w.About >= participants || w.To>>participants != 0 {
		return fmt.Errorf("%w: word %d of a meet names a place past its %d participants", ErrValueTooLarge, w.Seq,
			participants)
	}
	if err := holdSeq("a meet's word", "number", w.Seq); err != nil {
		return err
	}
	if err := holdField("a meet's word", "kind", w.Kind, MaxMeetCodeBytes); err != nil {
		return err
	}
	return holdField("a meet's word", "reason", w.Reason, MaxMeetCodeBytes)
}

// check refuses a participant with a field past its bound as stored, or that holds
// a run and a session at once: the widest record has room for one of the two.
func (p MeetParticipant) check() error {
	if p.Run != "" && p.Session != "" {
		return fmt.Errorf("%w: a meet's participant is run %q and met in the session of turn %q, where it holds one",
			ErrValueTooLarge, p.Run, p.Session)
	}
	var claim MeetClaim
	if p.ClaimedBy != nil {
		claim = *p.ClaimedBy
	}
	var waiting MeetWaiting
	if p.Waiting != nil {
		waiting = *p.Waiting
	}
	for _, f := range []struct {
		field, value string
		max          int
	}{
		{"seat", p.Seat, iam.MaxLogin}, {"run", p.Run, MaxMeetRunBytes}, {"state", p.State, MaxMeetCodeBytes},
		{"way of joining", p.How, MaxMeetCodeBytes}, {"launch", p.LaunchID, MaxMeetIDBytes},
		{"turn", p.TurnID, MaxMeetIDBytes}, {"session", p.Session, MaxMeetRunBytes},
		{"claiming node", claim.Node, MaxNodeIDBytes},
		{"reason", p.Reason, MaxMeetCodeBytes}, {"waiting job", waiting.Job, MaxMeetIDBytes},
	} {
		if err := holdField("a meet's participant", f.field, f.value, f.max); err != nil {
			return err
		}
	}
	for _, f := range []struct {
		field string
		seq   int
	}{
		{"last message as it joined", p.Since}, {"last message spoken", p.Spoke},
		{"last message asking it", p.Asked}, {"last message it was done at", p.Done},
		{"last message unread", p.Unread},
	} {
		if err := holdSeq("a meet's participant", f.field, f.seq); err != nil {
			return err
		}
	}
	return nil
}

// holdSeq refuses a number no message of a meet has ([MaxMeetSeq]); zero is none.
func holdSeq(record, field string, seq int) error {
	if seq < 0 || seq > MaxMeetSeq {
		return fmt.Errorf("%w: %s's %s is number %d, where a meet numbers its messages from 1 to %d",
			ErrValueTooLarge, record, field, seq, MaxMeetSeq)
	}
	return nil
}

// ErrMeetUnreadable marks a meet's record that IS THERE AND CANNOT BE READ by this build, as
// its bytes or a value in them do not decode: a definite answer, which asking again does not
// change, where any other error of a read is a store that said nothing.
var ErrMeetUnreadable = errors.New("coord: the meet's record cannot be read")

// Meets is the fleet's record of the meets between agent seats.
//
// RAISES rather than answering empty, everywhere: "no such meet" refuses a
// message, and "the store could not be read" is a round to retry. A backend
// that collapsed the second into the first would turn a broker blip into
// meets that refuse every message. Every write is a compare-and-swap on the
// record's revision. NO AGE: a bucket TTL cannot tell an open record from a
// closed one, so the idle close and the purge are decisions
// ([Meets.UnsettledMeets], [Meets.PurgeMeets]), never a broker's clock.
type Meets interface {
	// CreateMeet records a new meet, IGNORING an id that already exists and
	// answering false: the id is minted per call, so a collision is a retried
	// write of one call, and overwriting would reset a meet already carrying
	// messages. A meet [Meet.Check] refuses is an error, nothing written.
	CreateMeet(ctx context.Context, m Meet) (bool, error)

	// Meet reads one record, reporting whether it exists, [ErrMeetUnreadable] where it
	// does and does not decode.
	Meet(ctx context.Context, id uuid.UUID) (Meet, bool, error)

	// UpdateMeet writes apply's answer to the stored meet under a
	// compare-and-swap on its revision, asked again on a conflict, and
	// returns what it wrote. apply may be called more than once and is
	// handed a copy each time. Its error, or a meet [Meet.Check] refuses,
	// aborts with nothing written and is returned as it is. A meet not there
	// is false and no error, apply never called.
	UpdateMeet(ctx context.Context, id uuid.UUID, apply func(Meet) (Meet, error)) (Meet, bool, error)

	// OpenMeets returns every meet still open, by id: a seat's open meets.
	OpenMeets(ctx context.Context) ([]Meet, error)

	// UnsettledMeets returns every meet open or owing somebody a word
	// ([Meet.Unsettled]), by id: the sweep's read, one walk of the records as
	// OpenMeets is.
	UnsettledMeets(ctx context.Context) ([]Meet, error)

	// AllMeets returns every meet this store still holds, open and closed, by
	// id: a read surface's. Apart from OpenMeets because the rules are
	// opposite: a seat's hold must see only open meets, while a read surface
	// must see both, or the history kept until the purge is shown by nothing.
	AllMeets(ctx context.Context) ([]Meet, error)

	// PurgeMeets deletes meets closed before cutoff, returning the count. An
	// open meet is never purged however old: its seats still act on it.
	PurgeMeets(ctx context.Context, cutoff time.Time) (int64, error)

	// WatchMeet streams one meet's record on [SandboxRuns.WatchSandboxRun]'s
	// contract: its state when the watch began ([MeetUpdate.Found] false
	// where there is none), then each state it reaches, a purge as Found
	// false; a state a later write replaced may be passed over, never one
	// delivered out of order. A later record this build cannot read is passed
	// over; a first one is the call's error. A CLOSED CHANNEL (ctx ended,
	// watch failed) IS NOT A PURGE.
	WatchMeet(ctx context.Context, id uuid.UUID) (<-chan MeetUpdate, error)
}

// MeetUpdate is one state of a watched meet: the record, or none.
type MeetUpdate struct {
	Meet  Meet
	Found bool
}
