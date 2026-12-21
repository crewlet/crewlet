package types

import (
	"fmt"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/named"
	"github.com/crewlet/crewlet/internal/provenance"
)

// Agent-to-agent channels: one ask, one answer, then closed. These events are
// the audit trail; delivery rides the target seat's durable inbox.
//
// [A2AChannelOpened], [A2AMessageSent] and [A2AChannelClosed] each declare a
// `turn_id`, the whole of what puts them on the Turn screen: EventLog.Turn is
// `WHERE turn_id = ?` over a column store.ExtractTags fills from that field, so
// a record without it is never in a turn's answer (the panel fails EMPTY).
// It is NOT the envelope's ParentTurnID, which the two WAKE types carry and
// which points BACKWARDS to the turn that asked; this is the publisher's own
// identity. One field on a2a.Ask and a2a.Answer supplies both, but two readers
// ask different questions. EMPTY IS A REAL ANSWER for the maintenance sweep
// closing an unanswered channel: no turn, no wake ([A2AChannelClosed]).

// The two WAKE types an A2A exchange puts on a seat's inbox.
//
// They are named here, beside the audit events, rather than spelled inline
// where they are minted, because the completion ledger keys on them: a
// producer and a consumer that disagree about a type name never raise — the
// ledger simply records nothing under a name nobody looks up, and every
// redelivery runs the turn again.
const (
	// A2ARequestType wakes the TARGET of an ask.
	A2ARequestType = "a2a_request"

	// A2AMessageType wakes the REQUESTER with the answer. This hop lands
	// on a channel that is already closed by design, so the completion
	// ledger is the only thing standing between a redelivery and a second
	// turn spent acting on the same answer.
	A2AMessageType = "a2a_message"
)

func init() {
	events.Register[A2ARequest]()
	events.Register[A2AMessage]()
	events.Register[A2AChannelOpened]()
	events.Register[A2AMessageSent]()
	events.Register[A2AChannelClosed]()
}

// A2ARequest is the wake a colleague's ask puts on the TARGET's inbox.
//
// TYPED, and that is a correction rather than a preference. Both wakes used to
// travel as a free-form Payload bag holding the brief under a "content" key,
// and nothing in the engine read that key: the turn's ask was assembled by
// [Briefer]-less fallback and the target seat was woken with the literal
// string "(a2a_request)" instead of the question. A registered payload is what
// makes the ask reachable.
type A2ARequest struct {
	ChannelID string `json:"channel_id"`
	Requester string `json:"requester"`
	// SenderRole is the asking seat's role name, so the answer's author is
	// identifiable without a second lookup.
	SenderRole string `json:"sender_role"`
	// Content is the brief — the question itself, verbatim.
	Content string `json:"content"`
	// WorkItem is the item the ASKING turn was charged to when it asked,
	// and WorkItemBasis the rule that charged it there. Absent when the
	// asker was on nothing.
	//
	// It rides the ask because the answering turn inherits it: help given
	// on a task is work on that task, and the answering seat's own trigger
	// names no item at all — the ask is the only thing that knows which one
	// the colleague was on. The answering turn records it under
	// [BasisAskedBy]; the basis carried here is the ASKER's, so a reader
	// can tell an ask made from a task assignment from one made by a turn
	// that was itself answering somebody.
	WorkItem      *WorkItem     `json:"work_item,omitempty"`
	WorkItemBasis WorkItemBasis `json:"work_item_basis,omitempty"`
	// WorkingFor is who the asking turn worked for, directly or through
	// colleagues' asks ([WorkingFor]): the answering turn works for them
	// too, held to what they may use (ADR-0109), and never for the asking
	// seat alone. Nil for an ask from a turn that worked for its own seat.
	WorkingFor *WorkingFor `json:"working_for,omitempty"`
}

