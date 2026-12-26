package advisordomain

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/jsoncarry"
	"github.com/crewlet/crewlet/internal/statelog"
)

// versionedFields is every field or kind an advisor record has gained since
// the base format, which is every one this build reads: a new op is a row at
// `op`, a new payload field a row at its path.
//
// A KIND NO TAG HAS SHIPPED STILL GETS ITS ROW: two builds of a rolling upgrade
// disagree about it all the same, and a build without the row would fault on
// the record rather than retain it.
var versionedFields = statelog.RecordFields{
	{Name: "Run.RunKind", Path: []string{"mutation", "run_kind"}},
	{Name: "Op progress", Path: []string{"op"}, Equals: string(OpProgress)},
	{Name: "RunProgress.Checkpoint", Path: []string{"mutation", "checkpoint"}},
	{Name: "RunStatus interrupted", Op: string(OpRecord), Path: []string{"mutation", "status"},
		Equals: string(RunInterrupted)},
	{Name: "RunProgress.Step", Path: []string{"mutation", "step"}},
	{Name: "RunProgress.Failed", Path: []string{"mutation", "failed"}},
	{Name: "RunProgress.Detail", Path: []string{"mutation", "detail"}},
	{Name: "RunProgress.Why", Path: []string{"mutation", "why"}},
	{Name: "Hold.For", Path: []string{"mutation", "hold", "for"}},
	{Name: "Hold.ForGood", Path: []string{"mutation", "hold", "for_good"}},
	{Name: "Expiry.ClosedFor", Path: []string{"mutation", "closed_for"}},
	{Name: "Expiry.RunsFor", Path: []string{"mutation", "runs_for"}},
	{Name: "Expiry.ReportsFor", Path: []string{"mutation", "reports_for"}},
	{Name: "Expiry.AlarmsFor", Path: []string{"mutation", "alarms_for"}},
	{Name: "AlarmClear.StoodFor", Path: []string{"mutation", "stood_for"}},
	{Name: "RunProgress.Started", Path: []string{"mutation", "started"}},
	{Name: "Op measure", Path: []string{"op"}, Equals: string(OpMeasure)},
	{Name: "Expiry.MachinesFor", Path: []string{"mutation", "machines_for"}},
	{Name: "Op look", Path: []string{"op"}, Equals: string(OpLook)},
	{Name: "Op begin", Path: []string{"op"}, Equals: string(OpBegin)},
	{Name: "RunKind look", Op: string(OpRecord), Path: []string{"mutation", "run_kind"},
		Equals: string(RunKindLook)},
	{Name: "Op act", Path: []string{"op"}, Equals: string(OpAct)},
	{Name: "Look.FixDigest", Op: string(OpLook), Path: []string{"mutation", "fix_digest"}},
	{Name: "Look.EffectDueAt", Op: string(OpLook), Path: []string{"mutation", "effect_due_at"}},
	{Name: "Look.Fixes", Op: string(OpLook), Path: []string{"mutation", "fixes"}},
	statelog.GatesField(string(OpGeneration)),
	statelog.RowsField(string(OpGeneration)),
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

	// OpAct is a request the Advisor sends by itself for an episode, before it is sent and
	// again once it was answered ([Act]).
	OpAct OpKind = "act"
)

// OpKinds are every op, in the order they are documented.
var OpKinds = []OpKind{
	OpOpen, OpRevise, OpRefresh, OpMove, OpExplain, OpRelease, OpRequest, OpRecord, OpWrite,
	OpRaise, OpClear, OpExpire, OpEviction, OpGeneration, OpBarrier, OpTrimmed, OpProgress,
	OpMeasure, OpLook, OpBegin, OpAct,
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
		return RecordEnvelope{}, fmt.Errorf("advisordomain: decode the record envelope: %w", err)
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
			Domain: "advisordomain", Subject: env.Subject.String(), Fields: unread,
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

// Encode renders a record, carrying back whatever a newer build wrote, and
// states the versioned fields it needs ([statelog.RecordFields.Stamp]). A
// writer leaves Needs unset; one already stated is kept, as a relay keeps its
// writer's.
func Encode(rec MutationRecord) ([]byte, error) {
	data, err := jsoncarry.Encode(rec, rec.Extra)
	if err != nil {
		return nil, fmt.Errorf("advisordomain: encode the record on %s: %w", rec.Subject, err)
	}
	needs, err := versionedFields.Stamp(string(rec.Op), data, rec.Needs, rec.readByEveryBuild())
	if err != nil {
		return nil, fmt.Errorf("advisordomain: stamp the record on %s: %w", rec.Subject, err)
	}
	if slices.Equal(needs, rec.Needs) {
		return data, nil
	}
	rec.Needs = needs
	if data, err = jsoncarry.Encode(rec, rec.Extra); err != nil {
		return nil, fmt.Errorf("advisordomain: encode the record on %s: %w", rec.Subject, err)
	}
	return data, nil
}

// recordFields is every top-level name this build writes, from the tags.
var recordFields = jsoncarry.Names(MutationRecord{})
