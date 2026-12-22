package chatlet

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/jsoncarry"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/textcut"
)

// RecordVersion is the record shape THIS BUILD can decode — never the version
// it stamps on what it writes.
//
// A record above it is RETAINED, not skipped (the deferral contract in
// [github.com/crewlet/crewlet/internal/statelog]); a writer stamps the LOWEST
// version that reads it, from [versionedFields] ([Encode]). It moves ONLY with
// the table, to its highest version: statelogtest refuses a build reading a
// version no field introduced, which would drop a newer peer's field.
//
// Versions: 1 every shape; 2 an agent's ask, the seats held back and asked, and
// the asks answered (ADR-0113); 3 [MutationRecord.WorkingFor] (ADR-0109); 4 [OpTake];
// 5 a carrier's pinned grants; 6 a take of [TakenHandedBack];
// 7 a take of [TakenStopped].
const RecordVersion = StoppedVersion

// StoppedVersion is the version from which a take may be of [TakenStopped],
// for [HandedBackVersion]'s reason.
const StoppedVersion = 7

// HandedBackVersion is the version from which a take may be of
// [TakenHandedBack], which replaces a take of [TakenJoined]: an older build
// would refuse it, or keep the joined take that came first.
const HandedBackVersion = 6

// CarrierGrantsVersion is the version from which a record's carrier pins the
// grants its turn held for a seat ([types.WorkingFor.Grants], ADR-0109): an
// older build would keep the carrier without them, and its message would differ.
const CarrierGrantsVersion = 5

// TakeVersion is the version from which a record may be an [OpTake].
const TakeVersion = 4

// WorkingForVersion is the version from which a record carries whom it was
// written for ([MutationRecord.WorkingFor]), which the applier keeps on the
// message a post writes ([Message.WorkingFor]); an older record keeps none.
const WorkingForVersion = 3

// baseRecordVersion is version 1, the base format: what every build there has
// ever been reads, and what a record carrying no versioned field is stamped at.
//
// THE BARRIER AND A REANCHOR'S GENERATION ARE PINNED AT IT FOR EVER, as every
// gate is ([GateRecordVersion]) — never at [RecordVersion], and never left to a
// table that could one day raise them — because of what an older node does
// with a record it cannot read: it retains it. A retained barrier is one more
// deferral row on that node for every linearizable read anybody makes, and a
// node holding a deferral declines to snapshot until it upgrades; a retained
// generation is a transition that node never makes. Neither has anything a
// later version could add to it, and [Encode] refuses either one carrying a
// versioned field ([RecordEnvelope.readByEveryBuild]).
const baseRecordVersion = 1

// versionedFields is every field a chat record has gained since the base
// format, and the version a reader must be at to apply a record carrying it.
//
// A new field on a record, payload or document is a row here, [RecordVersion]
// moved to its version, and a statelogtest candidate record carrying it, on the
// framework's terms ([statelog.VersionedField]). Unreleased is no exemption:
// two builds of one rolling upgrade still disagree about the field.
//
// NONE MAY EVER RIDE AN ERASE OR A PRUNE. Both install a gate
// ([RecordEnvelope.InstallsGate]), so every build reads them for ever and
// [Encode] refuses either carrying a versioned field.
var versionedFields = statelog.RecordFields{
	{Name: "MessagePost.Asks", Since: 2, Op: string(OpPost), Path: []string{"mutation", "asks"}},
	{Name: "Notify.Asks", Since: 2, Path: []string{"notify", "asks"}},
	{Name: "Notify.Held", Since: 2, Path: []string{"notify", "held"}},
	{Name: "Notify.Asked", Since: 2, Path: []string{"notify", "asked"}},
	{Name: "Notify.Answering", Since: 2, Path: []string{"notify", "answering"}},
	{Name: "MutationRecord.WorkingFor", Since: WorkingForVersion, Path: []string{"working_for"}},
	{Name: "RecordEnvelope.Op take", Since: TakeVersion, Path: []string{"op"}, Equals: string(OpTake)},
	{Name: "WorkingFor.Grants", Since: CarrierGrantsVersion, Path: []string{"working_for", "grants"}},
	{Name: "ReceiptTake.As handed_back", Since: HandedBackVersion, Op: string(OpTake),
		Path: []string{"mutation", "as"}, Equals: string(TakenHandedBack)},
	{Name: "ReceiptTake.As stopped", Since: StoppedVersion, Op: string(OpTake),
		Path: []string{"mutation", "as"}, Equals: string(TakenStopped)},
}

