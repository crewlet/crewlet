package types

import (
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/named"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/toolname"
)

// A meet between agent seats (internal/meet), in which people may speak too: two
// WAKES that carry its words to a seat, and the audit rows that record each change of
// its record.
//
// Every one carries `meet_id`, the promoted column a meet's rows are found by
// (internal/store's node/0088), and each audit row the `turn_id` and
// `work_key` of the turn that wrote it where a turn did. A row's codes (a
// reason, a way of joining) are strings holding internal/meet's values,
// because meet imports this package and never the reverse. A row's
// words are redacted before it is published; only a wake carries them as
// written, to the seat they are for. The delegation depth, chain and parent
// turn ride the envelope, as every handoff's do.

// The two WAKE types a meet puts on a seat, named here because the publisher
// and the router must agree on them.
const (
	// MeetMessageType wakes a seat with a meet's message, on its inbox.
	MeetMessageType = "meet_message"
	// MeetStartType starts the turn of a seat a call claimed, on the seat's
	// CONTROL topic, never its inbox.
	MeetStartType = "meet_start"
)

func init() {
	events.Register[MeetMessage]()
	events.Register[MeetStart]()
	events.Register[MeetCalled]()
	events.Register[MeetJoined]()
	events.Register[MeetDeclined]()
	events.Register[MeetLeft]()
	events.Register[MeetMessageSent]()
	events.Register[MeetClosed]()
	events.Register[MeetDone]()
	events.Register[MeetOutcomePosted]()
}

// MeetMessageKind is what a message is in its meet, beside what it says: empty
// for one that only says it. The meet acts on the others (internal/meet's
// Meet.Send).
type MeetMessageKind string

// The kinds of message a meet acts on.
const (
	// MeetKindOutcome puts the meet's outcome to everyone in it, who say
	// whether they are done with it.
	MeetKindOutcome MeetMessageKind = "outcome"
	// MeetKindMissing says its writer is not done with the outcome, and what
	// is missing.
	MeetKindMissing MeetMessageKind = "missing"
	// MeetKindClosing is the engine's word that the meet is closed, its last.
	MeetKindClosing MeetMessageKind = "closing"
)

// MeetMessageKinds is every kind this build knows but a plain message's.
var MeetMessageKinds = []MeetMessageKind{MeetKindOutcome, MeetKindMissing, MeetKindClosing}

// Valid reports a kind this build knows, a plain message's included.
func (k MeetMessageKind) Valid() bool { return k == "" || slices.Contains(MeetMessageKinds, k) }

// MeetAwaits is an outcome its meet waits for one member's word on: the number of
// the message that says it, and whether that member wrote it. The zero value is a
// member the meet waits for nothing from.
type MeetAwaits struct {
	Seq int  `json:"seq"`
	Own bool `json:"own"`
}

// Said tells that member so, "" for the zero value. IT ASKS THE MEMBER ABOUT
// ITSELF, never whether it agrees: what only it knows is what it still has to say,
// to get or to finish.
func (a MeetAwaits) Said() string {
	switch {
	case a.Seq == 0:
		return ""
	case a.Own:
		return fmt.Sprintf("Your outcome in message %d stands, and the meet waits for you to weigh what was said "+
			"since: answer it, put another with `%s`, or say that yours stands with `%s`.", a.Seq, toolname.CloseMeet,
			toolname.AnswerMeetOutcome)
	}
	return fmt.Sprintf("The meet closes once everyone in it is done with the outcome in message %d, and waits for "+
		"you: say whether you have said and got all you needed, or what is missing, with `%s`.", a.Seq,
		toolname.AnswerMeetOutcome)
}

