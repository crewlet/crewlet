package executordomain

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/jsoncarry"
	"github.com/crewlet/crewlet/internal/statelog"
)

// The fields a writer holds back until every node applying the log has said it
// reads them (internal/engine, [statelog.Readers]), so a rolling upgrade defers
// no record behind one. Named here because the row and the wait must agree;
// every other field's name is its row's alone.
const (
	fieldMedia             = "Capture.Media"
	fieldArchiveBytes      = "Capture.ArchiveBytes"
	fieldPlainBytes        = "Capture.PlainBytes"
	fieldShedPlans         = "Capture.ShedPlans"
	fieldKeptOn            = "End.Ending.KeptOn"
	fieldEndItem           = "End.WorkItem"
	fieldWorkedFor         = "End.WorkedFor"
	fieldWorkedWords       = "End.WorkedFor.WordsOf"
	opHarnessApplyField    = "RecordEnvelope.Op harness_apply"
	opHarnessRemoveField   = "RecordEnvelope.Op harness_remove"
	opHarnessRemoveEntry   = "RecordEnvelope.Op harness_remove_entry"
	fieldHarnessExecutable = "HarnessFiles.Put.Executable"
	fieldHarnessUnloaded   = "HarnessFiles.Put.Unloaded"
	fieldHarnessBinary     = "HarnessFiles.Put.Binary"
	fieldHarnessLeftSize   = "HarnessFiles.LeftOut.Files.Size"
	fieldHarnessLeftConfig = "HarnessFiles.LeftOut.Files.Config"
	fieldHarnessLeftEntry  = "HarnessFiles.LeftOut.Files.Entry"
	fieldHarnessAsOf       = "HarnessFiles.AsOf"
	fieldHarnessWide       = "HarnessFiles.Wide"
	fieldHarnessConfig     = "HarnessFiles.Put.Kind config"
	fieldUnmergedConfig    = "HarnessFiles.Unmerged.Kind config"
	fieldUnmerged          = "HarnessFiles.Unmerged"
	fieldUnmergedAgain     = "HarnessFiles.UnmergedAgain"
	fieldUnmergedGone      = "HarnessFiles.UnmergedGone"
	fieldUnmergedYielded   = "HarnessFiles.UnmergedYielded"
	fieldSaved             = "HarnessFiles.Saved"
	fieldByPerson          = "HarnessFiles.ByPerson"
	opBoxArchiveField      = "RecordEnvelope.Op box_archive"
	fieldBoxArchiveMemory  = "BoxArchive.MemoryLaunch"
	fieldBoxArchiveHeld    = "BoxArchive.Held"
	opPlansResetField      = "RecordEnvelope.Op plans_reset"
	opFollowUpSetField     = "RecordEnvelope.Op followup_set"
	opFollowUpCancelField  = "RecordEnvelope.Op followup_cancel"
	opFollowUpFiredField   = "RecordEnvelope.Op followup_fired"
	fieldFollowUpItem      = "FollowUpSet.WorkItem"
	fieldFollowUpAsked     = "FollowUpSet.Asked"
	fieldFollowUpWords     = "FollowUpSet.WorkingFor.WordsOf"
	fieldFollowUpEmails    = "FollowUpSet.Emails"
	fieldFollowUpFreed     = "FollowUpSet.Asked.Freed"
)

// MediaCaptureNeeds is what a capture naming media needs: its media and the
// size of the archive its restore hands a box, which every such capture states.
func MediaCaptureNeeds() []string { return []string{fieldMedia, fieldArchiveBytes} }

// PlainCaptureNeeds is what a capture stating its plaintext needs.
func PlainCaptureNeeds() []string { return []string{fieldPlainBytes} }

// ShedCaptureNeeds is what a capture naming the plan files its pack shed needs.
func ShedCaptureNeeds() []string { return []string{fieldShedPlans} }

// KeptOnEndNeeds is what an end naming the node that kept its box needs.
func KeptOnEndNeeds() []string { return []string{fieldKeptOn} }

// WorkedForEndNeeds is what an end naming its turn's work item, or whom it worked for,
// needs, as nearly every end does.
func WorkedForEndNeeds() []string { return []string{fieldEndItem, fieldWorkedFor} }

// WordsEndNeeds is what one needs that names whose words from outside the company came with
// that: any other's, and those.
func WordsEndNeeds() []string { return append(WorkedForEndNeeds(), fieldWorkedWords) }

