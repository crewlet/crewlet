package types

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/named"
	"github.com/crewlet/crewlet/internal/provenance"
)

// Messages reaching the org from outside it, and the bookkeeping around what
// the engine did with them: what got merged, what got skipped, what was already
// worked.

func init() {
	events.Register[ExternalNotification]()
	events.Register[TurnTriggerSkipped]()
	events.Register[NotificationsCoalesced]()
	events.Register[NotificationSkipped]()
	events.Register[WakeHeld]()
}

// WakeHeld records a notice an agent seat was told and not woken by: its notice
// row is written and no turn starts (ADR-0113). The turn ledger counts it per
// seat and day as the wake's `held` disposition, under [WakeOf]'s key.
type WakeHeld struct {
	Agent              string        `json:"agent_id"`
	AgentHandle        string        `json:"agent_handle"`
	NotificationSource string        `json:"notification_source"`
	Origin             TriggerOrigin `json:"origin"`
}

// EventType is the "wake_held" wire type.
func (WakeHeld) EventType() string { return "wake_held" }

// AgentID is the seat that was told and not woken.
func (e WakeHeld) AgentID() string { return e.Agent }

// Wake is the held notice's key in the turn ledger, as a turn's wake is keyed.
func (e WakeHeld) Wake() string {
	return WakeOf(Trigger{Type: ExternalNotification{}.EventType(), Origin: e.Origin})
}

// Summary names the seat and what it was told.
func (e WakeHeld) Summary() string {
	return lead(e.AgentHandle, "was told and not woken ("+e.Wake()+")")
}

// NotificationWriter is who wrote the record a FIRST-PARTY notification
// announces (a change on Worklet, Doclet or Gitlet, or a message on Chatlet),
// as that record names them, and whom an agent wrote it for.
//
// STATED BY THE PRODUCER, because nothing downstream can resolve it. A vendor
// sender is an id in its own namespace that the party registry maps to a seat;
// a first-party actor is a seat's handle, a credential's login or a node's name
// (iam.ActorFor), told apart by the record's actor kind, never the spelling.
// Read as vendor ids none resolved, so a colleague's comment woke a stranger's
// turn. Nil on every vendor's notification and on an older build's.
type NotificationWriter struct {
	// Kind is how the writer acted: a seat (`agent`), a person as the seat
	// they hold (`human`), a credential acting as no seat (`operator`), or
	// the engine itself (`system`).
	Kind iam.ActorKind `json:"kind"`

	// Seat is the writer's seat handle, for a seat's write and a person's,
	// and empty for the other two kinds.
	Seat string `json:"seat"`

	// Login is a credential's login, for a write by a credential acting as no
	// seat (`operator`) — `token:<id>` for a Tier A token, the directory
	// machine's login otherwise — and empty for the other three kinds. A
	// LOGIN, NEVER A TOKEN'S VALUE: it names the credential a turn the write
	// woke is worked for (ADR-0109), which the node running it resolves again.
	Login string `json:"login,omitempty"`

	// Apps are the apps that credential used when the node that took its
	// write resolved it (iam.ActorApps), and empty for the other kinds. The
	// turn the write wakes uses no app outside them, nor outside what the
	// running node resolves the login to now (ADR-0109): Tier A is per node,
	// so the running node's answer alone would let a token one node narrowed
	// act on another node's wider grants. An operator writer carrying none —
	// an older build's — is worked for as a stranger.
	Apps []iam.Grant `json:"apps,omitempty"`

	// WorkingFor is whom an AGENT'S write was made for (ADR-0109): whoever the
	// turn that wrote it worked for, as its record carries it
	// (MutationRecord.WorkingFor, Gitlet's ChangeRouting.WorkingFor), else nil.
	// THE ENGINE'S WRITER carries it where what it tells of is somebody's: an
	// item, as its pickup reads it (internal/worklet's toldFor), an earlier act
	// made for somebody (internal/gitlet's writerOf), an outsider's email. Nil
	// for a person's and a credential's. The woken turn works for them, never for
	// the writing seat (which holds every app) nor the seat the engine's record
	// wakes; the partition splits on it (notify.KeyOf). An older notify parser
	// cannot read the record carrying it, so it defers the wake to a newer node
	// (internal/notify's Deferral).
	WorkingFor *WorkingFor `json:"working_for,omitempty"`
}

