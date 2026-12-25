package assistantdomain

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/jsoncarry"
	"github.com/crewlet/crewlet/internal/statelog"
)

// versionedFields is every field an assistant record has gained since the base
// format, which is every one this build reads. Adding one is a row here and a
// conformance candidate that carries it. A NEW OP OR SCOPE IS A VALUE of a key
// records carried already, so its row names the key AND the value.
var versionedFields = statelog.RecordFields{
	{Name: "RecordEnvelope.Op conversation_summarized", Path: []string{"op"},
		Equals: string(OpConversationSummarized)},
	{Name: "RecordEnvelope.Op conversation_planned", Path: []string{"op"},
		Equals: string(OpConversationPlanned)},
	{Name: "ProposalCreated.Scope browser", Path: []string{"mutation", "scope"},
		Equals: string(wire.ScopeBrowser)},
	{Name: "TurnOpened.Browser", Op: string(OpTurnOpened), Path: []string{"mutation", "browser"}},
	{Name: "MessageRecorded.Outside", Op: string(OpMessageRecorded),
		Path: []string{"mutation", "outside"}},
	{Name: "TurnOpened.Asked", Op: string(OpTurnOpened), Path: []string{"mutation", "asked"}},
	{Name: "TurnOpened.Incarnation", Op: string(OpTurnOpened),
		Path: []string{"mutation", "incarnation"}},
	{Name: "TurnResumed.Incarnation", Op: string(OpTurnResumed),
		Path: []string{"mutation", "incarnation"}},
	statelog.GatesField(string(OpGeneration)),
	statelog.RowsField(string(OpGeneration)),
}

// OpKind is what a record does.
type OpKind string

// The ops an assistant record can carry.
const (
	// OpConversationCreated makes a conversation. Create-only on its own
	// subject.
	OpConversationCreated OpKind = "conversation_created"

	// OpConversationTitled sets a conversation's title.
	OpConversationTitled OpKind = "conversation_titled"

	// OpConversationSummarized sets a conversation's summary of its earlier messages.
	OpConversationSummarized OpKind = "conversation_summarized"

	// OpConversationPlanned sets where the person took the conversation's
	// setup plans.
	OpConversationPlanned OpKind = "conversation_planned"

	// OpConversationPurged removes a conversation and everything in it for
	// good, and INSTALLS A GATE by its op: its subject is an ordinary
	// conversation.
	OpConversationPurged OpKind = "conversation_purged"

	// OpConversationAuditRead records an administrator's compliance read
	// (decision D06), beside the conversation so its owner sees it.
	// Additive: two reads never contend.
	OpConversationAuditRead OpKind = "conversation_audit_read"

	// OpFileStored records a file kept for a conversation (an attachment),
	// ON THE CONVERSATION'S SUBJECT: an
	// attachment exists before its turn. Additive under an id the caller
	// mints: a duplicate publish writes one row; two uploads never contend.
	OpFileStored OpKind = "file_stored"

	// OpTurnOpened opens a turn, ON THE CONVERSATION'S SUBJECT, so two
	// openings in one conversation contend and one wins: one running or
	// parked turn per conversation.
	OpTurnOpened OpKind = "turn_opened"

	// OpTurnParked parks a running turn on a proposal, with the loop's
	// conversation sealed beside it.
	OpTurnParked OpKind = "turn_parked"

	// OpTurnResumed hands a parked turn to a runner again.
	OpTurnResumed OpKind = "turn_resumed"

	// OpTurnClosed ends a turn in a final state and drops what it parked.
	OpTurnClosed OpKind = "turn_closed"

	// OpMessageRecorded, OpStepRecorded and OpCardRecorded record what the
	// person sent and was shown. Additive: their ids are derived from the
	// turn, so a duplicate publish writes the same row.
	OpMessageRecorded OpKind = "message_recorded"
	OpStepRecorded    OpKind = "step_recorded"
	OpCardRecorded    OpKind = "card_recorded"

	// OpProposalCreated makes a proposal. Create-only on its own subject.
	OpProposalCreated OpKind = "proposal_created"

	// The proposal's moves, each arbitrated on the proposal's subject and
	// conditioned on the state it was decided from ([ProposalMove]).
	OpProposalApproved  OpKind = "proposal_approved"
	OpProposalExecuting OpKind = "proposal_executing"
	OpProposalDeclined  OpKind = "proposal_declined"
	OpProposalExpired   OpKind = "proposal_expired"
	OpProposalStale     OpKind = "proposal_stale"
	OpProposalApplying  OpKind = "proposal_applying"
	OpProposalSettled   OpKind = "proposal_settled"
	OpProposalUnknown   OpKind = "proposal_unknown"
	OpProposalRetried   OpKind = "proposal_retried"

	// OpOwnerErased removes every conversation a person owns, for good, and
	// INSTALLS A GATE by its op: nothing is created for them afterwards.
	OpOwnerErased OpKind = "owner_erased"

	// OpEviction is a node's eviction from this log, or its readmission.
	OpEviction OpKind = "eviction"

	// OpGeneration is a reanchor's record.
	OpGeneration OpKind = "generation"

	// OpBarrier is the read index's payload-free append.
	OpBarrier OpKind = "barrier"

	// OpTrimmed is the trim's payload-free record that removes the anchors
	// below a floor (ADR-0080).
	OpTrimmed OpKind = "trimmed"
)

