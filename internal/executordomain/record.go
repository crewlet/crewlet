package executordomain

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

// RecordVersion is the record shape THIS BUILD can decode, never the version it
// stamps: [Encode] stamps the LOWEST version that reads the record, from
// [versionedFields], which says what each version added. It moves ONLY with
// that table, exactly to its highest version. A record above it is RETAINED
// rather than skipped (the framework's deferral contract), so a rolling upgrade
// reduces coverage rather than causing an outage.
const RecordVersion = workedForVersion

// baseRecordVersion is version 1, the base format.
const baseRecordVersion = 1

// wentOnVersion stamps an end that says its turn went on past its row's session
// ([executorkeep.Ending.WentOn]). An older build retains it: applied without it,
// its row would read as holding all the turn did.
const wentOnVersion = 4

// servedVersion stamps an end that names the other conversations its turn
// served ([End.Served]). An older build retains it: applied without its served
// rows, the conversations would read an older head on that node alone.
const servedVersion = 5

// entryVersion stamps a capture that names the providers.llm entry its
// session ran under ([Capture.Entry]). An older build retains it: applied
// without the entry, its row would let a launch under another entry continue
// the session on that node alone.
const entryVersion = 6

// notContinuedVersion stamps an end that says why its unkept capture was not
// kept ([executorkeep.Unkept.Loss]) or what its turn's runs did not continue
// ([executorkeep.Ending.NotContinued]). An older build retains it: applied
// without them, its readers would say a session was lost with no reason.
const notContinuedVersion = 7

// spentSessionsVersion stamps an end that names the sessions its turn's
// launches spent, each with its loss ([executorkeep.Ending.SpentSessions]),
// which the apply retires and keeps the loss of on each row. An older build
// retains it: applied without them, its rows would go on naming sessions no
// launch can continue.
const spentSessionsVersion = 8

// mediaVersion stamps a capture that names its session's media objects
// ([Capture.Media]), which the apply names on the turn's media rows. An older
// build retains it: applied without them, its row would name a text object
// whose frames no media row of its estate names, and its collector would
// delete the media under a session the fleet still keeps.
const mediaVersion = 9

// trimmedVersion stamps a capture whose archive its pack cut to what its
// harness's resume loads ([Capture.Trimmed]). An older build retains it:
// applied without it, its row would show the session as whole, and its
// readers would not say the history before the cut is gone.
const trimmedVersion = 10

// summaryVersion stamps an end that names the newest summary a box read of
// its turn kept ([executorkeep.Ending.Summary]), which the apply names on the
// turn's summary row. An older build retains it: applied without it, its
// estate would name no summary the collector keeps, and read none.
const summaryVersion = 11

// summaryPlaceVersion stamps an end whose summary names the capture whose
// stamp first named it ([executorkeep.Summary.Place]), which the apply keeps on
// the turn's summary row. An older build retains it: applied without it, its
// row would name a summary no reader can tell newer than a capture or not.
const summaryPlaceVersion = 12

// archiveBytesVersion stamps a capture naming media that states the archive its
// restore hands a box, every member at each frame naming it
// ([Capture.ArchiveBytes]), which the apply keeps on the turn's row. An older
// build retains it: applied without it, its row would budget the read of the
// session's frames for each member once, and a member they name again would
// stream past that read's deadline.
const archiveBytesVersion = 13

// plainBytesVersion stamps a capture that states the plaintext its archive
// expands to ([Capture.PlainBytes]), which the apply keeps on the turn's row.
// An older build retains it: applied without it, its row would weigh a launch
// continuing the session at the plaintext bound rather than at its size.
// Written only once every node applying the log reads it (internal/engine's
// executorPlainRead, statelog.Readers), so a rolling upgrade defers no capture.
const plainBytesVersion = 14

// keptOnVersion stamps an end naming the node that kept its turn's box
// ([executorkeep.Ending.KeptOn]), which the apply keeps on the turn's row. An
// older build retains it: applied without it, its row would not say where the
// box is, and the next turn launched elsewhere would not be told. Written only
// once every node applying the log reads it (internal/engine's
// executorMediaReaders, statelog.Readers), so a rolling upgrade defers no end.
const keptOnVersion = 15