// CoalescedMessage is one constituent inbound message inside a coalesced
// notification.
//
// When several same-conversation notifications are merged into one trigger, the
// merged ExternalNotification keeps each original here in chronological order —
// full fidelity for the turn's interactions (each sender in the order they
// spoke, each salient body), while the rendering decisions (which text a later
// one replaces, digest layout) live in the merged Body.
type CoalescedMessage struct {
	Sender string `json:"sender"`
	// Body is this constituent's SALIENT body: the raw inbound message, with no
	// prompt scaffolding.
	Body      string    `json:"body"`
	Timestamp time.Time `json:"timestamp"`
	// SourceEventType is the integration's own name for what happened.
	SourceEventType string `json:"source_event_type"`
	// Metadata is the constituent's full notification metadata, so per-message
	// sender identity (Slack user id, Jira account id, …) stays extractable
	// after the merge.
	Metadata map[string]string `json:"metadata,omitempty"`
	// Addressed is this constituent's OWN "somebody is waiting on this
	// seat" flag, carried per message for the same reason the recon flag
	// is: the merged event's flat flag is an any() across constituents, so
	// without this copy a worker reasoning per message could not tell the
	// one direct mention in a burst from the four broadcasts around it.
	Addressed bool `json:"addressed,omitempty"`

	// Writer is this constituent's own writer, on a first-party source
	// ([NotificationWriter]): five comments merged into one trigger can be
	// five people, and the merged event's flat Writer is the latest's alone.
	Writer *NotificationWriter `json:"writer,omitempty"`
	// SentFor is this constituent's own ([ExternalNotification.SentFor]).
	SentFor *WorkingFor `json:"sent_for,omitempty"`
	// Origin is this constituent's OWN origin ([ExternalNotification.Origin]):
	// the message it was, under the reason it reached the seat. The merged
	// event's flat Origin is the latest constituent's, so without this copy
	// the turn a burst woke could be found from its last message alone.
	Origin TriggerOrigin `json:"origin,omitzero"`
}

