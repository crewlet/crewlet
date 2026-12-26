package accessdomain

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/jsoncarry"
	"github.com/crewlet/crewlet/internal/statelog"
)

// versionedFields is every field or kind an access record has gained since the
// base format, which is every one this build reads (package doc, "A new record
// kind joins without reshaping").
//
// A KIND NO TAG HAS SHIPPED STILL GETS ITS ROW: a rolling upgrade's builds
// disagree about it all the same, and one without the row would fault on the
// record rather than retain it. The row covers every op on the kind's subject,
// a verdict's reseal included.
var versionedFields = statelog.RecordFields{
	{Name: "Subject.Kind verdict", Path: []string{"subject", "k"}, Equals: string(KindVerdict)},
	{Name: "Subject.Kind growth", Path: []string{"subject", "k"}, Equals: string(KindGrowth)},
	statelog.GatesField(string(OpGeneration)),
	statelog.RowsField(string(OpGeneration)),
}

// OpKind is what a record does.
type OpKind string

// The ops an access record can carry.
const (
	// OpTold records what one turn of a seat was told, create-only.
	OpTold OpKind = "told"

	// OpIssued records one SSH certificate the engine signed, create-only.
	OpIssued OpKind = "issued"

	// OpRan records one SSH command the engine ran or a person denied,
	// create-only.
	OpRan OpKind = "ran"

	// OpVerdict records one giver's verdict on a delegated request,
	// create-only.
	OpVerdict OpKind = "verdict"

	// OpGrowth records one step of a growth act, create-only.
	OpGrowth OpKind = "growth"

	// OpResealed moves one command's or verdict's sealed text onto the
	// keyring's active key, on the record's own subject: the same text,
	// sealed afresh.
	OpResealed OpKind = "resealed"

	// OpForget removes what a seat the company removed was told, on the
	// seat's subject. Its certificates, commands and verdicts stay to their
	// retention.
	OpForget OpKind = "forget"

	// OpExpire removes every record past the retention through an hour, but
	// each seat's newest told record, which is its baseline.
	OpExpire OpKind = "expire"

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
var OpKinds = []OpKind{
	OpTold, OpIssued, OpRan, OpVerdict, OpGrowth, OpResealed, OpForget, OpExpire, OpEviction,
	OpGeneration, OpBarrier, OpTrimmed,
}

// Valid reports whether an op off the wire is one this build knows.
func (o OpKind) Valid() bool { return slices.Contains(OpKinds, o) }

// RecordEnvelope decodes whatever the record needs, before that is asked. Its
// eight keys are every strict domain's eight and are reserved for the format's life.
type RecordEnvelope struct {
	// Needs names the versioned fields the record carries, stated by the
	// encoder; none for the base format.
	Needs []string `json:"needs,omitempty"`

	// OpID is the idempotency key, the broker's message id and the ledger's key.
	OpID string `json:"op_id,omitempty"`

	// Subject is the object this record mutates and arbitrates on.
	Subject Subject `json:"subject"`

	// Op is what the record does.
	Op OpKind `json:"op"`

	// CreatedAt is the writer's own clock, never written to a row: every
	// instant a row records is the broker's.
	CreatedAt time.Time `json:"created_at,omitzero"`

	// Gen is the generation the writer published in.
	Gen uint32 `json:"gen,omitempty"`

	// Writer is the publishing node's id, read by the eviction gate.
	Writer string `json:"writer,omitempty"`

	// Scope is the complete set of objects this record's apply may write.
	Scope ScopeSet `json:"scope"`
}

// InstallsGate reports whether this record installs an apply gate.
func (e RecordEnvelope) InstallsGate() bool { return e.Subject.Kind.InstallsGate() }

// readByEveryBuild reports a record every build must read: a gate, the
// barrier, the trimmed record and a generation. None may carry a versioned field.
func (e RecordEnvelope) readByEveryBuild() bool {
	return e.InstallsGate() || e.Op == OpBarrier || e.Op == OpTrimmed || e.Op == OpGeneration
}

// MutationRecord is one committed mutation: the envelope, the typed payload as
// bytes, and who wrote it.
type MutationRecord struct {
	RecordEnvelope

	// Mutation is the typed payload for (Subject.Kind, Op), left as opaque
	// bytes when the record needs a field this build does not read.
	Mutation json.RawMessage `json:"mutation,omitempty"`

	// The actor, as iam.ActorFor records a principal.
	Actor      string        `json:"actor,omitempty"`
	ActorKind  iam.ActorKind `json:"actor_kind,omitempty"`
	OperatorID string        `json:"operator_id,omitempty"`

	// Extra carries fields a newer build wrote, so a record round-trips
	// losslessly through a node that cannot interpret them.
	Extra map[string]json.RawMessage `json:"-"`
}

// DecodeEnvelope is the first pass, and it never fails on what a record needs.
func DecodeEnvelope(payload []byte) (RecordEnvelope, error) {
	var env RecordEnvelope
	if err := json.Unmarshal(payload, &env); err != nil {
		return RecordEnvelope{}, fmt.Errorf("accessdomain: decode the record envelope: %w", err)
	}
	if err := env.Subject.Validate(); err != nil {
		return RecordEnvelope{}, err
	}
	return env, nil
}

// Decode is the second pass, and it refuses a record needing a field this build
// does not read ([statelog.UnreadError]). It returns the envelope beside the
// error whenever the envelope decoded, for the deferral.
func Decode(payload []byte) (MutationRecord, error) {
	env, err := DecodeEnvelope(payload)
	if err != nil {
		return MutationRecord{}, err
	}
	if unread := versionedFields.Unread(env.Needs); len(unread) > 0 {
		return MutationRecord{RecordEnvelope: env}, &statelog.UnreadError{
			Domain: "accessdomain", Subject: env.Subject.String(), Fields: unread,
		}
	}
	var rec MutationRecord
	extra, err := jsoncarry.Decode(payload, &rec, recordFields)
	if err != nil {
		return MutationRecord{RecordEnvelope: env}, fmt.Errorf("accessdomain: decode the "+
			"record on %s: %w", env.Subject, err)
	}
	rec.Extra = extra
	return rec, nil
}

// Encode renders a record, carrying back whatever a newer build wrote, and
// states the versioned fields it needs ([statelog.RecordFields.Stamp]). A
// writer leaves Needs unset; one already stated is kept, as a relay keeps its
// writer's.
func Encode(rec MutationRecord) ([]byte, error) {
	data, err := jsoncarry.Encode(rec, rec.Extra)
	if err != nil {
		return nil, fmt.Errorf("accessdomain: encode the record on %s: %w", rec.Subject, err)
	}
	needs, err := versionedFields.Stamp(string(rec.Op), data, rec.Needs, rec.readByEveryBuild())
	if err != nil {
		return nil, fmt.Errorf("accessdomain: stamp the record on %s: %w", rec.Subject, err)
	}
	if slices.Equal(needs, rec.Needs) {
		return data, nil
	}
	rec.Needs = needs
	if data, err = jsoncarry.Encode(rec, rec.Extra); err != nil {
		return nil, fmt.Errorf("accessdomain: encode the record on %s: %w", rec.Subject, err)
	}
	return data, nil
}

// recordFields is every top-level name this build writes, from the tags.
var recordFields = jsoncarry.Names(MutationRecord{})