// harnessVersion stamps every record of a seat's harness files ([OpHarnessApply],
// [OpHarnessRemove], [OpHarnessRemoveEntry]). An older build
// retains each: it has no rows to apply one to, and its seat's later records
// wait behind it (the seat is every such record's scope, [harnessScope]).
const harnessVersion = 16

// HarnessRecordVersion is the highest version a record of a seat's harness
// files applied in order is stamped at: the op's own ([harnessVersion]) or, where
// it writes an executable, an unloaded or a binary file, sizes one left out, is
// wide, or keeps or drops an unmerged text, that field's ([harnessExecutableVersion],
// [harnessUnloadedVersion], [harnessBinaryVersion], [harnessWideVersion],
// [harnessUnmergedVersion]). A late apply's is
// [HarnessLateRecordVersion].
// Exported for the gate that writes any of them only once every node applying the
// log reads them all (statelog.Readers), so a rolling upgrade defers none of a
// seat's records behind one.
const HarnessRecordVersion = max(harnessVersion, harnessExecutableVersion, harnessUnloadedVersion,
	harnessBinaryVersion, harnessWideVersion, harnessUnmergedVersion)

// HarnessLateRecordVersion is the highest version a late apply's record is stamped
// at: any other apply's, since it may write whatever one writes, or its own field's
// ([harnessAsOfVersion]).
const HarnessLateRecordVersion = max(HarnessRecordVersion, harnessAsOfVersion)

// boxArchiveVersion stamps every record of a sealed box ([OpBoxArchive],
// [BoxArchive]). An older build retains it: applied without it, its estate
// would name no archive, and its collector would delete the object a next
// turn restores from. Written only once every node applying the log reads it
// (internal/sandbox's SessionPolicy.BoxArchiveRead, from statelog.Readers), so
// a rolling upgrade defers no record.
const boxArchiveVersion = 17

// shedPlansVersion stamps a capture whose pack shed plan files to keep its
// session within the bound ([Capture.ShedPlans]), which the apply keeps on the
// turn's row. An older build retains it: applied without it, its row would show
// the session's plans as whole, and its readers would not say which were left
// out. Written only once every node applying the log reads it
// (internal/sandbox's SessionPolicy.ShedRead, from statelog.Readers): a node
// still reading 17 would hold the capture, and its seat's continuation with
// it, so until then a shed pack is kept as a version 17 capture naming no
// shed, and the node that took it logs the files.
const shedPlansVersion = 18

// planResetVersion stamps a person's reset of a conversation's plans
// ([OpPlansReset]). An older build retains it: applied without it, its next
// turn would restore plans a person reset. Written only once every node
// applying the log reads it (statelog.Readers, internal/engine's reset port),
// so a rolling upgrade defers none of a conversation's records behind one.
const planResetVersion = 19

// harnessExecutableVersion stamps a record writing a harness file that is
// executable ([HarnessPut.Executable]), which the apply keeps on the file's
// row. An older build retains it: applied without it, its row would say the
// file is not, and a launch restoring from it would hand the run a skill whose
// script does not run. Gated as [HarnessRecordVersion] is.
const harnessExecutableVersion = 20

// boxArchiveMemoryVersion stamps a sealed box's name carrying the digest of
// its last launch's memory record ([BoxArchive.MemoryLaunch]), which the apply
// keeps on the archive's row. An older build retains it: applied without it,
// its row would name no record, and no restore from it would be taken. Gated
// as [BoxArchiveVersion] is.
const boxArchiveMemoryVersion = 21

// followUpVersion stamps every record of a follow-up a seat schedules of its
// own seat ([OpFollowUpSet], [OpFollowUpCancel], [OpFollowUpFired]). An older
// build retains each: it has no rows to apply one to, and the seat's later
// records wait behind it (the seat is every such record's scope). Written only
// once every node applying the log reads it (statelog.Readers, internal/engine's
// follow-up port), so a rolling upgrade defers none of a seat's records.
const followUpVersion = 22

// harnessUnloadedVersion stamps a record writing a harness file its harness
// never loads ([HarnessPut.Unloaded]), which the apply keeps on the file's row.
// An older build retains it: applied without it, its row would say the file
// is loaded, and a writer reading that row would never give its room to a
// file the harness loads. Gated as [HarnessRecordVersion] is.
const harnessUnloadedVersion = 23