// OpKinds are every op, in the order they are documented.
var OpKinds = []OpKind{
	OpConversationCreated, OpConversationTitled, OpConversationSummarized, OpConversationPlanned,
	OpConversationPurged,
	OpConversationAuditRead, OpFileStored, OpTurnOpened, OpTurnParked, OpTurnResumed, OpTurnClosed,
	OpMessageRecorded, OpStepRecorded, OpCardRecorded, OpProposalCreated,
	OpProposalApproved, OpProposalExecuting, OpProposalDeclined, OpProposalExpired,
	OpProposalStale, OpProposalApplying, OpProposalSettled, OpProposalUnknown,
	OpProposalRetried, OpOwnerErased, OpEviction, OpGeneration, OpBarrier, OpTrimmed,
}

// Valid reports whether an op off the wire is one this build knows.
func (o OpKind) Valid() bool { return slices.Contains(OpKinds, o) }

// installsGate reports an op that installs a gate on an ordinary subject.
func (o OpKind) installsGate() bool { return o == OpConversationPurged || o == OpOwnerErased }

// RecordEnvelope decodes WHATEVER THE RECORD NEEDS, before that is asked.
//
// Its EIGHT top-level keys are reserved for the format's life: a later build
// may add fields beside them, never repurpose one. They are internal/doclet's
// and internal/artifactsdomain's eight, so an operator reads one shape.
type RecordEnvelope struct {
	// Needs names the versioned fields the record carries, stated by
	// [Encode]; none for the base format.
	Needs []string `json:"needs,omitempty"`

	// OpID is an operation id in the state log's grammar: the idempotency
	// key, the broker's message id and the ledger's key.
	OpID string `json:"op_id,omitempty"`

	// Subject is the object this record mutates and the unit the broker
	// arbitrates it on.
	Subject Subject `json:"subject"`

	// Op is what the record does.
	Op OpKind `json:"op"`

	// CreatedAt is the writer's own clock, for an operator reading the log,
	// and is NEVER written to a row: a row's own instants are the broker's.
	CreatedAt time.Time `json:"created_at,omitzero"`

	// Gen is the generation the writer published in.
	Gen uint32 `json:"gen,omitempty"`

	// Writer is the publishing node's id, read by the eviction gate before
	// any kind rule.
	Writer string `json:"writer,omitempty"`

	// Scope is the complete set of objects this record's apply may write.
	Scope ScopeSet `json:"scope"`
}

// InstallsGate reports whether this record installs an apply gate, from the
// envelope alone: an eviction by its kind, a purge and an erasure by their ops.
func (e RecordEnvelope) InstallsGate() bool {
	return e.Subject.Kind.InstallsGate() || e.Op.installsGate()
}