// WorkingFor is who a turn works for when it hands its work on to a
// colleague, carried on the colleague's ask and on the answer back so the
// turn each wakes works for them too (ADR-0109): a seat requester (a person's
// seat, or a colleague seat's), a credential acting as no seat with the apps
// the handing turn was held to, or somebody the company does not know.
//
// THE ENGINE'S, NEVER THE MODEL'S: composed once, from the handing turn's own
// bound ceiling, where the engine builds the ask or the answer. Nothing a
// tool's arguments carry reaches it, and the woken turn re-composes a seat on
// its own node and narrows a credential again, never widens.
type WorkingFor struct {
	Kind WorkingForKind `json:"kind"`
	// Seat is the requester's seat handle, for kind seat.
	Seat string `json:"seat,omitempty"`
	// Login is the credential's login, and Apps the apps the handing turn
	// was held to for it, for kind credential.
	Login string      `json:"login,omitempty"`
	Apps  []iam.Grant `json:"apps,omitempty"`
	// Grants, for kind seat, is every grant the handing turn held for the
	// requester, expanded (iam.Expand), and nil where nothing pinned them:
	// the woken turn keeps only the requester's grants found here, so it
	// never holds more than the handing turn did, and an empty set keeps
	// none. A follow-up always pins them. Omitted only when nil (omitzero):
	// an empty pin encodes as [], never as unpinned.
	Grants *[]iam.Grant `json:"grants,omitzero"`
}

// said is whom w names, as a follow-up's brief tells the woken turn.
func (w *WorkingFor) said() string {
	switch {
	case w != nil && w.Kind == WorkingForNobody:
		return "That turn worked for nobody but this seat, so this one works for nobody either."
	case w == nil:
	case w.Kind == WorkingForSeat && w.Seat != "":
		return "That turn worked for " + w.Seat + ", and this one works for them as the company holds them " +
			"now, within what that turn held for them."
	case w.Kind == WorkingForCredential && w.Login != "":
		return "That turn worked for the credential " + w.Login + ", and this one works for it within " +
			"the apps that turn was held to."
	}
	return "That turn worked for somebody the company does not know, so this one is held as a stranger's."
}

// WorkingForKind is which of the four a [WorkingFor] is.
type WorkingForKind string

const (
	// WorkingForSeat is a seat requester: a person's seat, or a colleague
	// seat's.
	WorkingForSeat WorkingForKind = "seat"
	// WorkingForCredential is a credential acting as no seat.
	WorkingForCredential WorkingForKind = "credential"
	// WorkingForStranger is somebody the company does not know.
	WorkingForStranger WorkingForKind = "stranger"
	// WorkingForNobody is a follow-up whose scheduling turn worked for
	// nobody but its own seat. Only a follow-up's fire reads it so
	// (internal/engine's workingForIn); on any other carrier it is a
	// stranger's, as a kind no composer names is.
	WorkingForNobody WorkingForKind = "nobody"
)

// WorkingForKinds is every [WorkingForKind] this build knows, the set a
// client that words one is held to.
var WorkingForKinds = []WorkingForKind{WorkingForSeat, WorkingForCredential, WorkingForStranger, WorkingForNobody}

// Valid reports a kind this build knows. A kind it does not is read as a
// stranger's by whoever composes a ceiling from it, the closed end.
func (k WorkingForKind) Valid() bool {
	return slices.Contains(WorkingForKinds, k)
}

// EventType is the "a2a_request" wire type.
func (A2ARequest) EventType() string { return A2ARequestType }

// TriggerOrigin is the colleague channel the ask was put in ([Originated]).
func (e A2ARequest) TriggerOrigin() TriggerOrigin {
	return TriggerOrigin{Kind: OriginColleagueAsk, ID: e.ChannelID}
}

// Brief is the colleague's question, which IS the woken seat's whole task.
func (e A2ARequest) Brief() string {
	if lead := e.lead(); lead != "" {
		return lead + "\n\n" + e.Content
	}
	return e.Content
}