// deliveredAlsoVersion stamps an end naming every further surface its turn's
// reply was owed on ([executorkeep.Ending.DeliveredAlso]). An older build
// retains it: applied without them, its row would say the turn owed its head
// writer alone, and the next turn would be told so.
const deliveredAlsoVersion = 24

// harnessBinaryVersion stamps a record writing a harness file that is a store
// ([HarnessPut.Binary]), or naming a left-out file with its size, a text file's
// included ([executorkeep.LeftOut.Size]), which the apply keeps on their rows.
// An older build retains it: applied without it, its row would hold a store as
// text, which its restore would refuse as not the content the row names and its
// view would hand a model, or a left-out file unsized. Gated as
// [HarnessRecordVersion] is.
const harnessBinaryVersion = 25

// harnessAsOfVersion stamps a late apply's record, which says the instant its
// change is of ([HarnessFiles.AsOf]). An older build retains it: applied without
// it, its rows would call the change newer than every take before the apply, and
// a writer there would hold a later capture back for it. Gated at
// [HarnessLateRecordVersion].
const harnessAsOfVersion = 26

// harnessWideVersion stamps a record of more files or entries than the builds before
// it hold in a set ([HarnessFiles.Wide]). Each of those refuses such a record as it
// applies it and writes no row, so its rows would part from the others' for good: it
// retains the record instead. Gated as [HarnessRecordVersion] is.
const harnessWideVersion = 27

// harnessNarrowFiles and harnessNarrowEntries are the most files a record writes, or
// removes, and the most keyed entries it holds, that a build before
// [harnessWideVersion] applies. THEY NEVER MOVE with a set's bounds: raised again,
// those take a field and a version of their own.
const (
	harnessNarrowFiles   = 256
	harnessNarrowEntries = 512
)

// unstartedVersion stamps an end that says how many runs in a row could not
// start in a session ([executorkeep.Ending.Unstarted]), which the conversation's
// next turn reads off the row. An older build retains it: applied without it,
// a session no run can start in would fail every turn there.
const unstartedVersion = 28

// harnessUnmergedVersion stamps a record that keeps a text its take left out, or
// loses again or drops one it kept ([HarnessFiles.Unmerged],
// [HarnessFiles.UnmergedAgain], [HarnessFiles.UnmergedGone]). An older build retains
// it: applied without it, its rows would lack the text for good, and no run or person
// would be handed it there. Gated as [HarnessRecordVersion] is.
const harnessUnmergedVersion = 29

// followUpItemVersion stamps a follow-up naming the work item its scheduling
// turn was on ([FollowUpSet.WorkItem]), which the apply keeps on its row. An
// older build retains it: applied without it, its row would say the follow-up is
// about no work, and a fire read from that row would be charged to none. Named
// only once every node applying the log reads it (statelog.Readers,
// internal/engine's follow-up port), so a rolling upgrade defers none of a
// seat's records.
const followUpItemVersion = 30

// workedForVersion stamps an end naming the work item its turn was charged to
// ([End.WorkItem]) or whom it worked for ([End.WorkedFor]), which the apply
// keeps on the turn's row. An older build retains it: applied without them, its
// row would be missing from the turns ended on that item, and say that whom the
// turn worked for is not recorded. Nearly every end carries both, so they are
// written only once every node applying the log reads them (internal/sandbox's
// SessionPolicy.WorkedForRead, from statelog.Readers), and a rolling upgrade
// defers no end.
const workedForVersion = 31

// FollowUpRecordVersion is what every follow-up record is stamped at but one
// naming its work item, exported for the gate that writes one only once every
// reader reads it.
const FollowUpRecordVersion = followUpVersion

// FollowUpItemRecordVersion is what a follow-up naming its work item is stamped
// at, exported for the gate that names it only once every reader reads it.
const FollowUpItemRecordVersion = followUpItemVersion

// PlanResetRecordVersion is what a plan reset is stamped at, exported for the
// gate that writes one only once every reader reads it.
const PlanResetRecordVersion = planResetVersion

// BoxArchiveVersion is the highest version a sealed box's record is stamped
// at: the op's own ([boxArchiveVersion]) or, for a name carrying its memory
// record's digest, that field's ([boxArchiveMemoryVersion]). Exported for the
// gate that archives a box only once every reader reads them all.
const BoxArchiveVersion = max(boxArchiveVersion, boxArchiveMemoryVersion)