// ExternalNotification is an inbound notification from an external system, and
// the most common thing that wakes an agent.
type ExternalNotification struct {
	NotificationSource string `json:"notification_source"`
	SourceEventType    string `json:"source_event_type"`
	Agent              string `json:"agent_id"`
	// Sender is the one id of whoever caused it, in its source's namespace
	// (notify.CausedBy): an account, or the actor a first-party record names.
	// What an app calls them is a label in Metadata (notify.ActorNameField).
	Sender string `json:"sender"`
	// SenderName is the name the company knows them by (a seat's name on the
	// chart), resolved where the wake is built, and empty for anybody it
	// doesn't know. A first-party Sender is a seat's handle, which is no name
	// to title a turn with.
	SenderName string `json:"sender_name,omitempty"`
	Subject    string `json:"subject"`
	// SubjectRefs is what Subject names (package named), set by the
	// engine's own domain that wrote the subject; a vendor's is nil.
	SubjectRefs []named.Ref `json:"subject_refs,omitempty"`
	// Body is the ENRICHED trigger prompt: the notification builder front-loads
	// its own scaffolding (for chat, the triage guidance and the seat's
	// identity) before the actual message.
	Body string `json:"body"`
	// FenceBoundary is the token Body's foreign text was fenced under when the
	// delivery built it (internal/provenance): minted for this wake alone,
	// because a prompt is built where a delivery is routed, before the turn
	// that will read it exists. The turn re-keys every such fence onto its own
	// token and neutralises everything around them, so a message that spells
	// a closer reads as what somebody said. Empty on a wake no delivery built,
	// whose Body holds no fence a reader can vouch for — it is neutralised
	// whole.
	FenceBoundary string `json:"fence_boundary,omitempty"`
	// SalientBody is the raw inbound message, stripped of that scaffolding.
	//
	// A pointer because nil and "" are different facts and the turn's ask
	// acts on the difference. nil means "this producer emitted no distinct raw
	// message" (an extension event, or a producer that does not set it) and
	// readers fall back to Body. An empty string means the producer set a
	// salient body and it was genuinely empty, so readers must NOT fall back
	// to the scaffolding-laden Body — a filter keyed on a prefix of that never
	// sees a message at all, only boilerplate identical on every turn.
	SalientBody *string           `json:"salient_body"`
	Metadata    map[string]string `json:"metadata,omitempty"`
	// SubjectIsLabel is true when Subject is the SURFACE's name for the
	// event — "Slack message", the same on every message — rather than
	// part of what was sent, as the source's own [notify.Prompt] says.
	// The turn's ask leaves such a subject out and keeps every other.
	//
	// Absent is a subject that is content, so a source that never sets it
	// keeps every subject in the turn's ask.
	SubjectIsLabel bool `json:"subject_is_label,omitempty"`
	// SubjectFromOutside is true, on a surface of the engine's own, when Subject is a title
	// that an agent wrote last at work that came with an outsider's words
	// ([WorkingFor.OutsidersWords]), whoever's change this announces: as a colleague assigns
	// it, it is not theirs. A vendor's title is nobody's in particular without it.
	SubjectFromOutside bool `json:"subject_from_outside,omitempty"` //wiregate:absent-is-false an older build says of no title that it is

	// Addressed is true when somebody is waiting on this seat for an
	// answer — a direct message, a personal mention, an assignment —
	// as the source's own [notify.Prompt] reads its routing.
	//
	// The turn engine derives the turn's delivery obligation from it: an
	// addressed turn may not end in silence. ABSENT MEANS UNADDRESSED, the
	// safe default: the freedom to stay silent rather than an obligation
	// to post.
	Addressed bool `json:"addressed,omitempty"`

	// Owes is the CHAT this turn must post on before it is done, when that is
	// not the notification's own source: the company's, by the name its
	// posting tools deliver to, from the answer to a decision whose asker said
	// it would report the outcome there. The turn engine raises the delivery
	// obligation on it rather than on NotificationSource, so a turn woken by
	// the tracker is held open until a chat tool has run rather than being
	// closed out by a comment on the item.
	//
	// Empty, and omitted, on every notification that owes no other
	// surface: absent decodes as nothing owed, like Addressed.
	Owes string `json:"owes,omitempty"`

	// Comment is set, by the source's own parser, where the notification is a
	// comment or a message its actor has just written: the salient body is
	// their words and all of what happened. NIL IS EVERYTHING ELSE, a source
	// that declares nothing among it: an issue closed, a verdict, somebody
	// else's edit. A declared one is handed to a run already working on it as
	// its writer's words (ADR-3065).
	Comment *NotificationComment `json:"comment,omitempty"`

	// Happened is what happened, as the source's own parser states it for this
	// recipient, where that is more than words somebody wrote: a check that
	// failed, an issue closed, a review. The turn's prompt opens on it and a
	// run already working on it is told it, so each source says it once. NEVER
	// SET BESIDE COMMENT. An event with neither runs as a turn of its own.
	Happened *NotificationEvent `json:"happened,omitempty"`

	// Writer is who wrote the record a first-party notification announces
	// ([NotificationWriter]), and nil on a vendor's. On a coalesced event it
	// is the latest constituent's, as Sender is, and each constituent keeps
	// its own in Messages.
	Writer *NotificationWriter `json:"writer,omitempty"`
	// SentFor is, on a VENDOR's notification that an agent of the company caused at work
	// that came with an outsider's words, that agent's work with them ([WithWords]): the
	// vendor says nothing of it, so the delivery asked which runs the agent had
	// (internal/notify's Options.WordsBetween). On one that NAMES NOBODY who caused it, it is
	// the work of the agent that is woken, with words that can't be told, in a company with
	// email. Nil for an agent's work without such words, and for whatever a person or an
	// account the company doesn't know caused.
	SentFor *WorkingFor `json:"sent_for,omitempty"`
	// Origin is what this notification is about and why it reached its
	// seat ([TriggerOrigin]): a first-party source states it (a chat
	// message and its routing reason, a work item and the tracker's
	// reason), and a vendor's notification leaves it zero. It is what
	// files the turn the notification wakes under the object a person
	// holds, so "which turn did my message start" has an answer.
	Origin TriggerOrigin `json:"origin,omitzero"`

	// Messages are the constituents when this event is a COALESCED trigger.
	//
	// Empty — the overwhelmingly common case — means a plain single-webhook
	// notification and the flat Sender/SalientBody/Metadata fields are the
	// message. Non-empty means Body is a digest and the flat fields mirror the
	// LATEST constituent; workers iterate this list so every sender in the
	// merged conversation is observed, not just the last one.
	Messages []CoalescedMessage `json:"messages,omitempty"`
}