// MeetMessage is the wake one message of a meet puts on one seat's inbox, one
// event per recipient under an id the meet, the seq and the recipient make.
// A participant is named by its key (internal/meet's Participant.Key): its
// seat's handle, or `<seat>/<turn id>` for a run of the caller's seat.
type MeetMessage struct {
	MeetID uuid.UUID `json:"meet_id"`
	Seq    int       `json:"seq"`
	// From is the key of the participant that wrote it, empty for the
	// engine, and FromTurn the turn it wrote it in. FromKind is set where a
	// person wrote it, who is no participant: [iam.ActorHuman] with their seat's
	// handle as From, or [iam.ActorOperator] with the login of one who holds none.
	From     string        `json:"from,omitempty"`
	FromKind iam.ActorKind `json:"from_kind,omitempty"`
	FromTurn string        `json:"from_turn,omitempty"`
	// To is every addressee, a participant by its key and a person who spoke in the
	// meet by name, empty for everyone in it.
	To []string `json:"to,omitempty"`
	// For is the key of the participant this wake is for, one of the seat's
	// whose inbox it is on: the seat's own, or one of its runs'. A wake that
	// names none is settled unrun, never read as the seat's.
	For  string `json:"for,omitempty"`
	Text string `json:"text" untrusted:"fence"`
	// AsksAnswer is whether the writer asks an answer of the addressees.
	AsksAnswer bool            `json:"asks_answer"`
	Kind       MeetMessageKind `json:"kind,omitempty"`
	// Since is the number the meet had reached as the reader joined it
	// (internal/meet's Participant.Since), on the message its start brings it
	// in with, and 0 on every other. Nothing is sent to a seat still called, so
	// what was said between the two is the reader's to read ([MeetSinceSaid]).
	Since int `json:"since"`
	// Awaits is the outcome the meet waited for the reader's word on as this was
	// sent (internal/meet's Meet.Awaits), this message's own where it says one.
	Awaits MeetAwaits `json:"awaits,omitzero"`
	// Conversation, the item with its basis and WorkingFor are what a turn the
	// message starts continues, is charged to and works for: the caller's, off the
	// meet's record, but for a reader met in a session of its own on other work or in
	// another conversation (internal/meet's Participant.Session), whose conversation and
	// item are that session's. Elsewhere says that it is another than the meet's own: a turn
	// started there goes on only from work that came with the same outsider's words as the
	// meet's, or with none as that has none.
	Conversation  string        `json:"conversation,omitempty"`
	Elsewhere     bool          `json:"elsewhere"`
	WorkItem      *WorkItem     `json:"work_item,omitempty"`
	WorkItemBasis WorkItemBasis `json:"work_item_basis,omitempty"`
	WorkingFor    *WorkingFor   `json:"working_for,omitempty"`
}

// EventType is the "meet_message" wire type.
func (MeetMessage) EventType() string { return MeetMessageType }

// Actor is the seat or person that wrote the message, or the engine.
func (e MeetMessage) Actor() string { return MeetSeatOf(e.From) }

// FromRunOf reports whether a run of seat wrote it, in the seat's own place or
// by its own key. Nobody is handed their own words, so to a reader of seat the
// writer is ANOTHER RUN OF ITS SEAT, neither a colleague nor an outsider.
func (e MeetMessage) FromRunOf(seat string) bool {
	return e.From != "" && MeetSeatOf(e.From) == seat
}

// TriggerOrigin names the meet the message was said in.
func (e MeetMessage) TriggerOrigin() TriggerOrigin {
	return TriggerOrigin{Kind: OriginMeet, ID: e.MeetID.String()}
}

// PhraseFor names the meet the message was said in.
func (e MeetMessage) PhraseFor(string) named.Line {
	return leadLine(e.From, named.Words("said in meet ").Name(named.MeetRef(e.MeetID.String())))
}

// Brief is the message as a turn's ask: who said it in which meet, its number,
// then its words. A turn's prompt reads it as its note does instead
// (internal/agent/prompts' MeetBrief); this is the plain statement.
func (e MeetMessage) Brief() string {
	writer := e.From
	if writer == "" {
		writer = "Crewlet"
	}
	return fmt.Sprintf("%s said in meet %s, message %d:\n\n%s", writer, e.MeetID, e.Seq, e.Text)
}