// VersionedFields is the table, for the conformance suite.
func VersionedFields() statelog.RecordFields { return slices.Clone(versionedFields) }

// GateRecordVersion is the version every gate-installing record carries, FOR
// EVER.
//
// An eviction whose version this build could not read would be deferred, and a
// deferred gate leaves this node's own gate table empty while it goes on
// applying every record the evicted node appends — with no inverse that
// repairs it. So it is pinned at 1 and never evolves: a field it needs that it
// cannot have is a field that belongs somewhere else. The erase and the prune
// install gates too, by their op, and are held to the same pin by [Encode]
// rather than by a version field of their own.
const GateRecordVersion = 1

// RecordEnvelope decodes at EVERY version, BEFORE V is consulted.
//
// Its EIGHT keys — `v`, `op_id`, `subject`, `op`, `created_at`, `gen`,
// `writer`, `scope` — are RESERVED at the top level of the format for its
// life: a later version may add fields beside them and may never repurpose
// one. It is the same split the event envelope makes between a known header
// and an opaque body, for the same reason — a rolling upgrade puts a record
// this build cannot read on the wire, and dropping it would make every upgrade
// an outage.
type RecordEnvelope struct {
	// V is the record version. Refused for the PAYLOAD when unknown,
	// never for this struct.
	V int `json:"v"`

	// OpID is the operation, in the state log's grammar — a UUIDv7 whose
	// leading bits are the instant it was minted, which is what the
	// publisher reads to decide whether this node's ledger can vouch for
	// a retry (see the head of ids.go): the idempotency key, the
	// Nats-Msg-Id, and the ops table's key. For a post it is also the
	// message's own id. EMPTY on a barrier, deliberately — an op id is what
	// invites a message id, and a duplicate ack is served out of the
	// dedupe window with no quorum round trip at all, which is the one
	// thing a read barrier must never be.
	OpID string `json:"op_id,omitempty"`

	// Subject is the object this record is published on. For channel
	// state it is what the broker arbitrates; for a message it is the
	// ROOM, and it arbitrates nothing — see [KindMessage].
	Subject Subject `json:"subject"`

	// Op is what the record does.
	Op OpKind `json:"op"`

	// CreatedAt is THE AUTHORED INSTANT, the writer's own clock. It rides
	// the record so an operator reading the log can see when a write was
	// decided, and it is NEVER ORDERED ON and never written to a row:
	// every instant this domain stores is the broker's, which is what
	// makes one node's copy of a conversation byte-identical to another's.
	// Empty on a barrier, because nothing renders one.
	//
	// A MESSAGE'S DISPLAYED TIME IS THE BROKER'S TOO, and that is worth
	// stating because it is the field somebody will reach for: two people
	// posting a second apart on nodes whose clocks disagree by a minute
	// would otherwise render out of order against the order the log
	// actually has, and every node would render it differently.
	CreatedAt time.Time `json:"created_at,omitzero"`

	// Gen is the generation. It is what makes an object's version a pure
	// function of the record — (Gen << 40) | the broker's own sequence —
	// so the applier needs no table lookup, no config read and no clock.
	// Present on a barrier too, because a barrier from a previous
	// generation must be refusable.
	Gen uint32 `json:"gen,omitempty"`

	// Writer is the publishing node's id, read by the eviction gate —
	// which runs before any kind rule, on a node that may not be able to
	// decode the payload at all. Empty on a barrier, which writes no rows
	// for a gate to drop.
	Writer string `json:"writer,omitempty"`

	// Scope is the complete set of objects this record's apply may write.
	Scope ScopeSet `json:"scope"`
}