// HarnessRecordNeeds is what a record of a seat's harness files applied in order may
// need, all of it, because the seat is every such record's scope: one a node retains
// holds the seat's later records behind it there.
func HarnessRecordNeeds() []string {
	return []string{opHarnessApplyField, opHarnessRemoveField, opHarnessRemoveEntry,
		fieldHarnessExecutable, fieldHarnessUnloaded, fieldHarnessBinary, fieldHarnessLeftSize,
		fieldHarnessWide, fieldHarnessConfig, fieldHarnessLeftConfig, fieldHarnessLeftEntry,
		fieldUnmerged, fieldUnmergedAgain, fieldUnmergedGone,
		fieldUnmergedYielded, fieldUnmergedConfig, fieldSaved, fieldByPerson}
}

// HarnessLateRecordNeeds is what a late apply's record may need: any other's, since
// it may write whatever one writes, and the instant its change is of.
func HarnessLateRecordNeeds() []string { return append(HarnessRecordNeeds(), fieldHarnessAsOf) }

// BoxArchiveNeeds is what any record of a sealed box may need.
func BoxArchiveNeeds() []string {
	return []string{opBoxArchiveField, fieldBoxArchiveMemory, fieldBoxArchiveHeld}
}

// PlanResetNeeds is what a plan reset needs.
func PlanResetNeeds() []string { return []string{opPlansResetField} }

// FollowUpNeeds is what any record of a seat's follow-ups may need but one naming
// its work item, its order or whose words it came with, all of it for
// [HarnessRecordNeeds]' reason.
func FollowUpNeeds() []string {
	return []string{opFollowUpSetField, opFollowUpCancelField, opFollowUpFiredField}
}

// FollowUpItemNeeds is what a follow-up naming its work item may need: any other's
// record's and the item, so a writer that read this set need not ask for the other.
func FollowUpItemNeeds() []string { return append(FollowUpNeeds(), fieldFollowUpItem) }

// FollowUpAskedNeeds is what a follow-up naming its order may need: any other's
// record's, its work item among it, and the order.
func FollowUpAskedNeeds() []string { return append(FollowUpItemNeeds(), fieldFollowUpAsked) }

// FollowUpWordsNeeds is what a follow-up of work that came with an outsider's words may
// need: any other's record's, its order among it, and whose words they are.
func FollowUpWordsNeeds() []string { return append(FollowUpAskedNeeds(), fieldFollowUpWords) }

// FollowUpEmailsNeeds is what one planned by a turn that held emails may need: any other's record's,
// and what it held.
func FollowUpEmailsNeeds() []string { return append(FollowUpWordsNeeds(), fieldFollowUpEmails) }

// FollowUpFreedNeeds is what one that takes a person's word along may need: any other's record's, since
// work with an outsider's words may hold emails too, and that word.
func FollowUpFreedNeeds() []string { return append(FollowUpEmailsNeeds(), fieldFollowUpFreed) }

// harnessNarrowFiles and harnessNarrowEntries are the most files a record writes, or
// removes, and the most keyed entries it holds, that a build before
// [HarnessFiles.Wide] applies. THEY NEVER MOVE with a set's bounds: raised again,
// those take a field of their own.
const (
	harnessNarrowFiles   = 256
	harnessNarrowEntries = 512
)