// WorkedForEndVersion is what an end naming its turn's work item or whom it
// worked for is stamped at, exported for the gate that writes them only once
// every reader reads them.
const WorkedForEndVersion = workedForVersion

// KeptOnEndVersion is what an end naming the node that kept its box is stamped
// at, exported for the gate that writes the field only once every reader reads
// it.
const KeptOnEndVersion = keptOnVersion

// ShedCaptureVersion is what a capture naming the plan files its pack shed is
// stamped at, exported for the gate that keeps a shed only once every reader
// reads it.
const ShedCaptureVersion = shedPlansVersion

// PlainCaptureVersion is what a capture stating its plaintext is stamped at,
// exported for the gate that writes the field only once every reader reads it.
const PlainCaptureVersion = plainBytesVersion

// MediaCaptureVersion is what a capture naming media is stamped at: the
// highest version of the fields every such capture carries ([mediaVersion],
// [archiveBytesVersion]). Exported so a take keeps its media apart only once
// every node applying the log reads it (internal/engine's executorMediaRead,
// statelog.Readers): a node reading the media and not the archive's size
// retains every such capture all the same.
const MediaCaptureVersion = max(mediaVersion, archiveBytesVersion)

// GateRecordVersion is the version every gate-installing record carries, FOR
// EVER: a node's eviction, the one gate here. A field such a record needs that
// it cannot have belongs somewhere else.
const GateRecordVersion = 1