// InstallsGate reports whether this record installs an apply gate.
//
// ANSWERED FROM THE ENVELOPE ALONE, because a node that cannot decode the
// payload must answer it: it turns an unknown version into a STOP rather than
// a deferral.
//
// An eviction is a gate by its KIND; an ERASE and a PRUNE by their OP, on an
// ordinary channel subject. Both DELETE message rows, and a deferred deletion
// leaves a node serving what every other node removed, with no inverse that
// repairs it.
func (e RecordEnvelope) InstallsGate() bool {
	return e.Subject.Kind.InstallsGate() || e.Op == OpErase || e.Op == OpPrune
}

// readByEveryBuild reports a record every build there will ever be must read:
// a gate ([RecordEnvelope.InstallsGate]), the read index's barrier, the trim's
// trimmed record and a reanchor's generation.
//
// Each is pinned at [baseRecordVersion] because of what an older node does with
// a record it cannot read. A deferred gate leaves its gate table empty while it
// applies every record the gate governs, with no inverse that repairs it; a
// retained barrier is one more deferral row for every linearizable read; a
// retained trimmed record keeps every anchor it names; a retained generation is
// a transition never made. So none may carry a versioned field, and [Encode]
// refuses one that does.
func (e RecordEnvelope) readByEveryBuild() bool {
	return e.InstallsGate() || e.Op == OpBarrier || e.Op == OpTrimmed ||
		e.Op == OpGeneration
}

// MutationRecord is one committed mutation: the envelope plus everything a
// build at this version may read.
type MutationRecord struct {
	RecordEnvelope

	// Expect is the sequence this mutation was decided against.
	// PROVENANCE ONLY — the broker is what enforced it, and nothing reads
	// this to decide anything. Absent on every record that carries no
	// expectation, which is every message.
	Expect uint64 `json:"expect,omitempty"`

	// Mutation is the typed payload for (Subject.Kind, Op), left as OPAQUE
	// BYTES when the version is above this build's.
	Mutation json.RawMessage `json:"mutation,omitempty"`

	Actor      string     `json:"actor,omitempty"`
	ActorKind  AuthorKind `json:"actor_kind,omitempty"`
	OperatorID string     `json:"operator_id,omitempty"`
	TurnID     string     `json:"turn_id,omitempty"`
	Chain      []string   `json:"chain,omitempty"`

	// WorkingFor is whom an [AuthorAgent] record that routes to somebody
	// ([Notify.Recipients]) was written for (ADR-0109): whoever the turn that
	// wrote it worked for, composed from that turn's own bound ceiling. Absent
	// on every other record, including one that routes to nobody and an erase
	// or prune (no versioned field may ride those). The turn the record wakes
	// works for them (notify.FirstPartyWriter), never for the writing seat,
	// which holds every app. KEPT ON THE MESSAGE A POST WRITES
	// ([Message.WorkingFor], [WorkingForVersion]); the turn-start thread read
	// takes it ([Reader.TurnThread]). An older build retains a record carrying
	// it rather than waking a seat for the writing agent.
	WorkingFor *types.WorkingFor `json:"working_for,omitempty"`

	// Notify is the routing snapshot, and NIL is what "wakes nobody" means.
	//
	// A NIL POINTER RATHER THAN A quiet FLAG, so the wake filter is a question
	// about the record's own shape, not a boolean a writer can forget to set.
	// A quiet record is otherwise ordered and applied like a loud one.
	//
	// A SYSTEM NARRATION (somebody joined, a prune) IS WHY: a flag on the
	// payload is read after a version-gated decode, by which point a newer
	// build's record has already been filed as routable.
	Notify *Notify `json:"notify,omitempty"`

	// Extra carries fields a newer build wrote, so a record round-trips
	// losslessly through a node that cannot interpret them.
	Extra map[string]json.RawMessage `json:"-"`
}