// versionedFields is every field an executor record has gained since the base
// format, which is every one this build reads. Adding one is a row here and a
// conformance candidate that carries it (statelog_test.go's carrying); one its
// writer holds back joins that wait's set above.
//
// A FIELD NO TAG HAS SHIPPED STILL GETS ITS ROW: an older build in a rolling
// upgrade would fault on it or apply around it, holding rows no upgraded node
// holds; with the row it retains the record until it can apply it. A NEW OP IS
// A VALUE of a key every record carries, so its row names the key and the
// value. Each field is omitted at its zero, so a record that sets none stays
// readable by every build.
var versionedFields = statelog.RecordFields{
	{Name: "RecordEnvelope.Op begin", Path: []string{"op"}, Equals: string(OpBegin)},
	{Name: "Capture.ContextTokens", Op: string(OpCapture), Path: []string{"mutation", "context_tokens"}},
	{Name: "Capture.Interrupted", Op: string(OpCapture), Path: []string{"mutation", "interrupted"}},
	{Name: "End.Ending.WentOn", Op: string(OpEnd),
		Path: []string{"mutation", "ending", "went_on"}},
	{Name: "End.Ending.LastWord", Op: string(OpEnd),
		Path: []string{"mutation", "ending", "last_word"}},
	{Name: "End.Served", Op: string(OpEnd), Path: []string{"mutation", "served"}},
	{Name: "Capture.Entry", Op: string(OpCapture), Path: []string{"mutation", "entry"}},
	{Name: "End.Ending.Unkept.Loss", Op: string(OpEnd),
		Path: []string{"mutation", "ending", "unkept", "loss"}},
	{Name: "End.Ending.NotContinued", Op: string(OpEnd),
		Path: []string{"mutation", "ending", "not_continued"}},
	{Name: "End.Ending.SpentSessions", Op: string(OpEnd),
		Path: []string{"mutation", "ending", "spent_sessions"}},
	{Name: "End.Ending.Unstarted", Op: string(OpEnd),
		Path: []string{"mutation", "ending", "unstarted"}},
	{Name: fieldMedia, Op: string(OpCapture), Path: []string{"mutation", "media"}},
	{Name: "Capture.Trimmed", Op: string(OpCapture), Path: []string{"mutation", "trimmed"}},
	{Name: "End.Ending.Summary", Op: string(OpEnd),
		Path: []string{"mutation", "ending", "summary"}},
	{Name: "End.Ending.Summary.Place", Op: string(OpEnd),
		Path: []string{"mutation", "ending", "summary", "place"}},
	{Name: fieldArchiveBytes, Op: string(OpCapture),
		Path: []string{"mutation", "archive_bytes"}},
	{Name: fieldPlainBytes, Op: string(OpCapture),
		Path: []string{"mutation", "plain_bytes"}},
	{Name: fieldKeptOn, Op: string(OpEnd),
		Path: []string{"mutation", "ending", "kept_on"}},
	{Name: "End.Ending.DeliveredAlso", Op: string(OpEnd),
		Path: []string{"mutation", "ending", "delivered_also"}},
	{Name: "End.Ending.HandedTo", Op: string(OpEnd),
		Path: []string{"mutation", "ending", "handed_to"}},
	{Name: fieldEndItem, Op: string(OpEnd), Path: []string{"mutation", "work_item"}},
	{Name: fieldWorkedFor, Op: string(OpEnd), Path: []string{"mutation", "worked_for"}},
	{Name: fieldWorkedWords, Op: string(OpEnd), Path: []string{"mutation", "worked_for", "words_of"}},
	{Name: "Begin.Emails", Op: string(OpBegin), Path: []string{"mutation", "emails"}},
	{Name: "Capture.Emails", Op: string(OpCapture), Path: []string{"mutation", "emails"}},
	{Name: "End.Emails", Op: string(OpEnd), Path: []string{"mutation", "emails"}},
	{Name: fieldFollowUpEmails, Op: string(OpFollowUpSet), Path: []string{"mutation", "emails"}},
	{Name: opHarnessApplyField, Path: []string{"op"},
		Equals: string(OpHarnessApply)},
	{Name: opHarnessRemoveField, Path: []string{"op"},
		Equals: string(OpHarnessRemove)},
	{Name: opHarnessRemoveEntry, Path: []string{"op"},
		Equals: string(OpHarnessRemoveEntry)},
	{Name: opBoxArchiveField, Path: []string{"op"},
		Equals: string(OpBoxArchive)},
	{Name: fieldShedPlans, Op: string(OpCapture),
		Path: []string{"mutation", "shed_plans"}},
	{Name: opPlansResetField, Path: []string{"op"},
		Equals: string(OpPlansReset)},
	{Name: fieldHarnessExecutable,
		Path: []string{"mutation", "put", "executable"}},
	{Name: fieldHarnessUnloaded,
		Path: []string{"mutation", "put", "unloaded"}},
	{Name: fieldHarnessBinary,
		Path: []string{"mutation", "put", "binary"}},
	{Name: fieldHarnessLeftSize,
		Path: []string{"mutation", "left_out", "files", "size"}},
	{Name: fieldHarnessLeftConfig,
		Path: []string{"mutation", "left_out", "files", "config"}},
	{Name: fieldHarnessLeftEntry,
		Path: []string{"mutation", "left_out", "files", "entry"}},
	{Name: fieldHarnessAsOf, Op: string(OpHarnessApply),
		Path: []string{"mutation", "as_of"}},
	{Name: fieldHarnessWide, Path: []string{"mutation", "wide"}},
	{Name: fieldHarnessConfig, Path: []string{"mutation", "put", "kind"},
		Equals: string(executorkeep.FileConfig)},
	{Name: fieldUnmergedConfig, Path: []string{"mutation", "unmerged", "kind"},
		Equals: string(executorkeep.FileConfig)},
	{Name: fieldUnmerged, Path: []string{"mutation", "unmerged"}},
	{Name: fieldUnmergedAgain, Path: []string{"mutation", "unmerged_again"}},
	{Name: fieldUnmergedGone, Path: []string{"mutation", "unmerged_gone"}},
	{Name: fieldUnmergedYielded, Path: []string{"mutation", "unmerged_yielded"}},
	{Name: fieldSaved, Path: []string{"mutation", "saved"}},
	{Name: fieldByPerson, Path: []string{"mutation", "by_person"}},
	{Name: fieldBoxArchiveMemory, Op: string(OpBoxArchive),
		Path: []string{"mutation", "memory_launch"}},
	{Name: fieldBoxArchiveHeld, Op: string(OpBoxArchive), Path: []string{"mutation", "held"}},
	{Name: opFollowUpSetField, Path: []string{"op"},
		Equals: string(OpFollowUpSet)},
	{Name: opFollowUpCancelField, Path: []string{"op"},
		Equals: string(OpFollowUpCancel)},
	{Name: opFollowUpFiredField, Path: []string{"op"},
		Equals: string(OpFollowUpFired)},
	{Name: fieldFollowUpItem, Op: string(OpFollowUpSet), Path: []string{"mutation", "work_item"}},
	{Name: fieldFollowUpAsked, Op: string(OpFollowUpSet), Path: []string{"mutation", "asked"}},
	{Name: fieldFollowUpWords, Op: string(OpFollowUpSet),
		Path: []string{"mutation", "working_for", "words_of"}},
	{Name: fieldFollowUpFreed, Op: string(OpFollowUpSet), Path: []string{"mutation", "asked", "freed"}},
	statelog.GatesField(string(OpGeneration)),
	statelog.RowsField(string(OpGeneration)),
}