// versionedFields is every field an executor record has gained since the base
// format, and the version a reader must be at to apply a record carrying it.
// Adding one is a row here, [RecordVersion] moved to its version, and a
// conformance candidate that carries it (statelog_test.go's carrying).
//
// A FIELD NO TAG HAS SHIPPED STILL GETS ITS ROW: an older build in a rolling
// upgrade would fault on it or apply around it, holding rows no upgraded node
// holds; with the row it retains the record until it can apply it. A field's
// row is its own whatever rides beside it (LastWord rides only beside WentOn).
// A NEW OP IS A VALUE of a key every record carries, so its row names the key
// and the value: `op` alone would stamp every record. Each field is omitted at
// its zero, so a record that sets none stays readable by every build.
var versionedFields = statelog.RecordFields{
	{Name: "RecordEnvelope.Op begin", Since: 2, Path: []string{"op"}, Equals: string(OpBegin)},
	{Name: "Capture.ContextTokens", Since: 2, Op: string(OpCapture), Path: []string{"mutation", "context_tokens"}},
	{Name: "Capture.Interrupted", Since: 2, Op: string(OpCapture), Path: []string{"mutation", "interrupted"}},
	{Name: "End.Ending.WentOn", Since: wentOnVersion, Op: string(OpEnd),
		Path: []string{"mutation", "ending", "went_on"}},
	{Name: "End.Ending.LastWord", Since: wentOnVersion, Op: string(OpEnd),
		Path: []string{"mutation", "ending", "last_word"}},
	{Name: "End.Served", Since: servedVersion, Op: string(OpEnd), Path: []string{"mutation", "served"}},
	{Name: "Capture.Entry", Since: entryVersion, Op: string(OpCapture), Path: []string{"mutation", "entry"}},
	{Name: "End.Ending.Unkept.Loss", Since: notContinuedVersion, Op: string(OpEnd),
		Path: []string{"mutation", "ending", "unkept", "loss"}},
	{Name: "End.Ending.NotContinued", Since: notContinuedVersion, Op: string(OpEnd),
		Path: []string{"mutation", "ending", "not_continued"}},
	{Name: "End.Ending.SpentSessions", Since: spentSessionsVersion, Op: string(OpEnd),
		Path: []string{"mutation", "ending", "spent_sessions"}},
	{Name: "End.Ending.Unstarted", Since: unstartedVersion, Op: string(OpEnd),
		Path: []string{"mutation", "ending", "unstarted"}},
	{Name: "Capture.Media", Since: mediaVersion, Op: string(OpCapture), Path: []string{"mutation", "media"}},
	{Name: "Capture.Trimmed", Since: trimmedVersion, Op: string(OpCapture), Path: []string{"mutation", "trimmed"}},
	{Name: "End.Ending.Summary", Since: summaryVersion, Op: string(OpEnd),
		Path: []string{"mutation", "ending", "summary"}},
	{Name: "End.Ending.Summary.Place", Since: summaryPlaceVersion, Op: string(OpEnd),
		Path: []string{"mutation", "ending", "summary", "place"}},
	{Name: "Capture.ArchiveBytes", Since: archiveBytesVersion, Op: string(OpCapture),
		Path: []string{"mutation", "archive_bytes"}},
	{Name: "Capture.PlainBytes", Since: plainBytesVersion, Op: string(OpCapture),
		Path: []string{"mutation", "plain_bytes"}},
	{Name: "End.Ending.KeptOn", Since: keptOnVersion, Op: string(OpEnd),
		Path: []string{"mutation", "ending", "kept_on"}},
	{Name: "End.Ending.DeliveredAlso", Since: deliveredAlsoVersion, Op: string(OpEnd),
		Path: []string{"mutation", "ending", "delivered_also"}},
	{Name: "End.WorkItem", Since: workedForVersion, Op: string(OpEnd), Path: []string{"mutation", "work_item"}},
	{Name: "End.WorkedFor", Since: workedForVersion, Op: string(OpEnd), Path: []string{"mutation", "worked_for"}},
	{Name: "RecordEnvelope.Op harness_apply", Since: harnessVersion, Path: []string{"op"},
		Equals: string(OpHarnessApply)},
	{Name: "RecordEnvelope.Op harness_remove", Since: harnessVersion, Path: []string{"op"},
		Equals: string(OpHarnessRemove)},
	{Name: "RecordEnvelope.Op harness_remove_entry", Since: harnessVersion, Path: []string{"op"},
		Equals: string(OpHarnessRemoveEntry)},
	{Name: "RecordEnvelope.Op box_archive", Since: boxArchiveVersion, Path: []string{"op"},
		Equals: string(OpBoxArchive)},
	{Name: "Capture.ShedPlans", Since: shedPlansVersion, Op: string(OpCapture),
		Path: []string{"mutation", "shed_plans"}},
	{Name: "RecordEnvelope.Op plans_reset", Since: planResetVersion, Path: []string{"op"},
		Equals: string(OpPlansReset)},
	{Name: "HarnessFiles.Put.Executable", Since: harnessExecutableVersion,
		Path: []string{"mutation", "put", "executable"}},
	{Name: "HarnessFiles.Put.Unloaded", Since: harnessUnloadedVersion,
		Path: []string{"mutation", "put", "unloaded"}},
	{Name: "HarnessFiles.Put.Binary", Since: harnessBinaryVersion,
		Path: []string{"mutation", "put", "binary"}},
	{Name: "HarnessFiles.LeftOut.Files.Size", Since: harnessBinaryVersion,
		Path: []string{"mutation", "left_out", "files", "size"}},
	{Name: "HarnessFiles.AsOf", Since: harnessAsOfVersion, Op: string(OpHarnessApply),
		Path: []string{"mutation", "as_of"}},
	{Name: "HarnessFiles.Wide", Since: harnessWideVersion, Path: []string{"mutation", "wide"}},
	{Name: "HarnessFiles.Unmerged", Since: harnessUnmergedVersion, Op: string(OpHarnessApply),
		Path: []string{"mutation", "unmerged"}},
	{Name: "HarnessFiles.UnmergedAgain", Since: harnessUnmergedVersion, Op: string(OpHarnessApply),
		Path: []string{"mutation", "unmerged_again"}},
	{Name: "HarnessFiles.UnmergedGone", Since: harnessUnmergedVersion,
		Path: []string{"mutation", "unmerged_gone"}},
	{Name: "BoxArchive.MemoryLaunch", Since: boxArchiveMemoryVersion, Op: string(OpBoxArchive),
		Path: []string{"mutation", "memory_launch"}},
	{Name: "RecordEnvelope.Op followup_set", Since: followUpVersion, Path: []string{"op"},
		Equals: string(OpFollowUpSet)},
	{Name: "RecordEnvelope.Op followup_cancel", Since: followUpVersion, Path: []string{"op"},
		Equals: string(OpFollowUpCancel)},
	{Name: "RecordEnvelope.Op followup_fired", Since: followUpVersion, Path: []string{"op"},
		Equals: string(OpFollowUpFired)},
	{Name: "FollowUpSet.WorkItem", Since: followUpItemVersion, Op: string(OpFollowUpSet),
		Path: []string{"mutation", "work_item"}},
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

// RecordEnvelope decodes at EVERY version, BEFORE V is consulted.
//
// Its EIGHT keys are reserved at the top level of the format for its life: a
// later version may add fields beside them and may never repurpose one. They
// are every strict domain's eight, so an operator reading two logs reads one
// shape.
type RecordEnvelope struct {
	// V is the record version.
	V int `json:"v"`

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
	// BYTES when the version is above this build's.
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

// ErrFutureVersion reports a record a newer build wrote. It carries the
// SUBJECT because the caller is the deferral arm, which files it under one.
type ErrFutureVersion struct {
	Got     int
	Want    int
	Subject Subject
}

func (e *ErrFutureVersion) Error() string {
	return fmt.Sprintf("executordomain: the record on %s is version %d and this "+
		"build reads %d: it is RETAINED at its position rather than skipped, and "+
		"reprocessed by a build that knows the shape", e.Subject, e.Got, e.Want)
}

// DecodeEnvelope is the FIRST pass, and it never fails on version.
func DecodeEnvelope(payload []byte) (RecordEnvelope, error) {
	var env RecordEnvelope
	if err := json.Unmarshal(payload, &env); err != nil {
		return RecordEnvelope{}, fmt.Errorf("executordomain: decode the record "+
			"envelope: %w", err)
	}
	if env.V <= 0 {
		return RecordEnvelope{}, fmt.Errorf("executordomain: a record carries "+
			"version %d: every record states its version, and one that does not "+
			"cannot be told apart from a newer build's", env.V)
	}
	if err := env.Subject.Validate(); err != nil {
		return RecordEnvelope{}, err
	}
	return env, nil
}

// Decode is the SECOND pass, and it may refuse on version. It returns the
// envelope alongside the error whenever the envelope itself decoded, because
// that is the case the applier retains.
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
		return MutationRecord{RecordEnvelope: env}, fmt.Errorf("executordomain: "+
			"decode the record on %s: %w", env.Subject, err)
	}
	rec.Extra = extra
	return rec, nil
}