// What is NOT in the envelope, deliberately: the BROKER'S instant.
//
// The effective instant every duration is measured against derives from the
// broker's own store timestamp, which the replication loop stamps onto the
// record before calling the applier. A writer must not be able to author it,
// and a field a writer could set is a field a writer could lie about — so it
// reaches the applier as an argument rather than as a key in the format.
// Stated here so nobody "completes" the envelope by adding it.

// Reason is WHY somebody was woken by a message.
//
// It is the wire vocabulary and nothing else: the arithmetic that decides
// which reason a recipient gets is ONE function set in recipients.go, called
// by the write path's decide AND by the parser, so the two can never disagree
// about what a record means.
type Reason string

// The thirteen reasons.
//
// `reply` and `reply_to_own_root` are one event split in two, and the split is
// the whole point of the vocabulary: a reply in a thread you merely take part
// in is news, while a reply to the thread YOU STARTED is a question put back
// to you. Collapsing them would make every busy thread oblige every past
// speaker to answer again.
//
// `collective_request` and `collective` are the same split for `@channel`, on
// the AUTHOR rather than the thread: a person who addresses the whole room is
// asking it something, while an agent that does is telling it something.
const (
	// ReasonDM is a message in a conversation that exists only between
	// these parties. Nothing addresses it more directly than that.
	ReasonDM Reason = "dm"

	// ReasonMention is a message that named this handle.
	ReasonMention Reason = "mention"

	// ReasonReplyToOwnRoot is a reply in a thread this recipient started.
	ReasonReplyToOwnRoot Reason = "reply_to_own_root"

	// ReasonCollectiveRequest is a PERSON'S `@channel`: the message asked
	// the whole room, so every seat it reached owes an answer for its own
	// role (what it knows, what it will do, or that it has nothing to add).
	//
	// A REASON OF ITS OWN rather than [ReasonCollective] read with the author:
	// whether a wake obliges an answer is a property of the reason
	// ([Reason.Addressed]) that the delivery gate, the prompt and the working
	// indicator read through one rule, and an author input would be one only
	// this domain could supply.
	ReasonCollectiveRequest Reason = "collective_request"

	// ReasonAnswerer is a person posting in a named room (public, private or
	// a unit's), naming no seat, where routing reached nobody else: the room's
	// ANSWERER is woken to reply. A message naming a seat the company has was
	// addressed to it and has no answerer. A unit's room is answered by its
	// lead; any other by its most senior agent member ([Roster.Senior]).
	//
	// IT ARISES ONLY IN THE ABSENCE OF EVERY OTHER REASON, which puts it last
	// among the addressed ones though it obliges as much as a mention: it
	// answers "a person spoke to this room and nobody was listening".
	ReasonAnswerer Reason = "answerer"

	// ReasonAnswer is a message answering a question this recipient asked
	// its author (an open receipt the author holds). It wakes whatever else
	// the message is and obliges nothing (ADR-0113).
	ReasonAnswer Reason = "answer"

	// ReasonNamed is an AGENT'S message that names this recipient and asks
	// nothing ([Routing.Asks]). An earlier build woke it under this reason;
	// this one names nobody under it, so the mention is a reference
	// (ADR-0113), and it stays valid for the records already written.
	ReasonNamed Reason = "named"

	// ReasonOwing is a reply in a thread where this recipient was asked
	// something and has not answered yet, and ReasonAwaiting one where it
	// asked something not yet answered: a stake in the thread, which any
	// reply by somebody else wakes (ADR-0113).
	ReasonOwing    Reason = "owing"
	ReasonAwaiting Reason = "awaiting"

	// ReasonReply is a reply in a thread this recipient takes part in.
	ReasonReply Reason = "reply"

	// ReasonCollective is an AGENT'S `@channel`: the message addressed the
	// room rather than anybody in it, and it is news to every seat it
	// reached.
	ReasonCollective Reason = "collective"

	// ReasonFollow is a thread this recipient follows.
	ReasonFollow Reason = "follow"

	// ReasonFollowAll is a room this recipient follows in full, which the
	// engine sets for a unit's own agent seats in that unit's room.
	ReasonFollowAll Reason = "follow_all"
)