// OpKind is what a record does.
type OpKind string

// The ops an executor record can carry.
const (
	// OpBegin records a turn's first read of its conversation and the base
	// that read froze, which the turn's row then holds against every
	// release but a retirement while the turn keeps no session of its own,
	// on its conversation's subject.
	OpBegin OpKind = "begin"

	// OpCapture names a new object for a live turn's session, on its
	// conversation's subject.
	OpCapture OpKind = "capture"

	// OpEnd stamps how a turn ended and tombstones it, on its
	// conversation's subject: terminal.
	OpEnd OpKind = "end"

	// OpDelete removes one turn's row and tombstone past the retention, on
	// its conversation's subject, or a removed seat's record of its removal
	// past the retention, on the seat's subject.
	OpDelete OpKind = "delete"

	// OpSeatDelete removes every row a removed seat holds, on the seat's
	// subject.
	OpSeatDelete OpKind = "seat_delete"

	// OpEviction is a node's eviction from this log, or its readmission.
	OpEviction OpKind = "eviction"

	// OpGeneration is a reanchor's record.
	OpGeneration OpKind = "generation"

	// OpBarrier is the read index's payload-free append.
	OpBarrier OpKind = "barrier"

	// OpTrimmed is the trim's payload-free record that removes the anchors
	// below a floor (ADR-0080).
	OpTrimmed OpKind = "trimmed"

	// OpHarnessApply applies a turn's diff of a seat's harness files onto
	// what is kept, merged by the writer, naming what it left out, on the
	// harness's subject.
	OpHarnessApply OpKind = "harness_apply"

	// OpHarnessRemove removes one of a seat's harness files, and the
	// entries of its harness's indexes that name it.
	OpHarnessRemove OpKind = "harness_remove"

	// OpHarnessRemoveEntry removes one entry of a seat's harness file, and
	// the entries of its harness's indexes that name the file where none of
	// its entries is left.
	OpHarnessRemoveEntry OpKind = "harness_remove_entry"

	// OpBoxArchive names, takes or releases the sealed box a turn left
	// ([BoxArchive]), on its conversation's subject.
	OpBoxArchive OpKind = "box_archive"

	// OpPlansReset is a person's reset of a conversation's plans
	// ([PlansReset]), on its conversation's subject: every session its turns
	// read before it restores without its plans.
	OpPlansReset OpKind = "plans_reset"

	// OpFollowUpSet records a follow-up a seat scheduled of its own seat
	// ([FollowUpSet]), on the seat's subject, so a seat's follow-ups are
	// decided from one snapshot and its pending cap holds under a race.
	OpFollowUpSet OpKind = "followup_set"

	// OpFollowUpCancel takes one pending follow-up off, at the seat's or a
	// person's ask ([FollowUpCancel]), on the seat's subject.
	OpFollowUpCancel OpKind = "followup_cancel"

	// OpFollowUpFired records the engine's fire of a follow-up
	// ([FollowUpFired]), on the seat's subject: a one-shot is done, a
	// recurrence moves to its next fire.
	OpFollowUpFired OpKind = "followup_fired"
)