// readByEveryBuild reports a record every build must read: a gate, the
// barrier, the trim's trimmed record and a reanchor's generation. None may
// carry a versioned field: an older node retains what it cannot read, and a
// retained trimmed record keeps every anchor it names on that node.
func (e RecordEnvelope) readByEveryBuild() bool {
	return e.InstallsGate() || e.Op == OpBarrier || e.Op == OpTrimmed ||
		e.Op == OpGeneration
}

// MutationRecord is one committed mutation: the envelope, the typed payload as
// bytes, and who wrote it.
type MutationRecord struct {
	RecordEnvelope

	// Mutation is the typed payload for (Subject.Kind, Op), left as OPAQUE
	// BYTES when the record needs a field this build does not read.
	Mutation json.RawMessage `json:"mutation,omitempty"`

	// The actor, as iam.ActorFor records a principal: the name BARE (the
	// person's seat handle or login, or the engine), its kind, and the
	// credential it acted through. Never a display name.
	Actor      string        `json:"actor,omitempty"`
	ActorKind  iam.ActorKind `json:"actor_kind,omitempty"`
	OperatorID string        `json:"operator_id,omitempty"`

	// Extra carries fields a newer build wrote, so a record round-trips
	// losslessly through a node that cannot interpret them.
	Extra map[string]json.RawMessage `json:"-"`
}

// DecodeEnvelope is the FIRST pass, and it never fails on what a record needs.
func DecodeEnvelope(payload []byte) (RecordEnvelope, error) {
	var env RecordEnvelope
	if err := json.Unmarshal(payload, &env); err != nil {
		return RecordEnvelope{}, fmt.Errorf("assistantdomain: decode the record "+
			"envelope: %w", err)
	}
	if err := env.Subject.Validate(); err != nil {
		return RecordEnvelope{}, err
	}
	return env, nil
}

// Decode is the SECOND pass, and it refuses a record needing a field this build
// does not read ([statelog.UnreadError]). It returns the envelope with the error
// whenever the envelope decoded: the applier retains that record.
func Decode(payload []byte) (MutationRecord, error) {
	env, err := DecodeEnvelope(payload)
	if err != nil {
		return MutationRecord{}, err
	}
	if unread := versionedFields.Unread(env.Needs); len(unread) > 0 {
		return MutationRecord{RecordEnvelope: env}, &statelog.UnreadError{
			Domain: "assistantdomain", Subject: env.Subject.String(), Fields: unread,
		}
	}
	var rec MutationRecord
	extra, err := jsoncarry.Decode(payload, &rec, recordFields)
	if err != nil {
		return MutationRecord{RecordEnvelope: env}, fmt.Errorf("assistantdomain: "+
			"decode the record on %s: %w", env.Subject, err)
	}
	rec.Extra = extra
	return rec, nil
}

// Encode renders a record, carrying back whatever a newer build wrote, and
// states the versioned fields it needs ([statelog.RecordFields.Stamp]). A writer
// leaves Needs unset; one already stated is kept, as a relay keeps its writer's.
// A record every build must read may carry no versioned field.
func Encode(rec MutationRecord) ([]byte, error) {
	data, err := jsoncarry.Encode(rec, rec.Extra)
	if err != nil {
		return nil, fmt.Errorf("assistantdomain: encode the record on %s: %w", rec.Subject, err)
	}
	needs, err := versionedFields.Stamp(string(rec.Op), data, rec.Needs, rec.readByEveryBuild())
	if err != nil {
		return nil, fmt.Errorf("assistantdomain: stamp the record on %s: %w", rec.Subject, err)
	}
	if slices.Equal(needs, rec.Needs) {
		return data, nil
	}
	rec.Needs = needs
	if data, err = jsoncarry.Encode(rec, rec.Extra); err != nil {
		return nil, fmt.Errorf("assistantdomain: encode the record on %s: %w", rec.Subject, err)
	}
	return data, nil
}

// recordFields is every top-level name this build writes, read off the
// struct's tags so no name is both decoded into the struct and carried as
// unknown.
var recordFields = jsoncarry.Names(MutationRecord{})