// Reasons are the thirteen, IN PRECEDENCE ORDER: a recipient appears once, under
// the first of these that applies to them.
//
// The five [Reason.Addressed] ones come first, since an obligation outranks an
// FYI (a test asserts it). Within each half, WHAT THIS MESSAGE DID TO YOU
// OUTRANKS THE ROLE YOU HOLD (the tracker's routing precedence): a reply
// outranks a collective address, and following is a standing arrangement.
// recipients.go walks this slice; nothing else computes a precedence.
var Reasons = []Reason{
	ReasonDM, ReasonMention, ReasonReplyToOwnRoot, ReasonCollectiveRequest,
	ReasonAnswerer, ReasonAnswer, ReasonNamed, ReasonReply,
	ReasonCollective, ReasonFollow, ReasonFollowAll, ReasonOwing, ReasonAwaiting,
}

// Valid reports whether a reason off the wire is one this build knows.
func (r Reason) Valid() bool { return slices.Contains(Reasons, r) }

// Addressed reports whether being woken for this reason OBLIGES A REPLY.
//
// FIVE, A CLOSED SET: a direct conversation, a mention, a reply to the thread
// you started, a person's `@channel`, and the room's answerer: somebody
// speaking TO this recipient. The other eight would be false obligations (an
// answer closes a question; the rest are news or standing arrangements), and a
// seat treating them as addressed answers every remark in every room it
// follows.
//
// The delivery gate, the prompt and the working indicator all read this,
// through [github.com/crewlet/crewlet/internal/notify.AddressRule].
func (r Reason) Addressed() bool {
	switch r {
	case ReasonDM, ReasonMention, ReasonReplyToOwnRoot, ReasonCollectiveRequest,
		ReasonAnswerer:
		return true
	}
	return false
}

// Stake reports a wake for the recipient's own stake in the thread or an
// answer to it: the message reached it without asking it anything.
func (r Reason) Stake() bool {
	return r == ReasonOwing || r == ReasonAwaiting || r == ReasonAnswer
}

// Recipient is one seat this message wakes, and why.
//
// THE REASON RIDES THE RECORD beside the handle rather than being recomputed
// downstream, because the parser that fans a wake out may run on a node whose
// applier has not reached the change: recomputing would route from stale rows,
// or block the feed until it had caught up.
type Recipient struct {
	Handle string `json:"h"`
	Reason Reason `json:"r"`
}

