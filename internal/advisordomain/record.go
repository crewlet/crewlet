package advisordomain

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/jsoncarry"
	"github.com/crewlet/crewlet/internal/statelog"
)

// RecordVersion is the record shape THIS BUILD can decode, never the version
// it stamps: [Encode] stamps the lowest that reads the record, from
// [versionedFields], and a record above this is retained. Its rows say what each
// version added: 2 to 4 the deep run (ADR-0166), 5 the spans judged on the log's
// clock (ADR-0210), 6 what the machines did, and 7 a look into a finding.
const RecordVersion = 7

// baseRecordVersion is version 1, the base format.
const baseRecordVersion = 1

// GateRecordVersion is the version every gate-installing record carries for
// ever: a node's eviction.
const GateRecordVersion = 1

// versionedFields is every field or kind an advisor record has gained since
// the base format, with the version a reader needs to apply it: a new op is a
// row at `op`, a new payload field a row at its path.
//
// A KIND NO TAG HAS SHIPPED STILL GETS ITS ROW: two builds of a rolling upgrade
// disagree about it all the same, and a build without the row would fault on
// the record rather than retain it.
var versionedFields = statelog.RecordFields{
	{Name: "Run.RunKind", Since: 2, Path: []string{"mutation", "run_kind"}},
	{Name: "Op progress", Since: 2, Path: []string{"op"}, Equals: string(OpProgress)},
	{Name: "RunProgress.Checkpoint", Since: 3, Path: []string{"mutation", "checkpoint"}},
	{Name: "RunStatus interrupted", Since: 4, Op: string(OpRecord), Path: []string{"mutation", "status"},
		Equals: string(RunInterrupted)},
	{Name: "RunProgress.Step", Since: 4, Path: []string{"mutation", "step"}},
	{Name: "RunProgress.Failed", Since: 4, Path: []string{"mutation", "failed"}},
	{Name: "RunProgress.Detail", Since: 4, Path: []string{"mutation", "detail"}},
	{Name: "RunProgress.Why", Since: 4, Path: []string{"mutation", "why"}},
	{Name: "Hold.For", Since: 5, Path: []string{"mutation", "hold", "for"}},
	{Name: "Hold.ForGood", Since: 5, Path: []string{"mutation", "hold", "for_good"}},
	{Name: "Expiry.ClosedFor", Since: 5, Path: []string{"mutation", "closed_for"}},
	{Name: "Expiry.RunsFor", Since: 5, Path: []string{"mutation", "runs_for"}},
	{Name: "Expiry.ReportsFor", Since: 5, Path: []string{"mutation", "reports_for"}},
	{Name: "Expiry.AlarmsFor", Since: 5, Path: []string{"mutation", "alarms_for"}},
	{Name: "AlarmClear.StoodFor", Since: 5, Path: []string{"mutation", "stood_for"}},
	{Name: "RunProgress.Started", Since: 5, Path: []string{"mutation", "started"}},
	{Name: "Op measure", Since: 6, Path: []string{"op"}, Equals: string(OpMeasure)},
	{Name: "Expiry.MachinesFor", Since: 6, Path: []string{"mutation", "machines_for"}},
	{Name: "Op look", Since: 7, Path: []string{"op"}, Equals: string(OpLook)},
	{Name: "Op begin", Since: 7, Path: []string{"op"}, Equals: string(OpBegin)},
	{Name: "RunKind look", Since: 7, Op: string(OpRecord), Path: []string{"mutation", "run_kind"},
		Equals: string(RunKindLook)},
}

// OpKind is what a record does.
type OpKind string

// The ops an advisor record can carry (package doc, "Ops").
const (
	// OpOpen opens a new episode of a finding key ([Opening]).
	OpOpen OpKind = "open"

	// OpRevise records a moved verdict or fix: the revision bumps ([Revision]).
	OpRevise OpKind = "revise"

	// OpRefresh records facts that moved under the same verdict and fix
	// ([Refresh]): no revision bump and no history row.
	OpRefresh OpKind = "refresh"

	// OpMove moves an episode between states ([Move]).
	OpMove OpKind = "move"

	// OpExplain records the model's words for one verdict ([Explanation]).
	OpExplain OpKind = "explain"

	// OpRelease lifts a key's hold.
	OpRelease OpKind = "release"

	// OpRequest is a person's request for a run ([RunRequest]).
	OpRequest OpKind = "request"

	// OpRecord is a run's end ([RunRecord]).
	OpRecord OpKind = "record"

	// OpWrite writes a week's report, once ([Report]).
	OpWrite OpKind = "write"

	// OpRaise opens an alarm episode unless one is open ([AlarmRaise]).
	OpRaise OpKind = "raise"

	// OpClear closes the open alarm episode ([AlarmClear]).
	OpClear OpKind = "clear"

	// OpExpire removes what is past its retention, once a day ([Expiry]).
	OpExpire OpKind = "expire"

	// OpEviction is a node's eviction from this log, or its readmission.
	OpEviction OpKind = "eviction"

	// OpGeneration is a reanchor's record.
	OpGeneration OpKind = "generation"

	// OpBarrier is the read index's payload-free append.
	OpBarrier OpKind = "barrier"

	// OpTrimmed is the trim's payload-free record (ADR-0080).
	OpTrimmed OpKind = "trimmed"

	// OpProgress is one line of a deep run's progress ([RunProgress]).
	OpProgress OpKind = "progress"

	// OpMeasure is what the machines did in one minute ([Machines]).
	OpMeasure OpKind = "measure"

	// OpLook records what the model found when it looked into an episode ([Look]).
	OpLook OpKind = "look"

	// OpBegin is the begin of a run that looks into findings ([RunBegun]).
	OpBegin OpKind = "begin"
)