// NotificationComment is a comment as its source declares it
// ([ExternalNotification.Comment]).
type NotificationComment struct {
	// On is the part of its item the comment was written on, as the source
	// names it: a file and line, a passage it quotes. Empty for a comment on
	// the item as a whole. NOT ITS WRITER'S WORDS: whoever named the file chose
	// them, so a reader is shown it apart from the comment.
	On string `json:"on,omitempty" untrusted:"name"`

	// Unplaced says the comment is, or may be, on one part of its item and the
	// source does not name it, so its reader is told to look.
	Unplaced bool `json:"unplaced,omitempty"` //wiregate:absent-is-false its place is named, or it is on the whole item
}

// NotificationEvent is what happened, as its source states it
// ([ExternalNotification.Happened]).
type NotificationEvent struct {
	// Did is the engine's sentence. NOTHING SOMEBODY ELSE CHOSE IS IN IT, a
	// name or a reference included: it is read outside every fence.
	Did string `json:"did"`

	// Facts are what it is about, one to a line: the item, a failed check's
	// name, where its log is.
	Facts []NotificationFact `json:"facts,omitempty"`

	// Left counts the facts [MaxFactsRunes] had no room for.
	Left int `json:"left,omitempty"` //wiregate:absent-is-zero every fact it states is in Facts

	// Commit is the whole id of the commit a failed check ran on, empty for any
	// other event: the run whose box made it is the one it is about, unless it
	// happened in another run's own conversation.
	Commit string `json:"commit,omitempty"`
}

// MaxFactRunes bounds a [NotificationFact]'s value: past any link to a log a
// host makes.
const MaxFactRunes = 512

// MaxFactsRunes bounds an event's facts together, labels included: a run is
// handed them sealed in one item of 8 KiB (sandbox.MaxWakeItemBytes), which this
// many fit with room for who did it, six bytes to a character JSON escapes and a
// third more for the seal's encoding.
const MaxFactsRunes = 700

// NotificationFact is one thing an event names, under the engine's own label.
type NotificationFact struct {
	Label string `json:"label"`
	Value string `json:"value" untrusted:"name"`

	// Unplaced is [NotificationComment.Unplaced] of the place that Value is, for a
	// comment that is told as an event. Value is empty where its source names no place.
	Unplaced bool `json:"unplaced,omitempty"` //wiregate:absent-is-false its place is named, or it is no place
}

// Blank reports whether f names nothing, and is left out.
func (f NotificationFact) Blank() bool { return !f.Unplaced && strings.TrimSpace(f.Value) == "" }

// Said is f's value as a prompt states it, which stands outside every fence: in quotes
// and on one line ([provenance.Quoted]), since somebody else chose it, defused under b,
// its reader's fence token. "unnamed" where nothing of it is left to show, and for a
// place its source leaves open, that it is, in the engine's words.
//
// THE ONE WAY A FACT IS WRITTEN, for the turn an event starts and for a run at work
// that it reaches: a value that stood bare for one of them would read as the engine's.
func (f NotificationFact) Said(b provenance.Boundary) string {
	value := provenance.Quoted(b, f.Value, MaxFactRunes)
	switch {
	case !f.Unplaced:
		return cmp.Or(value, "unnamed")
	case value == "":
		return "one part of it, which the event doesn't name. Its thread shows which"
	}
	return value + ", on one part of that, which the event doesn't name. Its thread shows which"
}

// EventType is the "external_notification" wire type.
func (ExternalNotification) EventType() string { return "external_notification" }

// AgentID is the seat the notification was routed to. It is the chain's last
// resort here, since Actor already answers with whoever caused it.
func (e ExternalNotification) AgentID() string { return e.Agent }