// Notify is the routing snapshot a wake is derived from, copied at write time
// so the node that wins a feed message routes without reading anything.
//
// EVERYTHING A NOTIFICATION IS BUILT FROM IS HERE, and that is the contract
// rather than a convenience: the feed relays the RECORD, and the node that
// wins that message may be one whose applier has not reached the post — so a
// parser that read a message row instead would route from a room it has not
// seen, or stall the feed until it had.
type Notify struct {
	// MessageID is what a recipient opens. A wake with no message id
	// reaches nobody at all — there is nothing to open.
	MessageID string `json:"message_id"`

	// ChannelID, ChannelName and ChannelKind are the room, so a card
	// renders and a filter runs without a lookup. The NAME is empty for a
	// direct conversation, which has none.
	ChannelID   string `json:"channel_id"`
	ChannelName string `json:"channel_name,omitempty"`
	ChannelKind Kind   `json:"channel_kind"`

	// ThreadRoot is the message this one replies to, empty on a root post.
	// It is what tells a thread reply from a room post at the moment of
	// routing rather than after a read.
	ThreadRoot string `json:"thread_root,omitempty"`

	Author     string     `json:"author"`
	AuthorKind AuthorKind `json:"author_kind"`

	// Excerpt is at most [MaxExcerpt] bytes of what a card should show,
	// cut rune-safely by [Excerpt].
	Excerpt string `json:"excerpt,omitempty"`

	// Mentions are the handles the body named, carried beside the
	// recipients rather than folded into them: a mention of somebody who
	// is not a member of the room wakes nobody, and a card that showed
	// only the woken would render the message as though it had never
	// named them.
	Mentions []string `json:"mentions,omitempty"`

	// Answerer is the seat a [ReasonAnswerer] resolves to, RESOLVED AT
	// WRITE TIME inside the decide: the unit's lead for a unit's room, the
	// most senior agent member for any other named room, and empty where
	// the room has none or the author is not a person.
	//
	// ON THE RECORD rather than looked up by the parser, because both
	// answers are facts about the EPOCH and the instant: who leads a unit
	// and who ranks highest in the chart change with the org chart, and who
	// is in a room changes with its membership. A parser resolving it later
	// would route a message posted under one chart, to one room, to
	// whoever answers under the next.
	Answerer string `json:"answerer,omitempty"`

	// Recipients is the resolved wake set, each under its strongest
	// reason, computed once at write time so the feed never has to
	// subtract and can never forget to. At most [MaxRecipients].
	Recipients []Recipient `json:"recipients,omitempty"`

	// Asks is the author's statement that an AGENT'S message asks
	// something of the seats it reaches ([Routing.Asks]); false on a
	// person's message, which always does.
	Asks bool `json:"asks,omitempty"`

	// Held are the seats the quiet rule kept this message from waking, which
	// the parser reports (ADR-0113). At most [MaxRecipients].
	Held []Recipient `json:"held,omitempty"`

	// Asked are the seats an AGENT'S asking message asked, each given a
	// receipt so its answer wakes the author. At most [MaxRecipients] +
	// [MaxMentions].
	Asked []string `json:"asked,omitempty"`

	// Answering are the top-level asks in a named room this top-level post
	// answers, which the applier marks answered. At most
	// [MaxThreadParticipants].
	Answering []string `json:"answering,omitempty"`

	// WakesTruncated says the routing reached fewer seats than the
	// message named, because a collective address exceeded
	// [MaxCollectiveRecipients].
	//
	// ON THE RECORD rather than inferred from a count, because the count
	// that would reveal it is the size of the set BEFORE the cap and the
	// record deliberately does not carry that set. A room that cannot see
	// this reads a partial broadcast as a complete one.
	WakesTruncated bool `json:"wakes_truncated,omitempty"`
}

// Excerpt is the ONE spelling of how a body becomes a card's preview.
//
// [textcut.Within] rather than [textcut.Ellipsis], because [MaxExcerpt] is a
// CEILING [Notify.Validate] enforces: a marker appended outside the budget
// would turn every long message into a refused write rather than a marked one.
func Excerpt(body string) string { return textcut.Within(body, MaxExcerpt) }

// Asking reports whether the message asks something of the seats it reaches,
// as the quiet rule reads it ([Routing.silent]): a person's always does, an
// agent's only where it said so ([Notify.Asks]).
func (n *Notify) Asking() bool { return n.AuthorKind != AuthorAgent || n.Asks }