// OpKinds are every op, in the order they are documented.
var OpKinds = []OpKind{
	OpOpen, OpRevise, OpRefresh, OpMove, OpExplain, OpRelease, OpRequest, OpRecord, OpWrite,
	OpRaise, OpClear, OpExpire, OpEviction, OpGeneration, OpBarrier, OpTrimmed, OpProgress,
	OpMeasure, OpLook, OpBegin,
}

// Valid reports whether an op off the wire is one this build knows.
func (o OpKind) Valid() bool { return slices.Contains(OpKinds, o) }

// RecordEnvelope decodes at every version, before V is consulted. Its eight
// keys are every strict domain's eight and are reserved for the format's life.
type RecordEnvelope struct {
	// V is the record version.
	V int `json:"v"`

	// OpID is the idempotency key, the broker's message id and the ledger's key.
	OpID string `json:"op_id,omitempty"`

	// Subject is the object this record mutates and arbitrates on.
	Subject Subject `json:"subject"`

	// Op is what the record does.
	Op OpKind `json:"op"`

	// CreatedAt is the writer's own clock, never written to a row: every
	// instant a row records is the broker's or the payload's own.
	CreatedAt time.Time `json:"created_at,omitzero"`

	// Gen is the generation the writer published in.
	Gen uint32 `json:"gen,omitempty"`

	// Writer is the publishing node's id, read by the eviction gate.
	Writer string `json:"writer,omitempty"`

	// Scope is the complete set of objects this record's apply may write.
	Scope ScopeSet `json:"scope"`
}

// InstallsGate reports whether this record installs an apply gate: a node's
// eviction, by its kind.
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
	// bytes when the version is above this build's.
	Mutation json.RawMessage `json:"mutation,omitempty"`

	// The actor, as iam.ActorFor records a principal.
	Actor      string        `json:"actor,omitempty"`
	ActorKind  iam.ActorKind `json:"actor_kind,omitempty"`
	OperatorID string        `json:"operator_id,omitempty"`

	// Extra carries fields a newer build wrote, so a record round-trips
	// losslessly through a node that cannot interpret them.
	Extra map[string]json.RawMessage `json:"-"`
}

// ErrFutureVersion reports a record a newer build wrote, naming its subject
// for the deferral arm that files it.
type ErrFutureVersion struct {
	Got     int
	Want    int
	Subject Subject
}

func (e *ErrFutureVersion) Error() string {
	return fmt.Sprintf("advisordomain: the record on %s is version %d and this build reads %d: "+
		"it is retained at its position and reprocessed by a build that knows the shape",
		e.Subject, e.Got, e.Want)
}

// DecodeEnvelope is the first pass, and it never fails on version.
func DecodeEnvelope(payload []byte) (RecordEnvelope, error) {
	var env RecordEnvelope
	if err := json.Unmarshal(payload, &env); err != nil {
		return RecordEnvelope{}, fmt.Errorf("advisordomain: decode the record envelope: %w", err)
	}
	if env.V <= 0 {
		return RecordEnvelope{}, fmt.Errorf("advisordomain: a record carries version %d: every "+
			"record states its version", env.V)
	}
	if err := env.Subject.Validate(); err != nil {
		return RecordEnvelope{}, err
	}
	return env, nil
}

// Decode is the second pass, and it may refuse on version. It returns the
// envelope beside the error whenever the envelope decoded, for the deferral.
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
		return MutationRecord{RecordEnvelope: env}, fmt.Errorf("advisordomain: decode the "+
			"record on %s: %w", env.Subject, err)
	}
	rec.Extra = extra
	return rec, nil
}

// Encode renders a record, carrying back whatever a newer build wrote. A zero
// version is stamped with the lowest that reads the record; a set one is kept,
// and refused below what the record carries.
func Encode(rec MutationRecord) ([]byte, error) { return encodeWith(rec, versionedFields) }

// encodeWith is [Encode] under a named field table.
func encodeWith(rec MutationRecord, fields statelog.RecordFields) ([]byte, error) {
	stamp := rec.V == 0
	if stamp {
		rec.V = baseRecordVersion
	}
	data, err := jsoncarry.Encode(rec, rec.Extra)
	if err != nil {
		return nil, fmt.Errorf("advisordomain: encode the record on %s: %w", rec.Subject, err)
	}
	minimum, err := fields.Minimum(string(rec.Op), data)
	if err != nil {
		return nil, fmt.Errorf("advisordomain: stamp the record on %s: %w", rec.Subject, err)
	}
	switch {
	case rec.readByEveryBuild() && minimum > baseRecordVersion:
		return nil, fmt.Errorf("advisordomain: the %s record on %s must be readable by every "+
			"build and it carries %s", rec.Op, rec.Subject,
			strings.Join(fields.Carried(string(rec.Op), data), ", "))
	case rec.V >= minimum:
	case stamp:
		rec.V = minimum
		if data, err = jsoncarry.Encode(rec, rec.Extra); err != nil {
			return nil, fmt.Errorf("advisordomain: encode the record on %s: %w", rec.Subject, err)
		}
	default:
		return nil, fmt.Errorf("advisordomain: the %s record on %s is stamped version %d and "+
			"carries %s; leave the version unset and the encoder stamps the lowest that reads it",
			rec.Op, rec.Subject, rec.V, strings.Join(fields.Carried(string(rec.Op), data), ", "))
	}
	return data, nil
}

// recordFields is every top-level name this build writes, from the tags.
var recordFields = jsoncarry.Names(MutationRecord{})