// Integration is the system the message came from, and the string the dashboard
// builds its branded badge out of.
func (e ExternalNotification) Integration() string { return e.NotificationSource }

// TriggerOrigin is what the notification is about ([Originated]).
func (e ExternalNotification) TriggerOrigin() TriggerOrigin { return e.Origin }

// TriggerOrigins is every object a COALESCED notification took in, oldest
// first and each once ([Gathered]), or nil for a notification of one message.
func (e ExternalNotification) TriggerOrigins() []TriggerOrigin {
	if len(e.Messages) == 0 {
		return nil
	}
	var out []TriggerOrigin
	for _, m := range e.Messages {
		if !m.Origin.IsZero() && !slices.Contains(out, m.Origin) {
			out = append(out, m.Origin)
		}
	}
	return out
}

// IntegrationSender is the id of whoever caused it ([ExternalNotification.Sender]).
func (e ExternalNotification) IntegrationSender() string { return e.Sender }

// IntegrationEventType is the integration's own name for what happened —
// "message", "issue_commented" — not one of this catalogue's type strings.
func (e ExternalNotification) IntegrationEventType() string { return e.SourceEventType }

// Actor is the id of whoever caused it.
//
// The event carries no role, so without this the chain would report the actor
// of an inbound comment as "notification_service.desk" — a machine name
// sitting in a column of human ones, directly beside the branded badge already
// built from the same string. Empty when the integration named no sender, which
// defers to the rest of the chain rather than replacing a value with nothing.
func (e ExternalNotification) Actor() string { return e.Sender }

// Brief is the ask: the enriched trigger prompt the notification builder
// assembled, which is the message plus the triage guidance wrapped around it.
//
// Body rather than SalientBody, because the scaffolding is not noise here —
// it is the integration prompt that tells the agent how to read this surface.
// The salient half is what the turn's ASK and its interactions want (see
// engine.salientBody), and the two readers wanting different halves is
// exactly why both fields exist.
func (e ExternalNotification) Brief() string { return e.Body }

// PhraseFor leads with the sender and subject, and names what the subject
// names. The integration is surfaced by the dashboard as a badge built from
// NotificationSource, so repeating the source name here would say it twice.
//
// The sender by the name the company knows them by, where the wake carries one
// ([ExternalNotification.SenderName]): a first-party Sender is a handle.
func (e ExternalNotification) PhraseFor(string) named.Line {
	sender := cmp.Or(e.SenderName, e.Sender)
	head := "Notification"
	switch {
	case len(e.Messages) > 0:
		head = fmt.Sprintf("%d messages", len(e.Messages))
		if sender != "" {
			head += " from " + sender
		}
	case sender != "":
		head = "Message from " + sender
	}
	if e.Subject != "" {
		return named.Words(head + ": ").Then(named.Line{Text: e.Subject, Refs: e.SubjectRefs})
	}
	return named.Words(head)
}

// TurnTriggerSkipped records a trigger that was NOT worked because a previous
// turn already did it — the narrow window where a turn finished, its outbound
// effects shipped, and the owning node died before the delivery was acked.
//
// It exists because the alternative is invisibility. Without it a skipped
// trigger shows no turn on the dashboard, no error in the logs, and nothing
// anywhere distinguishes "the agent never answered" from "the agent already
// answered, on a node that has since died" — the same observation and opposite
// problems.
type TurnTriggerSkipped struct {
	AgentHandle string `json:"agent_handle"`
	Agent       string `json:"agent_id"`
	TriggerID   string `json:"trigger_id"`
	TriggerType string `json:"trigger_type"`
	Reason      string `json:"reason"`
	// Disposition is what the turn ledger counts the wake as, under Wake, its
	// key there; empty on a skip the ledger does not count.
	Disposition WakeDisposition `json:"disposition,omitempty"`
	Wake        string          `json:"wake,omitempty"`
}

// EventType is the "turn_trigger_skipped" wire type.
func (TurnTriggerSkipped) EventType() string { return "turn_trigger_skipped" }

// AgentID is the seat that did NOT run a turn for this trigger.
func (e TurnTriggerSkipped) AgentID() string { return e.Agent }