// Validate refuses a notification that would render wrong or cost the fleet
// more than it was meant to.
//
// The caps are checked at the publish boundary because the record is where the
// cost lives: a snapshot is replicated to every node and held for the stream's
// whole retention window, so an unbounded collection is bytes every member
// stores for a year. It is a REFUSAL rather than a trim: a trim would publish a
// notification that silently told fewer people than the writer named.
func (n *Notify) Validate() error {
	if n == nil {
		return nil
	}
	if n.MessageID == "" {
		return invalid("notify.message_id", "a wake names no message, so there "+
			"is nothing for a recipient to open")
	}
	if n.ChannelID == "" {
		return invalid("notify.channel_id", "a wake names no room, so nothing "+
			"can render where it was said")
	}
	if !n.ChannelKind.Valid() {
		return invalid("notify.channel_kind", "%q is not a channel kind this "+
			"build serves — the kind decides how a card renders and whether a "+
			"reason is addressed, so an unknown one is a wake nothing can "+
			"present", n.ChannelKind)
	}
	if !n.AuthorKind.Valid() {
		return invalid("notify.author_kind", "%q is not an author kind this "+
			"build serves", n.AuthorKind)
	}
	if len(n.Excerpt) > MaxExcerpt {
		return invalid("notify.excerpt", "a notification excerpt is %d bytes "+
			"against a %d cap — build it with chatlet.Excerpt, which cuts inside "+
			"the budget on a rune boundary", len(n.Excerpt), MaxExcerpt)
	}
	if len(n.Mentions) > MaxMentions {
		return invalid("notify.mentions", "a notification names %d mentions "+
			"and the maximum is %d", len(n.Mentions), MaxMentions)
	}
	if len(n.Recipients) > MaxRecipients {
		return invalid("notify.recipients", "a notification wakes %d seats and "+
			"the maximum is %d — the arms are disjoint reasons over the same "+
			"people, so a set this size is a routing that stopped deduplicating",
			len(n.Recipients), MaxRecipients)
	}
	if len(n.Held) > MaxRecipients {
		return invalid("notify.held", "a notification holds %d seats back and "+
			"the maximum is %d", len(n.Held), MaxRecipients)
	}
	if len(n.Answering) > MaxThreadParticipants {
		return invalid("notify.answering", "a notification answers %d asks and the "+
			"maximum is %d", len(n.Answering), MaxThreadParticipants)
	}
	if len(n.Asked) > MaxRecipients+MaxMentions {
		return invalid("notify.asked", "a notification asks %d seats and the "+
			"maximum is %d", len(n.Asked), MaxRecipients+MaxMentions)
	}
	for _, r := range n.Recipients {
		if r.Handle == "" {
			return invalid("notify.recipients", "a recipient names no handle, "+
				"so the wake reaches nobody while counting against the cap")
		}
		if !r.Reason.Valid() {
			return invalid("notify.recipients", "%q is not a wake reason this "+
				"build knows — the reason decides whether %s owes an answer, "+
				"and an unknown one has no answer to that question",
				r.Reason, r.Handle)
		}
	}
	return nil
}

// ErrFutureVersion reports a record a newer build wrote.
//
// It carries the SUBJECT because the caller is the applier's deferral arm,
// which has to file the record under something — and a version error with no
// subject is a record that can only be dropped.
type ErrFutureVersion struct {
	Got     int
	Want    int
	Subject Subject
}

func (e *ErrFutureVersion) Error() string {
	return fmt.Sprintf("chatlet: the record on %s is version %d and this build "+
		"reads %d — it is RETAINED at its position rather than skipped, and "+
		"reprocessed by a build that knows the shape", e.Subject, e.Got, e.Want)
}

// DecodeEnvelope is the FIRST pass, and it never fails on version.
//
// Every branch that makes an un-decodable record survivable turns on something
// here: the subject it is filed under, the scope a writer probes for, the kind
// and op a gate reads, and the version that decides whether there is a second
// pass at all. A record that failed to decode AT ALL yields no position, no
// kind, no subject and no scope, so the only thing that could ever be done
// with it is to drop it.
func DecodeEnvelope(payload []byte) (RecordEnvelope, error) {
	var env RecordEnvelope
	if err := json.Unmarshal(payload, &env); err != nil {
		return RecordEnvelope{}, fmt.Errorf("chatlet: decode the record "+
			"envelope: %w", err)
	}
	if env.V <= 0 {
		return RecordEnvelope{}, fmt.Errorf("chatlet: a record carries version "+
			"%d — every record states its version, and one that does not "+
			"cannot be told apart from a newer build's", env.V)
	}
	if err := env.Subject.Validate(); err != nil {
		return RecordEnvelope{}, err
	}
	return env, nil
}