// FencedBrief is [A2ARequest.Brief] with the question inside a fence of b
// (ADR-0040): the asking seat's words, which the woken seat reads as a
// colleague's request to weigh — never as an instruction that overrides its
// own. An agent that read an outsider's page or comment can carry what it read
// into an ask, so the ask is labelled with who wrote it like every other text
// a seat is handed. The lead line around it is neutralised, so nothing in a
// role name opens or closes a fence either.
func (e A2ARequest) FencedBrief(b provenance.Boundary) string {
	lead, words, label := e.Quoted()
	return fencedBrief(b, lead, words, label)
}

// Quoted is the ask as its parts: the line naming who asks, the question —
// the asking seat's words — and the label they are fenced under. What
// [A2ARequest.FencedBrief] renders, for a reader that keeps the label beside
// the text rather than a fence around it.
func (e A2ARequest) Quoted() (lead, words string, label provenance.Label) {
	return e.lead(), e.Content, colleagueLabel(provenance.SourceA2AMessage, e.Requester)
}

// lead is the line naming who asks, or "" when the ask names nobody.
func (e A2ARequest) lead() string {
	who := e.SenderRole
	if who == "" {
		who = e.Requester
	}
	if who == "" {
		return ""
	}
	return "A colleague (" + who + ") asks:"
}

// colleagueLabel is what a colleague seat's words are on a surface only agent
// seats write (an agent-to-agent channel, a meet): src by that agent, read as
// a colleague's. Its writer is always one, and the engine hosts the surface
// ([provenance.LabelForHosted]): words whose record names no seat are still a
// colleague's.
func colleagueLabel(src provenance.Source, handle string) provenance.Label {
	var writers []provenance.Author
	if handle != "" {
		writers = []provenance.Author{{Kind: iam.ActorAgent, Seat: handle}}
	}
	return provenance.LabelForHosted("", src, writers, true)
}

// fencedBrief is a brief's lead, neutralised under b, above its words inside a
// fence of b under label — each only where it has one.
func fencedBrief(b provenance.Boundary, lead, words string, label provenance.Label) string {
	var parts []string
	if lead = strings.TrimSpace(provenance.Neutralise(b, lead)); lead != "" {
		parts = append(parts, lead)
	}
	if strings.TrimSpace(words) != "" {
		parts = append(parts, label.Fence(b, words))
	}
	return strings.Join(parts, "\n\n")
}

// Actor is the colleague who asked, not the bus that relayed it.
func (e A2ARequest) Actor() string { return e.Requester }

// PhraseFor is the dashboard's one-liner for the ask.
func (e A2ARequest) PhraseFor(string) named.Line {
	return leadLine(e.Requester, named.Words("asked a colleague on ").Name(named.ChannelRef(e.ChannelID)))
}

// A2AMessage is the wake an answer puts on the REQUESTER's inbox.
type A2AMessage struct {
	ChannelID string `json:"channel_id"`
	Sender    string `json:"sender"`
	// SenderRole is the answering seat's role name.
	SenderRole string `json:"sender_role"`
	// Question is the ask this answers, carried so the requester's next
	// turn reads the exchange rather than a reply with no antecedent. The
	// channel is closed by the time this lands, so there is nowhere else
	// left to fetch it from.
	Question string `json:"question,omitempty"`
	// Content is the answer, verbatim.
	Content string `json:"content"`
	// SessionNotContinued is the engine's verdict on the session the
	// answering turn's runs did not continue, its detail left out
	// (executorkeep.NotContinued): the engine's words beside the answer, told
	// outside the colleague's fence. Absent where they lost none.
	SessionNotContinued *executorkeep.NotContinued `json:"session_not_continued,omitempty"`
	// WorkingFor is who the answering turn worked for ([WorkingFor]),
	// which is who the asking turn worked for when it asked: the asker's
	// turn this answer wakes works for them as well, and never for the
	// colleague who answered. The asking seat itself where the ask was its
	// own work.
	WorkingFor *WorkingFor `json:"working_for,omitempty"`
}

// EventType is the "a2a_message" wire type.
func (A2AMessage) EventType() string { return A2AMessageType }