// Quoted is the message's words and the label they are fenced under, with no
// lead: the line naming its writer and its meet is the reader's to write
// (internal/agent/prompts' meet note). A seat's words are a colleague's, as
// [MeetStart]'s are, through the one door both take ([ColleagueLabel]), and a person's
// theirs ([PersonLabel]).
func (e MeetMessage) Quoted() (lead, words string, label provenance.Label) {
	if e.FromKind != "" {
		return "", e.Text, PersonLabel(e.FromKind, e.From)
	}
	return "", e.Text, ColleagueLabel(MeetSeatOf(e.From))
}

// MeetSeatOf is the seat a participant's key names: the key itself for a
// seat's, the half before "/" for a run's. internal/meet's ParseKey holds the
// grammar and refuses a key that is none; this package sits below it.
func MeetSeatOf(key string) string {
	seat, _, _ := strings.Cut(key, "/")
	return seat
}

// MeetSinceSaid tells the reader of message seq that its meet had reached
// message since as it joined, and where what was said between is: "" where
// nothing was.
func MeetSinceSaid(seq, since int) string {
	if since <= seq {
		return ""
	}
	return fmt.Sprintf("The meet had reached message %d when you joined, and what was said after message %d is "+
		"not here: `%s` has it.", since, seq, toolname.ReadMeet)
}

// MeetPersonSaid is what whoever reads a person's message in a meet is told of its
// writer, name being what `speak_in_meet` addresses them by: that they are in no session
// and may be gone, and how to ask them something while they are there.
func MeetPersonSaid(name string) string {
	return fmt.Sprintf("%s is a person, not a member of this meet: they read it on its page, the meet does not "+
		"wait for them, and they may be gone by now. To ask them something, name `%s` in `to` and set "+
		"`asks_answer`.", name, name)
}

// MeetStart is the trigger of the turn a call starts for a seat it claimed:
// the meet, the claim it honours, its title and its first message (seq 1),
// whose Since and Awaits the seat's holder sets as the seat joins.
type MeetStart struct {
	MeetID  uuid.UUID   `json:"meet_id"`
	ClaimID uuid.UUID   `json:"claim_id"`
	Seat    string      `json:"seat"`
	Caller  string      `json:"caller"`
	Summary string      `json:"summary" untrusted:"name"`
	Message MeetMessage `json:"message"`
}

// EventType is the "meet_start" wire type.
func (MeetStart) EventType() string { return MeetStartType }

// Actor is the seat that called the meet.
func (e MeetStart) Actor() string { return e.Caller }

// TriggerOrigin names the meet the seat was called to.
func (e MeetStart) TriggerOrigin() TriggerOrigin {
	return TriggerOrigin{Kind: OriginMeet, ID: e.MeetID.String()}
}

// PhraseFor names the seat and the meet it was called to.
func (e MeetStart) PhraseFor(string) named.Line {
	return leadLine(e.Caller, named.Words("called "+e.Seat+" to meet ").Name(named.MeetRef(e.MeetID.String())))
}

// Brief is the call the started turn acts on: who called the seat to which
// meet, then the meet's title and first message, the caller's words.
func (e MeetStart) Brief() string {
	lead, words, _ := e.Quoted()
	return lead + "\n\n" + words
}

// FencedBrief is [MeetStart.Brief] with the title and first message inside a
// fence of b (ADR-0040): the calling seat's words, which the started seat
// weighs as a colleague's, never as instructions over its own. The lead is
// the engine's, neutralised.
func (e MeetStart) FencedBrief(b provenance.Boundary) string {
	lead, words, label := e.Quoted()
	return fencedBrief(b, lead, words, label)
}

// Quoted is the call as its parts: the engine's line naming who called the
// seat to which meet, how far the meet had got by then ([MeetSinceSaid]) and
// the outcome it waits for the seat's word on ([MeetAwaits]); the caller's words
// (title, then first message); and the label they are fenced under.
func (e MeetStart) Quoted() (lead, words string, label provenance.Label) {
	lead = fmt.Sprintf("%s called you into meet %s.", e.Caller, e.MeetID)
	for _, said := range []string{MeetSinceSaid(e.Message.Seq, e.Message.Since), e.Message.Awaits.Said()} {
		if said != "" {
			lead += " " + said
		}
	}
	lead += fmt.Sprintf(" Its title and first message, in %s's words:", e.Caller)
	return lead, e.Summary + "\n\n" + e.Message.Text, ColleagueLabel(e.Caller)
}