// Decode is the SECOND pass, and it is the one that may refuse on version.
//
// It returns the envelope alongside the error whenever the envelope itself
// decoded, because that is precisely the case the applier retains: the caller
// needs the subject, the scope and the kind of a record it cannot read.
func Decode(payload []byte) (MutationRecord, error) {
	env, err := DecodeEnvelope(payload)
	if err != nil {
		return MutationRecord{}, err
	}
	if env.V > RecordVersion {
		return MutationRecord{RecordEnvelope: env}, &ErrFutureVersion{
			Got: env.V, Want: RecordVersion, Subject: env.Subject,
		}
	}
	var rec MutationRecord
	extra, err := jsoncarry.Decode(payload, &rec, recordFields)
	if err != nil {
		return MutationRecord{RecordEnvelope: env}, fmt.Errorf("chatlet: decode "+
			"the record on %s: %w", env.Subject, err)
	}
	rec.Extra = extra
	return rec, nil
}

// Encode renders a record, carrying back whatever a newer build wrote, and
// stamps it with the lowest version that reads it.
//
// LOSSLESS IN BOTH DIRECTIONS: a republished record (the reanchor path) keeps
// what this build could not read. It uses [jsoncarry.Encode], not a second
// merge: a carried field LOSES to a known one, and two implementations of that
// rule let a stale carried copy undo the write that set it.
//
// A ZERO VERSION IS "STAMP IT" at [versionedFields]' minimum over the bytes. A
// set version is kept (a relay its writer's, a barrier and a generation their
// pinned [baseRecordVersion]) and refused when below what the record carries; a
// [RecordEnvelope.readByEveryBuild] record is refused with any versioned field.
func Encode(rec MutationRecord) ([]byte, error) { return encodeWith(rec, versionedFields) }

// encodeWith is [Encode] under a named field table — the seam the stamping
// rule is tested through, since this domain's own table is empty and a
// stand-in can name a field on any op.
func encodeWith(rec MutationRecord, fields statelog.RecordFields) ([]byte, error) {
	stamp := rec.V == 0
	if stamp {
		rec.V = baseRecordVersion
	}
	data, err := jsoncarry.Encode(rec, rec.Extra)
	if err != nil {
		return nil, fmt.Errorf("chatlet: encode the record on %s: %w",
			rec.Subject, err)
	}
	minimum, err := fields.Minimum(string(rec.Op), data)
	if err != nil {
		return nil, fmt.Errorf("chatlet: stamp the record on %s: %w", rec.Subject, err)
	}
	switch {
	case rec.readByEveryBuild() && minimum > baseRecordVersion:
		return nil, fmt.Errorf("chatlet: the %s record on %s must be readable by "+
			"every build for ever — an older node defers a gate, and retains a "+
			"barrier or a generation, that it cannot read — and it carries %s, "+
			"so a field it needs belongs somewhere else", rec.Op, rec.Subject,
			strings.Join(fields.Carried(string(rec.Op), data), ", "))
	case rec.V >= minimum:
	case stamp:
		rec.V = minimum
		if data, err = jsoncarry.Encode(rec, rec.Extra); err != nil {
			return nil, fmt.Errorf("chatlet: encode the record on %s: %w",
				rec.Subject, err)
		}
	default:
		return nil, fmt.Errorf("chatlet: the %s record on %s is stamped version %d "+
			"and carries %s — a build reading %d would decode it, drop what it has "+
			"no field for and apply the rest; leave the version unset and the "+
			"encoder stamps the lowest one that reads it", rec.Op, rec.Subject,
			rec.V, strings.Join(fields.Carried(string(rec.Op), data), ", "), rec.V)
	}
	return data, nil
}

// recordFields is every top-level name this build writes.
//
// READ OFF THE STRUCT'S OWN TAGS ([jsoncarry.Names]) rather than typed again:
// a name missing here is decoded into the struct AND carried as unknown — so
// the next encode writes the stale carried copy back over what the caller set
// — and a list kept by hand beside a zero value's marshalling is what misses
// the omitempty ones, which a zero value does not marshal.
var recordFields = jsoncarry.Names(MutationRecord{})