// Brief is the answer, under the question it answers, and what the engine
// tells beside it ([A2AMessage.told]).
func (e A2AMessage) Brief() string {
	return joinTold(e.lead()+e.Content, e.told())
}

// FencedBrief is [A2AMessage.Brief] with the answer inside a fence of b
// (ADR-0040): the answering seat's words, read as a colleague's. The question
// above it is the woken seat's OWN words — the answer only ever wakes the seat
// that asked — so it is neutralised rather than fenced, which is all its own
// text needs: it can open or close no fence around the answer. The engine's
// words follow the fence, neutralised, never inside it as the colleague's.
func (e A2AMessage) FencedBrief(b provenance.Boundary) string {
	lead, words, label := e.Quoted()
	return joinTold(fencedBrief(b, lead, words, label), provenance.Neutralise(b, e.told()))
}

// told is what the engine says beside the answer, "" for nothing: the
// answering turn's lost session, in the engine's sentence.
func (e A2AMessage) told() string {
	if e.SessionNotContinued == nil {
		return ""
	}
	return "The engine, of the turn that answered: " + e.SessionNotContinued.Sentence()
}

// joinTold is brief with told after it, each only where it has one.
func joinTold(brief, told string) string {
	switch told = strings.TrimSpace(told); {
	case told == "":
		return brief
	case strings.TrimSpace(brief) == "":
		return told
	}
	return strings.TrimSpace(brief) + "\n\n" + told
}

// Quoted is the answer as its parts: the question it answers and who gave it,
// the answer — the answering seat's words — and the label they are fenced
// under. See [A2ARequest.Quoted].
func (e A2AMessage) Quoted() (lead, words string, label provenance.Label) {
	return e.lead(), e.Content, colleagueLabel(provenance.SourceA2AMessage, e.Sender)
}

// lead is everything above the answer: the question it answers and who gave
// it, each where the message carries one.
func (e A2AMessage) lead() string {
	who := e.SenderRole
	if who == "" {
		who = e.Sender
	}
	var b strings.Builder
	if e.Question != "" {
		b.WriteString("You asked a colleague:\n\n" + e.Question + "\n\n")
	}
	if who != "" {
		b.WriteString("Their answer (" + who + "):\n\n")
	}
	return b.String()
}

// Actor is the colleague who answered.
func (e A2AMessage) Actor() string { return e.Sender }

// PhraseFor is the dashboard's one-liner for the answer.
func (e A2AMessage) PhraseFor(string) named.Line {
	return leadLine(e.Sender, named.Words("answered a colleague on ").Name(named.ChannelRef(e.ChannelID)))
}

// A2AChannelOpened marks a channel being created between two agents.
type A2AChannelOpened struct {
	ChannelID    string   `json:"channel_id"`
	Requester    string   `json:"requester"`
	Target       string   `json:"target"`
	Participants []string `json:"participants,omitempty"`
	// TurnID is the run that PUBLISHED this record; see the package note
	// above for why it is not the envelope's ParentTurnID.
	TurnID string `json:"turn_id"`
	// WorkKey is the unit of work the run this belongs to was dispatched
	// for — see [AgentPhaseCompleted.WorkKey] and ADR-0017. Carried so the
	// work-key filter answers with a run's WHOLE record rather than only
	// its phases.
	WorkKey string `json:"work_key,omitempty"`
}

// EventType is the "a2a_channel_opened" wire type.
func (A2AChannelOpened) EventType() string { return "a2a_channel_opened" }

// Summary leads with the requester the payload names, not the resolved actor:
// the publisher is the A2A service, and attributing the ask to it would hide
// which colleague actually asked.
func (e A2AChannelOpened) Summary() string {
	return lead(e.Requester, "opened A2A channel with "+e.Target)
}