// Summary fills in both blanks it can have. A skip whose type or reason went
// unstated is the case an operator most needs to read, so neither is allowed to
// render as a gap in the sentence.
func (e TurnTriggerSkipped) Summary() string {
	kind := e.TriggerType
	if kind == "" {
		kind = "event"
	}
	reason := e.Reason
	if reason == "" {
		reason = "unspecified"
	}
	return "trigger " + kind + " skipped for " + e.AgentHandle + " (" + reason + ")"
}

// NotificationsCoalesced is the observability counterpart of a merged
// ExternalNotification: operators watch this stream to see when and how hard
// inbox batching kicks in — a busy agent draining a thread's backlog as one
// turn, or a linger window absorbing a webhook burst.
type NotificationsCoalesced struct {
	AgentHandle string `json:"agent_handle"`

	// PartitionKey is the inbox PARTITION that merged, the batch, not the
	// conversation it belongs to ("N deliveries became one turn"). Spelled as
	// notify.PartitionField spells it on a wake's envelope.
	//
	// NOT `conversation_key`, the conversation IDENTITY on every event that
	// spells it: one promoted tag would mean identity or partition by which row
	// a filter matched, and they differ exactly where it matters (a direct
	// message's identity is the bare channel, its partition can be a thread).
	// AND NEVER BOTH SPELLINGS: store.ExtractTags promotes by WIRE KEY ALONE,
	// type-blind on purpose so a newer node's unknown type is still indexed, so
	// both keys would tag a partition as `conversation_key`.
	PartitionKey       string `json:"partition_key"`
	NotificationSource string `json:"notification_source"`
	// Count is the number of constituent notifications; FirstAt and LastAt
	// bound the span they arrived in (ISO 8601).
	Count   int    `json:"count"`
	FirstAt string `json:"first_at"`
	LastAt  string `json:"last_at"`
}

// EventType is the "notifications_coalesced" wire type.
func (NotificationsCoalesced) EventType() string { return "notifications_coalesced" }

// Integration is the system whose notifications were merged.
func (e NotificationsCoalesced) Integration() string { return e.NotificationSource }

// IntegrationSender is always empty: a merge spans constituents that may come
// from several senders, so naming one would misattribute the rest.
func (e NotificationsCoalesced) IntegrationSender() string { return "" }

// IntegrationEventType is always empty: the merge is the engine's own doing,
// not something the integration reported.
func (e NotificationsCoalesced) IntegrationEventType() string { return "" }

// Summary names the partition key, which is what the coalescing keyed on —
// without it two merges for the same seat are indistinguishable.
func (e NotificationsCoalesced) Summary() string {
	return fmt.Sprintf("%d notifications coalesced for %s (%s)",
		e.Count, e.AgentHandle, e.PartitionKey)
}

// NotificationSkipped records a notification dropped, with the reason.
//
// Reason is exactly one of the reasons internal/notify declares
// (notify.SkipReason) and never anything more, so a reader tells which gate
// dropped a delivery by comparing it whole. What that gate said about THIS
// delivery — the parser's error, for a payload its parser refused — is
// Detail, kept apart because appended to the reason it left text no exact
// comparison could match.
type NotificationSkipped struct {
	Handle             string `json:"handle"`
	Reason             string `json:"reason"`
	Detail             string `json:"detail,omitempty"`
	NotificationSource string `json:"notification_source"`
}

// EventType is the "notification_skipped" wire type.
func (NotificationSkipped) EventType() string { return "notification_skipped" }

// Integration is the system whose notification was dropped.
func (e NotificationSkipped) Integration() string { return e.NotificationSource }

// IntegrationSender is always empty: a drop is decided before a sender is
// resolved, so this event never learns one.
func (e NotificationSkipped) IntegrationSender() string { return "" }

// IntegrationEventType is always empty, for the same reason as
// IntegrationSender.
func (e NotificationSkipped) IntegrationEventType() string { return "" }

// Summary always states the reason, and the detail after it when there is
// one. A dropped notification with no explanation is indistinguishable from
// one that never arrived.
func (e NotificationSkipped) Summary() string {
	why := e.Reason
	if e.Detail != "" {
		why += ": " + e.Detail
	}
	if e.Handle != "" {
		return "Skipped for " + e.Handle + ": " + why
	}
	return "Skipped: " + why
}