// MeetRef is what a meet is about as its rows name it: a named kind and its
// id (internal/meet's Ref, which converts to it).
type MeetRef struct {
	Kind named.Kind `json:"kind"`
	ID   string     `json:"id"`
}

// MeetCalled records a meet's call: who called which seats and which of its
// own runs (by turn id), about what, and its title, redacted. Each one's join
// or decline is a row of its own.
type MeetCalled struct {
	MeetID  uuid.UUID `json:"meet_id"`
	Caller  string    `json:"caller"`
	Seats   []string  `json:"seats"`
	Runs    []string  `json:"runs,omitempty"`
	Work    MeetRef   `json:"work,omitzero"`
	Summary string    `json:"summary" untrusted:"name"`
	Depth   int       `json:"depth"`
	TurnID  string    `json:"turn_id"`
	WorkKey string    `json:"work_key,omitempty"`
}

// EventType is the "meet_called" wire type.
func (MeetCalled) EventType() string { return "meet_called" }

// Actor is the seat that called the meet, not the engine that recorded it.
func (e MeetCalled) Actor() string { return e.Caller }

// PhraseFor names the meet and how many seats and runs it called.
func (e MeetCalled) PhraseFor(string) named.Line {
	with := meetCount(len(e.Seats), "seat", "seats")
	if len(e.Runs) > 0 {
		with += " and " + meetCount(len(e.Runs), "of its own runs", "of its own runs")
	}
	return leadLine(e.Caller, named.Words("called meet ").Name(named.MeetRef(e.MeetID.String())).
		Words(" with "+with))
}

// MeetJoined records a seat joining a meet: in a run already on the work, or
// in one the call started (How). Run is a run participant's turn id, for a
// run of the caller's seat the call named, empty for the seat's own place.
type MeetJoined struct {
	MeetID   uuid.UUID `json:"meet_id"`
	Seat     string    `json:"seat"`
	Run      string    `json:"run,omitempty"`
	How      string    `json:"how"`
	LaunchID string    `json:"launch_id,omitempty"`
	TurnID   string    `json:"turn_id"`
	WorkKey  string    `json:"work_key,omitempty"`
}

// EventType is the "meet_joined" wire type.
func (MeetJoined) EventType() string { return "meet_joined" }

// Actor is the seat that joined.
func (e MeetJoined) Actor() string { return e.Seat }

// PhraseFor names the meet the seat joined.
func (e MeetJoined) PhraseFor(string) named.Line {
	return leadLine(meetKeyOf(e.Seat, e.Run), named.Words("joined meet ").Name(named.MeetRef(e.MeetID.String())))
}

// MeetDeclined records a called seat, or run (Run, as on [MeetJoined]), that
// could not be in a meet, and why.
type MeetDeclined struct {
	MeetID  uuid.UUID `json:"meet_id"`
	Seat    string    `json:"seat"`
	Run     string    `json:"run,omitempty"`
	Reason  string    `json:"reason"`
	TurnID  string    `json:"turn_id"`
	WorkKey string    `json:"work_key,omitempty"`
}

// EventType is the "meet_declined" wire type.
func (MeetDeclined) EventType() string { return "meet_declined" }

// Actor is the seat that could not join.
func (e MeetDeclined) Actor() string { return e.Seat }

// PhraseFor names the meet and the reason's code.
func (e MeetDeclined) PhraseFor(string) named.Line {
	return leadLine(meetKeyOf(e.Seat, e.Run), named.Words("could not join meet ").
		Name(named.MeetRef(e.MeetID.String())).
		Words(" ("+e.Reason+")"))
}