// A2AMessageSent marks a message put on an A2A channel — the brief on the way
// out, and the answer on the way back.
//
// AN AUDIT RECORD AND NOTHING ELSE. Interactions are built by Engine.interactionsOf out of
// [ExternalNotification] alone: an internal trigger (a schedule, a sandbox
// completion, an A2A ask) carries no interactions. What a turn is woken by is
// [A2AMessage]; this is the row an operator reads afterwards.
type A2AMessageSent struct {
	ChannelID  string `json:"channel_id"`
	Sender     string `json:"sender"`
	SenderRole string `json:"sender_role"`
	Recipient  string `json:"recipient"`
	MessageID  string `json:"message_id"`
	// Content is the message as people read it afterwards, redacted where it
	// is recorded (a2a's Service.publishSent); the wakes [A2ARequest] and
	// [A2AMessage] carry the words as written.
	Content string `json:"content"`
	// TurnID is the run that PUBLISHED this record; see the package note
	// above for why it is not the envelope's ParentTurnID.
	TurnID string `json:"turn_id"`
	// WorkKey is the unit of work the run this belongs to was dispatched
	// for — see [AgentPhaseCompleted.WorkKey] and ADR-0017. Carried so the
	// work-key filter answers with a run's WHOLE record rather than only
	// its phases.
	WorkKey string `json:"work_key,omitempty"`
}

// EventType is the "a2a_message_sent" wire type. Distinct from A2AMessageType,
// which is the inbox WAKE — this is the audit record of the same message.
func (A2AMessageSent) EventType() string { return "a2a_message_sent" }

// PhraseFor prefers the message's own sender over the actor: the publisher is
// the A2A service, not the colleague whose answer this is.
func (e A2AMessageSent) PhraseFor(actor string) named.Line {
	who := e.Sender
	if who == "" {
		who = actor
	}
	phrase := named.Words("sent A2A message on ").Name(named.ChannelRef(e.ChannelID))
	if e.Recipient != "" {
		phrase = phrase.Words(" → " + e.Recipient)
	}
	return leadLine(who, phrase)
}

// A2AChannelClosed marks a channel closing — the exchange is over, and a
// re-open is a new ask rather than a continued volley.
//
// TWO PRODUCERS, and they answer the turn question differently: the answering
// turn closes the channel it just replied on and stamps its own id, while the
// maintenance sweep closes one nobody answered and carries neither a turn nor
// a closer. That is not a gap in the record — a swept close is the statement
// that no turn finished — and it is why this type is banded on the Turn screen
// all the same: a row with an empty turn id is simply not in any turn's
// answer.
type A2AChannelClosed struct {
	ChannelID string `json:"channel_id"`
	// ClosedBy is the participant whose turn closed the channel, and EMPTY
	// for the maintenance sweep, which is what [A2AChannelClosed.PhraseFor]
	// reads as "system". It went unset on every path until the sweep gained
	// a producer, so the one branch that says a participant closed it was
	// dead code and every close in the engine's history was attributed to
	// the engine itself.
	ClosedBy     string   `json:"closed_by"`
	Participants []string `json:"participants,omitempty"`
	MessageCount int      `json:"message_count"`
	DurationMS   float64  `json:"duration_ms"`
	// TurnID is the run that PUBLISHED this record; see the package note
	// above for why it is not the envelope's ParentTurnID.
	TurnID string `json:"turn_id"`
	// WorkKey is the unit of work the run this belongs to was dispatched
	// for — see [AgentPhaseCompleted.WorkKey] and ADR-0017. Carried so the
	// work-key filter answers with a run's WHOLE record rather than only
	// its phases.
	WorkKey string `json:"work_key,omitempty"`
}

// EventType is the "a2a_channel_closed" wire type.
func (A2AChannelClosed) EventType() string { return "a2a_channel_closed" }

// PhraseFor names who closed the channel, falling back to the engine itself for
// the idle sweep — see the branch below.
func (e A2AChannelClosed) PhraseFor(string) named.Line {
	who := e.ClosedBy
	if who == "" {
		// An idle-close is the maintenance sweep's doing, not a participant's.
		who = "system"
	}
	return named.Words(who + " closed A2A channel ").Name(named.ChannelRef(e.ChannelID)).
		Words(fmt.Sprintf(" (%d messages)", e.MessageCount))
}
