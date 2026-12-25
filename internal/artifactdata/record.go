package artifactdata

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/jsoncarry"
	"github.com/crewlet/crewlet/internal/statelog"
)

// versionedFields is every field a datastore record has gained since the base
// format, which is every one this build reads.
//
// The table also pins the RULES: two builds judging one record differently
// would give it two verdicts and their copies would part, so a change to how
// a record is judged (a new column type, op or predicate) is a field the record
// carries and a row here, and a build without the row retains the record.
var versionedFields = statelog.RecordFields{
	statelog.GatesField(string(OpGeneration)),
	statelog.RowsField(string(OpGeneration)),
}

// OpKind is what a record does.
type OpKind string

const (
	// OpWrite is one batch of document ops, applied all or nothing.
	OpWrite OpKind = "write"

	// OpUndo restores what one earlier write changed, each document
	// conditioned on still being where that write left it.
	OpUndo OpKind = "undo"

	// OpConfigure replaces the store's collections, their rules and their
	// schemas, rewriting at most [artifacts.MaxMigrationDocs] documents.
	OpConfigure OpKind = "configure"

	// OpPurge removes the store permanently and INSTALLS A GATE by its op.
	OpPurge OpKind = "purge"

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

// OpKinds are every op.
var OpKinds = []OpKind{
	OpWrite, OpUndo, OpConfigure, OpPurge, OpEviction, OpGeneration, OpBarrier, OpTrimmed,
}

// Valid reports whether an op off the wire is one this build knows.
func (o OpKind) Valid() bool { return slices.Contains(OpKinds, o) }

// RecordEnvelope decodes WHATEVER THE RECORD NEEDS, before that is asked. Its
// eight keys are the other state logs' eight, reserved for the format's life.
type RecordEnvelope struct {
	// Needs names the versioned fields the record carries, stated by the
	// encoder; none for the base format.
	Needs []string `json:"needs,omitempty"`

	OpID      string    `json:"op_id,omitempty"`
	Subject   Subject   `json:"subject"`
	Op        OpKind    `json:"op"`
	CreatedAt time.Time `json:"created_at,omitzero"`
	Gen       uint32    `json:"gen,omitempty"`
	Writer    string    `json:"writer,omitempty"`
	Scope     ScopeSet  `json:"scope"`
}

// InstallsGate reports whether this record installs an apply gate, from the
// envelope alone: an eviction by its kind, a purge by its op.
func (e RecordEnvelope) InstallsGate() bool {
	return e.Subject.Kind.InstallsGate() || e.Op == OpPurge
}

// readByEveryBuild reports a record every build must read: a gate, the
// barrier, the trim's trimmed record and a reanchor's generation. An older
// node retains what it cannot read, and a trimmed record it retained is every
// anchor it names kept on that node.
func (e RecordEnvelope) readByEveryBuild() bool {
	return e.InstallsGate() || e.Op == OpBarrier || e.Op == OpTrimmed ||
		e.Op == OpGeneration
}

// MutationRecord is one committed record: the envelope, the typed payload as
// bytes, and who wrote it.
type MutationRecord struct {
	RecordEnvelope

	Mutation json.RawMessage `json:"mutation,omitempty"`

	// The actor, as iam.ActorFor records a principal: the name bare (a seat
	// handle, or a machine login), its kind, and the credential it acted
	// through. Never a display name.
	Actor      string        `json:"actor,omitempty"`
	ActorKind  iam.ActorKind `json:"actor_kind,omitempty"`
	OperatorID string        `json:"operator_id,omitempty"`

	// TurnID is the agent turn that made the write. Provenance only.
	TurnID string `json:"turn_id,omitempty"`

	// Extra carries fields a newer build wrote, so a record round-trips
	// losslessly through a node that cannot interpret them.
	Extra map[string]json.RawMessage `json:"-"`
}

// actor is the record's author as the identity vocabulary names one.
func (r MutationRecord) actor() iam.Actor {
	return iam.Actor{Name: r.Actor, Kind: r.ActorKind, OperatorID: r.OperatorID}
}

// DecodeEnvelope is the FIRST pass, and it never fails on what a record needs.
func DecodeEnvelope(payload []byte) (RecordEnvelope, error) {
	var env RecordEnvelope
	if err := json.Unmarshal(payload, &env); err != nil {
		return RecordEnvelope{}, fmt.Errorf("artifactdata: decode the record envelope: %w", err)
	}
	if err := env.Subject.Validate(); err != nil {
		return RecordEnvelope{}, err
	}
	return env, nil
}

// Decode is the SECOND pass, and it refuses a record needing a field this build
// does not read ([statelog.UnreadError]). It returns the envelope alongside the
// error whenever the envelope itself decoded.
func Decode(payload []byte) (MutationRecord, error) {
	env, err := DecodeEnvelope(payload)
	if err != nil {
		return MutationRecord{}, err
	}
	if unread := versionedFields.Unread(env.Needs); len(unread) > 0 {
		return MutationRecord{RecordEnvelope: env}, &statelog.UnreadError{
			Domain: "artifactdata", Subject: env.Subject.String(), Fields: unread,
		}
	}
	var rec MutationRecord
	extra, err := jsoncarry.Decode(payload, &rec, recordFields)
	if err != nil {
		return MutationRecord{RecordEnvelope: env}, fmt.Errorf("artifactdata: decode the "+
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
		return nil, fmt.Errorf("artifactdata: encode the record on %s: %w", rec.Subject, err)
	}
	needs, err := versionedFields.Stamp(string(rec.Op), data, rec.Needs, rec.readByEveryBuild())
	if err != nil {
		return nil, fmt.Errorf("artifactdata: stamp the record on %s: %w", rec.Subject, err)
	}
	if slices.Equal(needs, rec.Needs) {
		return data, nil
	}
	rec.Needs = needs
	if data, err = jsoncarry.Encode(rec, rec.Extra); err != nil {
		return nil, fmt.Errorf("artifactdata: encode the record on %s: %w", rec.Subject, err)
	}
	return data, nil
}

// recordFields is every top-level name this build writes.
var recordFields = jsoncarry.Names(MutationRecord{})
