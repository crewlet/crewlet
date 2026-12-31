package emaildomain

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/jsoncarry"
	"github.com/crewlet/crewlet/internal/statelog"
)

// versionedFields is every field an email record has gained since the base format, which
// is every one this build reads. The first two are the framework's own, on its generation
// record.
var versionedFields = statelog.RecordFields{
	statelog.GatesField(string(OpGeneration)),
	statelog.RowsField(string(OpGeneration)),
	{Name: "Row.WorkingFor", Op: string(OpChange), Path: []string{"mutation", "rows", "working_for"}},
	{Name: "Row.WorkingFor.WordsOf", Op: string(OpChange), Path: []string{"mutation", "rows", "working_for", "words_of"}},
	{Name: "Row.WorkingForAccount", Op: string(OpChange), Path: []string{"mutation", "rows", "working_for_account"}},
	{Name: "Row.Stray", Op: string(OpChange), Path: []string{"mutation", "rows", "stray"}},
	{Name: "Row.Encryption", Op: string(OpChange), Path: []string{"mutation", "rows", "encryption"}},
	{Name: "Step.Encryption", Op: string(OpChange), Path: []string{"mutation", "steps", "encryption"}},
}

// OpKind is what a record does.
type OpKind string

// The ops an email record can carry.
const (
	// OpChange writes the rows and the counts of one decision as they are after it, and
	// says which rows are gone.
	OpChange OpKind = "change"

	// OpEviction is a node's eviction from this log, or its readmission.
	OpEviction OpKind = "eviction"

	// OpGeneration is a reanchor's record.
	OpGeneration OpKind = "generation"

	// OpBarrier is the read index's payload-free append.
	OpBarrier OpKind = "barrier"

	// OpTrimmed is the trim's payload-free record (ADR-0080).
	OpTrimmed OpKind = "trimmed"
)

// OpKinds are every op, in the order they are documented.
var OpKinds = []OpKind{OpChange, OpEviction, OpGeneration, OpBarrier, OpTrimmed}

// Valid reports whether an op off the wire is one this build knows.
func (o OpKind) Valid() bool { return slices.Contains(OpKinds, o) }

// Envelope is the half of a record every build reads, whatever the record needs. Its keys
// are every strict domain's and are reserved for the format's life. It states no scope:
// that follows from the subject ([Subject.scope]).
type Envelope struct {
	// Needs names the versioned fields the record carries, stated by [Encode]; none for
	// the base format.
	Needs []string `json:"needs,omitempty"`

	// OpID is the idempotency key, the broker's message id and the ledger's key.
	OpID string `json:"op_id,omitempty"`

	// Subject is the object this record mutates and arbitrates on.
	Subject Subject `json:"subject"`

	// Op is what the record does.
	Op OpKind `json:"op"`

	// Gen is the generation the writer published in.
	Gen uint32 `json:"gen,omitempty"`

	// Writer is the publishing node's id, read by the eviction gate.
	Writer string `json:"writer,omitempty"`
}

// readByEveryBuild reports a record every build must read: a gate, the barrier, the
// trimmed record and a generation. None may carry a versioned field.
func (e Envelope) readByEveryBuild() bool {
	return e.Subject.Kind.InstallsGate() || e.Op == OpBarrier || e.Op == OpTrimmed || e.Op == OpGeneration
}

// Record is one committed record: the envelope and the typed payload as bytes.
type Record struct {
	Envelope

	// Mutation is the typed payload for (Subject.Kind, Op), left as opaque bytes when the
	// record needs a field this build does not read.
	Mutation json.RawMessage `json:"mutation,omitempty"`

	// Who evicted or readmitted a node, or ran a reanchor, as [iam.ActorFor] records a
	// principal: the name, its kind and the credential it acted through. A change of the
	// book names nobody (package doc, "What a record carries").
	Actor      string        `json:"actor,omitempty"`
	ActorKind  iam.ActorKind `json:"actor_kind,omitempty"`
	OperatorID string        `json:"operator_id,omitempty"`

	// Extra carries fields a newer build wrote, so a record round-trips losslessly through
	// a node that cannot interpret them.
	Extra map[string]json.RawMessage `json:"-"`
}

// DecodeEnvelope is the first pass, and it never fails on what a record needs.
func DecodeEnvelope(payload []byte) (Envelope, error) {
	var env Envelope
	if err := json.Unmarshal(payload, &env); err != nil {
		return Envelope{}, fmt.Errorf("emaildomain: decode the record envelope: %w", err)
	}
	if err := env.Subject.Validate(); err != nil {
		return Envelope{}, err
	}
	return env, nil
}

// Decode is the second pass, and it refuses a record needing a field this build does not
// read ([statelog.UnreadError]). It returns the envelope beside the error whenever the
// envelope decoded, for the deferral.
func Decode(payload []byte) (Record, error) {
	env, err := DecodeEnvelope(payload)
	if err != nil {
		return Record{}, err
	}
	if unread := versionedFields.Unread(env.Needs); len(unread) > 0 {
		return Record{Envelope: env}, &statelog.UnreadError{
			Domain: "emaildomain", Subject: env.Subject.String(), Fields: unread,
		}
	}
	var rec Record
	extra, err := jsoncarry.Decode(payload, &rec, recordFields)
	if err != nil {
		return Record{Envelope: env}, fmt.Errorf("emaildomain: decode the record on %s: %w", env.Subject, err)
	}
	rec.Extra = extra
	return rec, nil
}

// Encode renders a record, carrying back whatever a newer build wrote, and states the
// versioned fields it needs ([statelog.RecordFields.Stamp]). A writer leaves Needs unset;
// one already stated is kept, as a relay keeps its writer's.
func Encode(rec Record) ([]byte, error) {
	if err := rec.Subject.Validate(); err != nil {
		return nil, err
	}
	if !rec.Subject.Kind.Valid() || !rec.Op.Valid() {
		return nil, fmt.Errorf("emaildomain: (%s, %s) is no record this build writes", rec.Subject.Kind, rec.Op)
	}
	data, err := jsoncarry.Encode(rec, rec.Extra)
	if err != nil {
		return nil, fmt.Errorf("emaildomain: encode the record on %s: %w", rec.Subject, err)
	}
	needs, err := versionedFields.Stamp(string(rec.Op), data, rec.Needs, rec.readByEveryBuild())
	if err != nil {
		return nil, fmt.Errorf("emaildomain: stamp the record on %s: %w", rec.Subject, err)
	}
	if slices.Equal(needs, rec.Needs) {
		return data, nil
	}
	rec.Needs = needs
	if data, err = jsoncarry.Encode(rec, rec.Extra); err != nil {
		return nil, fmt.Errorf("emaildomain: encode the record on %s: %w", rec.Subject, err)
	}
	return data, nil
}

// recordFields is every top-level name this build writes, from the tags.
var recordFields = jsoncarry.Names(Record{})