// OpKinds are every op, in the order they are documented.
var OpKinds = []OpKind{
	OpBegin, OpCapture, OpEnd, OpDelete, OpSeatDelete, OpEviction, OpGeneration, OpBarrier,
	OpTrimmed, OpHarnessApply, OpHarnessRemove, OpHarnessRemoveEntry,
	OpBoxArchive, OpPlansReset, OpFollowUpSet, OpFollowUpCancel, OpFollowUpFired,
}

// Valid reports whether an op off the wire is one this build knows.
func (o OpKind) Valid() bool { return slices.Contains(OpKinds, o) }

// RecordEnvelope decodes WHATEVER THE RECORD NEEDS, before that is asked.
//
// Its EIGHT keys are reserved at the top level of the format for its life: a
// later build may add fields beside them and may never repurpose one. They
// are every strict domain's eight, so an operator reading two logs reads one
// shape.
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

	// CreatedAt is the writer's own clock. It rides the record for an
	// operator reading the log and is NEVER written to a row: every instant
	// a row records of its own is the broker's.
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
// envelope alone: a node's eviction, by its kind.
func (e RecordEnvelope) InstallsGate() bool { return e.Subject.Kind.InstallsGate() }

// readByEveryBuild reports a record every build must read: a gate, the
// barrier, the trim's trimmed record and a reanchor's generation. None may
// carry a versioned field. An older node retains what it cannot read, and a
// trimmed record it retained is every anchor it names kept on that node.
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

	// The actor, as iam.ActorFor records a principal: the name BARE, its
	// kind, and the credential it acted through. The engine writes every
	// record here on nobody's behalf but its own, as `system`.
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
		return RecordEnvelope{}, fmt.Errorf("executordomain: decode the record "+
			"envelope: %w", err)
	}
	if err := env.Subject.Validate(); err != nil {
		return RecordEnvelope{}, err
	}
	return env, nil
}

// Decode is the SECOND pass, and it refuses a record needing a field this build
// does not read ([statelog.UnreadError]). It returns the envelope alongside the
// error whenever the envelope itself decoded, because that is the case the
// applier retains.
func Decode(payload []byte) (MutationRecord, error) {
	env, err := DecodeEnvelope(payload)
	if err != nil {
		return MutationRecord{}, err
	}
	if unread := versionedFields.Unread(env.Needs); len(unread) > 0 {
		return MutationRecord{RecordEnvelope: env}, &statelog.UnreadError{
			Domain: "executordomain", Subject: env.Subject.String(), Fields: unread,
		}
	}
	var rec MutationRecord
	extra, err := jsoncarry.Decode(payload, &rec, recordFields)
	if err != nil {
		return MutationRecord{RecordEnvelope: env}, fmt.Errorf("executordomain: "+
			"decode the record on %s: %w", env.Subject, err)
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
		return nil, fmt.Errorf("executordomain: encode the record on %s: %w", rec.Subject, err)
	}
	needs, err := versionedFields.Stamp(string(rec.Op), data, rec.Needs, rec.readByEveryBuild())
	if err != nil {
		return nil, fmt.Errorf("executordomain: stamp the record on %s: %w", rec.Subject, err)
	}
	if slices.Equal(needs, rec.Needs) {
		return data, nil
	}
	rec.Needs = needs
	if data, err = jsoncarry.Encode(rec, rec.Extra); err != nil {
		return nil, fmt.Errorf("executordomain: encode the record on %s: %w", rec.Subject, err)
	}
	return data, nil
}

// recordFields is every top-level name this build writes, read off the
// struct's own tags so a name missing here is not decoded into the struct AND
// carried as unknown.
var recordFields = jsoncarry.Names(MutationRecord{})