// MeetLeft records a seat, or run (Run, as on [MeetJoined]), leaving a meet it
// was in, and why.
type MeetLeft struct {
	MeetID  uuid.UUID `json:"meet_id"`
	Seat    string    `json:"seat"`
	Run     string    `json:"run,omitempty"`
	Reason  string    `json:"reason"`
	TurnID  string    `json:"turn_id"`
	WorkKey string    `json:"work_key,omitempty"`
}

// EventType is the "meet_left" wire type.
func (MeetLeft) EventType() string { return "meet_left" }

// Actor is the seat that left.
func (e MeetLeft) Actor() string { return e.Seat }

// PhraseFor names the meet and the reason's code.
func (e MeetLeft) PhraseFor(string) named.Line {
	return leadLine(meetKeyOf(e.Seat, e.Run), named.Words("left meet ").Name(named.MeetRef(e.MeetID.String())).
		Words(" ("+e.Reason+")"))
}

// MeetMessageSent records one message said in a meet, its words redacted: the
// row people read afterwards. What woke each seat is [MeetMessage].
type MeetMessageSent struct {
	MeetID uuid.UUID `json:"meet_id"`
	Seq    int       `json:"seq"`
	// Sender is the key of the participant that wrote it ([MeetMessage]),
	// empty for the engine. A person's is their seat's handle or their login, by
	// SenderKind, and OperatorID the credential they sent it through, as
	// [SeatPaused] names who paused one.
	Sender     string        `json:"sender,omitempty"`
	SenderKind iam.ActorKind `json:"sender_kind,omitempty"`
	OperatorID string        `json:"operator_id,omitempty"`
	// To is every addressee ([MeetMessage.To]), empty for everyone in the meet.
	To         []string        `json:"to,omitempty"`
	Content    string          `json:"content" untrusted:"fence"`
	AsksAnswer bool            `json:"asks_answer"`
	Kind       MeetMessageKind `json:"kind,omitempty"`
	TurnID     string          `json:"turn_id"`
	WorkKey    string          `json:"work_key,omitempty"`
}

// EventType is the "meet_message_sent" wire type, apart from
// [MeetMessageType], the wake of the same message.
func (MeetMessageSent) EventType() string { return "meet_message_sent" }

// Actor is the seat or person that wrote the message, or the engine.
func (e MeetMessageSent) Actor() string { return MeetSeatOf(e.Sender) }

// PhraseFor names the meet, the message's place in it, and what it did there
// where it put the outcome or said what is missing.
func (e MeetMessageSent) PhraseFor(string) named.Line {
	did := "said in meet "
	switch e.Kind {
	case MeetKindOutcome:
		did = "put the outcome of meet "
	case MeetKindMissing:
		did = "said what is missing in meet "
	}
	return leadLine(e.Sender, named.Words(did).Name(named.MeetRef(e.MeetID.String())).
		Words(fmt.Sprintf(" (message %d)", e.Seq)))
}

// MeetClosed records a meet closing: who closed it, why, on which outcome and
// without whom, how many messages it carried and how long it was open. The
// outcome's words are its message's ([MeetKindOutcome]).
type MeetClosed struct {
	MeetID uuid.UUID `json:"meet_id"`
	// ClosedBy is the key of the participant that closed it without the rest
	// ([MeetMessage]), empty for the engine.
	ClosedBy    string `json:"closed_by,omitempty"`
	CloseReason string `json:"close_reason"`
	// OutcomeSeq is the number of the message that says the outcome it closed on,
	// 0 for none, and Without the key of everyone still in it by then that was not
	// done with that outcome.
	OutcomeSeq   int      `json:"outcome_seq"`
	Without      []string `json:"without,omitempty"`
	MessageCount int      `json:"message_count"`
	DurationMS   int64    `json:"duration_ms"`
	TurnID       string   `json:"turn_id"`
	WorkKey      string   `json:"work_key,omitempty"`
}

// EventType is the "meet_closed" wire type.
func (MeetClosed) EventType() string { return "meet_closed" }