// Encode renders a record, carrying back whatever a newer build wrote, and
// stamps it with the lowest version that reads it.
//
// A ZERO VERSION IS "STAMP IT": every writer leaves V unset. A set version is
// kept (a relay keeps its writer's) and refused when it is below what the
// record carries. A record every build must read is refused whenever it
// carries a versioned field at all.
func Encode(rec MutationRecord) ([]byte, error) {
	stamp := rec.V == 0
	if stamp {
		rec.V = baseRecordVersion
	}
	data, err := jsoncarry.Encode(rec, rec.Extra)
	if err != nil {
		return nil, fmt.Errorf("executordomain: encode the record on %s: %w",
			rec.Subject, err)
	}
	minimum, err := versionedFields.Minimum(string(rec.Op), data)
	if err != nil {
		return nil, fmt.Errorf("executordomain: stamp the record on %s: %w",
			rec.Subject, err)
	}
	switch {
	case rec.readByEveryBuild() && minimum > baseRecordVersion:
		return nil, fmt.Errorf("executordomain: the %s record on %s must be "+
			"readable by every build for ever, and it carries %s, so a field it "+
			"needs belongs somewhere else", rec.Op, rec.Subject,
			strings.Join(versionedFields.Carried(string(rec.Op), data), ", "))
	case rec.V >= minimum:
	case stamp:
		rec.V = minimum
		if data, err = jsoncarry.Encode(rec, rec.Extra); err != nil {
			return nil, fmt.Errorf("executordomain: encode the record on %s: %w",
				rec.Subject, err)
		}
	default:
		return nil, fmt.Errorf("executordomain: the %s record on %s is stamped "+
			"version %d and carries %s: a build reading %d would decode it, drop "+
			"what it has no field for and apply the rest; leave the version unset "+
			"and the encoder stamps the lowest one that reads it", rec.Op,
			rec.Subject, rec.V, strings.Join(versionedFields.Carried(string(rec.Op), data), ", "),
			rec.V)
	}
	return data, nil
}

// recordFields is every top-level name this build writes, read off the
// struct's own tags so a name missing here is not decoded into the struct AND
// carried as unknown.
var recordFields = jsoncarry.Names(MutationRecord{})