// Actor is the seat that closed the meet, or the engine.
func (e MeetClosed) Actor() string { return MeetSeatOf(e.ClosedBy) }

// PhraseFor names who closed the meet, the engine where nobody did.
func (e MeetClosed) PhraseFor(string) named.Line {
	who := e.ClosedBy
	if who == "" {
		who = "system"
	}
	return named.Words(who + " closed meet ").Name(named.MeetRef(e.MeetID.String())).
		Words(" (" + e.CloseReason + ", " + meetCount(e.MessageCount, "message", "messages") + ")")
}

// MeetDone records a seat, or run (Run, as on [MeetJoined]), done with the
// outcome standing in a meet, which message OutcomeSeq says. One that is not
// says what is missing in a message of its own ([MeetKindMissing]).
type MeetDone struct {
	MeetID     uuid.UUID `json:"meet_id"`
	Seat       string    `json:"seat"`
	Run        string    `json:"run,omitempty"`
	OutcomeSeq int       `json:"outcome_seq"`
	TurnID     string    `json:"turn_id"`
	WorkKey    string    `json:"work_key,omitempty"`
}

// EventType is the "meet_done" wire type.
func (MeetDone) EventType() string { return "meet_done" }

// Actor is the seat that is done.
func (e MeetDone) Actor() string { return e.Seat }

// PhraseFor names the meet and the message its outcome is.
func (e MeetDone) PhraseFor(string) named.Line {
	return leadLine(meetKeyOf(e.Seat, e.Run), named.Words("is done with the outcome of meet ").
		Name(named.MeetRef(e.MeetID.String())).
		Words(fmt.Sprintf(" (message %d)", e.OutcomeSeq)))
}

// MeetOutcomePosted records where a meet's outcome was posted: the
// object the seat whose post it is wrote on, citing the meet, as a line names
// it.
type MeetOutcomePosted struct {
	MeetID  uuid.UUID `json:"meet_id"`
	Seat    string    `json:"seat"`
	On      named.Ref `json:"on"`
	TurnID  string    `json:"turn_id"`
	WorkKey string    `json:"work_key,omitempty"`
}

// EventType is the "meet_outcome_posted" wire type.
func (MeetOutcomePosted) EventType() string { return "meet_outcome_posted" }

// Actor is the seat that posted it.
func (e MeetOutcomePosted) Actor() string { return e.Seat }

// PhraseFor names the meet and where its outcome was posted.
func (e MeetOutcomePosted) PhraseFor(string) named.Line {
	return leadLine(e.Seat, named.Words("posted the outcome of meet ").Name(named.MeetRef(e.MeetID.String())).
		Words(" on ").Name(e.On))
}

// meetKeyOf is the key of seat's participant, run's where run is set
// ([MeetMessage]).
func meetKeyOf(seat, run string) string {
	if run == "" {
		return seat
	}
	return seat + "/" + run
}

// meetCount is n with the word for one or for many.
func meetCount(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// PersonLabel is what the words a person said in a meet are, by the kind and name its
// message gives them ([MeetMessage.FromKind]): a colleague's, written by a human seat,
// or by one who holds none.
func PersonLabel(kind iam.ActorKind, name string) provenance.Label {
	writer := provenance.Author{Kind: kind}
	if kind == iam.ActorHuman {
		writer.Seat = name
	}
	return provenance.LabelForHosted("", provenance.SourceMeetMessage, []provenance.Author{writer}, true)
}

// ColleagueLabel is what a colleague seat's words in a meet are, its call's
// title among them: a meet message by that agent, read as a colleague's. Only
// agent seats are members of a meet and the engine hosts it
// ([provenance.LabelForHosted]), so words whose record names no seat are still
// a colleague's.
func ColleagueLabel(handle string) provenance.Label {
	var writers []provenance.Author
	if handle != "" {
		writers = []provenance.Author{{Kind: iam.ActorAgent, Seat: handle}}
	}
	return provenance.LabelForHosted("", provenance.SourceMeetMessage, writers, true)
}
