package executordomain

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/statelog"
)

// The typed payloads, one per (kind, op). A record carries its complete new
// values, all decided by the writer, never a rule for computing them, so a
// replay from zero reproduces the rows and the applier stays a pure function
// of the record and the rows. IDs travel as text: an id a decoder refused
// would stall the log rather than be dropped deterministically by the applier.

// Capture names a new object for a live turn's session, every field read by
// the writer off the run it captured, so the next launch can restore the
// session, check its archive layout and map its paths onto its own box.
type Capture struct {
	// Handle is the seat's handle and Turn the turn's (run's) id: the row's
	// key. ConversationKey is the conversation's key, empty for a turn that
	// had none, and WorkKey the unit of work the turn was dispatched for.
	Handle          string `json:"handle"`
	Turn            string `json:"turn"`
	ConversationKey string `json:"conversation_key,omitempty"`
	WorkKey         string `json:"work_key,omitempty"`

	// Harness is the harness that wrote the session (`claude-code`,
	// `opencode`), HarnessVersion the version it reported, and SessionID its
	// own id for the session.
	Harness        string `json:"harness"`
	HarnessVersion string `json:"harness_version,omitempty"`
	SessionID      string `json:"session_id"`

	// Entry is the providers.llm entry the session ran under, as an identity
	// naming no credential (internal/providers/llm/harness's
	// Provider.EntryID): a launch under another entry continues it only on a
	// harness measured to send a resumed session's calls on its launch's
	// route (internal/sandbox's EntryContinues). "" where the capture's
	// launch recorded none.
	Entry string `json:"entry,omitempty"`

	// Object, ObjectHash and ObjectSize name the sealed object the session
	// was uploaded into before this record was decided; ContentKey is the
	// keyring key it is sealed under (what a rotation counts); ArchiveFormat
	// is the archive's layout version, checked before anything is unpacked.
	Object        string `json:"object"`
	ObjectHash    string `json:"object_hash"`
	ObjectSize    int64  `json:"object_size"`
	ContentKey    string `json:"content_key"`
	ArchiveFormat int    `json:"archive_format"`

	// Media is every media object the session's frames name, the turn's
	// whole set, which replaces the one its row named: none for a session
	// kept whole, which keeps the record readable by an older build.
	Media []CaptureMedia `json:"media,omitempty"`

	// ArchiveBytes is the archive the session restores to, every member at
	// each frame naming it: what [SessionStore.Open] budgets the text
	// object's read for, open while each streams. Set exactly where Media
	// is: a session kept whole is its object's own archive.
	ArchiveBytes int64 `json:"archive_bytes,omitempty"`

	// PlainBytes is the plaintext the session's archive expands to, as its
	// take read it: what a resume of it loads, which the node's memory weighs
	// its run by. 0 to [executorkeep.SessionPlainMaxBytes], zero where the
	// take stated none.
	PlainBytes int64 `json:"plain_bytes,omitempty"`

	// LaunchSeq and CaptureSeq are the capture's ordinals (its launch, and
	// its place among that launch's captures). A pair not newer than the
	// row's writes nothing, so a late capture never rolls a session back.
	LaunchSeq  int64 `json:"launch_seq"`
	CaptureSeq int64 `json:"capture_seq"`

	// Home and Workspace are the writer box's absolute paths, which the next
	// launch's brief maps onto its own.
	Home      string `json:"home,omitempty"`
	Workspace string `json:"workspace,omitempty"`

	// ContextTokens is the whole input, cache included, of the last request
	// the session's harness sent its model as its transcript recorded it
	// (zero where none): what a continuing launch resends first, so its
	// budget floor. Interrupted says the harness was cut off, so the
	// transcript may end mid-call: a continuing launch restores it over any
	// copy its box holds and says so in its brief.
	//
	// They outlive the run record, which goes with the turn. Both are
	// omitted at their zero, which keeps a capture recording neither
	// readable by an older build ([versionedFields]).
	ContextTokens int64 `json:"context_tokens,omitempty"`
	Interrupted   bool  `json:"interrupted,omitempty"`

	// Trimmed says the session's pack cut it, past the bound, to what its
	// harness's resume loads: the history before its newest compaction is not
	// in the object, which every reader of the row says.
	Trimmed bool `json:"trimmed,omitempty"`

	// ShedPlans is the plan files the session's pack left out, largest first,
	// to keep it within the bound once its record was cut
	// ([executorkeep.ShedPlans]): every reader of the row names them. Nil
	// where none were.
	ShedPlans *executorkeep.ShedPlans `json:"shed_plans,omitempty"`

	// ReadThrough is the packed log position the turn's first launch read
	// its conversation's head at (zero where none), and Absorbs the turns
	// that read handed out ([Head.Absorbs]): exactly what the turn's `end`
	// absorbs. A turn the read left out was never shown to this one, so it
	// stays for the next. Both are kept from the first capture carrying a
	// read, because later launches read the turn's own row, not the head.
	ReadThrough int64    `json:"read_through,omitempty"`
	Absorbs     []string `json:"absorbs,omitempty"`

	// Emails is what the turn holds of its agent's emails beside those of its own conversation
	// (internal/executorkeep's EmailHeld), and so the session does. An older build that dropped it
	// would show the session to every turn of the seat, so it retains the record ([versionedFields]).
	Emails executorkeep.EmailHeld `json:"emails,omitempty"`

	// SeenRemoval is the position of the seat's last removal this capture's
	// decide saw ([SeatDelete]), zero where none. A capture landing after a
	// removal it did not see writes nothing: a turn with no row at the
	// removal has no tombstone to refuse it.
	SeenRemoval int64 `json:"seen_removal,omitempty"`

	// SeatBudget is the most object bytes the seat may hold once this
	// capture lands: the company's `max_bytes_per_seat`, carried here so
	// every node applies the one number the writer read.
	SeatBudget int64 `json:"seat_budget"`
}

// CaptureMedia is one media object a capture names: the digest its session's
// frames name it by, and the sealed object holding the member. A FRESH one
// was uploaded for this capture; a CARRIED one is an object the turn's own
// row, or the base that row holds, already names, which the apply finds there
// live or refuses the capture (ADR-0027's amendment "a session's media,
// carried").
type CaptureMedia struct {
	Digest     string `json:"digest"`
	Object     string `json:"object"`
	ObjectHash string `json:"object_hash"`
	ObjectSize int64  `json:"object_size"`
	ContentKey string `json:"content_key"`
	Carried    bool   `json:"carried,omitempty"`
}

// Begin records a turn's first read of its conversation and the base it froze:
// the session the turn's launches continue until it keeps its own. The first
// launch publishes it once, under [BeginOpID], as soon as the run record that
// froze the read exists (internal/sandbox's Coordinator.recordBegin).
//
// The base is held by the turn's own row, never a record about the base: only
// a row is weighed by every release in log order. While the row names the
// base, is live and has no capture, no release takes it ([held]).
type Begin struct {
	// Handle, Turn, ConversationKey and WorkKey are the turn's. A begin
	// always has a conversation: a turn with none read no head.
	Handle          string `json:"handle"`
	Turn            string `json:"turn"`
	ConversationKey string `json:"conversation_key"`
	WorkKey         string `json:"work_key,omitempty"`

	// ReadThrough is the packed position the head was read at ([Head.Position]),
	// and Absorbs the turns that read handed out that the turn was told of:
	// what its end absorbs once it has landed a capture ([Capture.ReadThrough]).
	ReadThrough int64    `json:"read_through"`
	Absorbs     []string `json:"absorbs,omitempty"`

	// BaseTurn is the head the read named (empty where none), and BaseObject
	// and BaseHash the session its row named then. The apply holds the base
	// only while that row still names exactly that session; otherwise the
	// row is written holding nothing.
	BaseTurn   string `json:"base_turn,omitempty"`
	BaseObject string `json:"base_object,omitempty"`
	BaseHash   string `json:"base_hash,omitempty"`

	// Emails is what the turn holds of its agent's emails as it begins, beyond its own
	// conversation's ([Capture.Emails]).
	Emails executorkeep.EmailHeld `json:"emails,omitempty"`

	// SeenRemoval is [Capture.SeenRemoval] for the begin: one decided before a
	// removal of its seat it did not see writes nothing once it lands after.
	SeenRemoval int64 `json:"seen_removal,omitempty"`
}

// End records how a turn ended, and is terminal.
type End struct {
	Handle          string `json:"handle"`
	Turn            string `json:"turn"`
	ConversationKey string `json:"conversation_key,omitempty"`
	WorkKey         string `json:"work_key,omitempty"`

	// AskExcerpt is what the turn was asked, redacted and then cut to
	// [AskExcerptMaxBytes] (executorkeep.Excerpt).
	AskExcerpt string `json:"ask_excerpt,omitempty"`

	Ending executorkeep.Ending `json:"ending"`

	// WorkItem is the reference of the work item the turn was charged to, ""
	// for none, and WorkedFor whom it worked for, nil where its end could not
	// say. A run of the seat carried on later is told of the turn by either
	// ([Reader.EndedSince]).
	WorkItem  string                  `json:"work_item,omitempty"`
	WorkedFor *executorkeep.WorkedFor `json:"worked_for,omitempty"`

	// Served is every OTHER conversation the turn served, by key: each whose
	// wake its run read (ADR-3065), at most [MaxServed], none twice, never the
	// turn's own. Each then reads the turn's row as a turn of its own that
	// read it as this end applied (package doc, "A turn serves every
	// conversation its run read").
	Served []string `json:"served,omitempty"`

	// Emails is what the turn held of its agent's emails in the end ([Capture.Emails]).
	Emails executorkeep.EmailHeld `json:"emails,omitempty"`

	// SeenRemoval is [Capture.SeenRemoval] for the end, except that the end
	// still applies to a row the removal did not take (one a capture of the
	// seat's next tenure wrote since).
	SeenRemoval int64 `json:"seen_removal,omitempty"`
}

// Delete removes one turn's row and tombstone past the retention, on the
// conversation's subject. It applies only if the row's last instant (end, else
// newest capture, else begin, else tombstone) is at or before Cutoff, so a turn
// captured since the duty nominated it stays.
//
// On a seat's subject (no turn, no conversation) it retires the seat's removal
// record ([SeatDelete]) once past the cutoff, when no record decided before
// the removal can still land.
type Delete struct {
	Handle          string    `json:"handle"`
	Turn            string    `json:"turn"`
	ConversationKey string    `json:"conversation_key,omitempty"`
	Cutoff          time.Time `json:"cutoff"`
}

// SeatDelete removes every row a seat holds here, after the company removed
// the seat, tombstones the turns that had not ended, and records the position
// it applied at, which every later capture or end of the seat is held to
// ([Capture.SeenRemoval]).
type SeatDelete struct {
	Handle string `json:"handle"`
}

// HarnessFiles is every record of a seat's harness files (package doc, "A
// seat's harness files"): the files it writes whole and the paths it removes,
// each decided by the writer from one snapshot of the set, so the apply writes
// the rows it names and the merge never runs twice.
type HarnessFiles struct {
	// Handle and Harness are the set's: the record's subject.
	Handle  string `json:"handle"`
	Harness string `json:"harness"`

	// Turn is the provenance of the turn whose capture an apply is, which
	// its entries name ([HarnessPut.Entries]); nil on every other op.
	Turn *executorkeep.TurnProvenance `json:"turn,omitempty"`

	// Put is every file written, each whole, and Remove every path
	// removed: none twice, and never one path in both.
	Put    []HarnessPut `json:"put,omitempty"`
	Remove []string     `json:"remove,omitempty"`

	// LeftOut is what an apply did not keep, named ([executorkeep.LeftOuts]).
	LeftOut executorkeep.LeftOuts `json:"left_out,omitzero"`

	// Unmerged is each text an apply left out that is kept beside the set, for a
	// run to merge or a person to read, UnmergedAgain each one kept already that it
	// lost again, and UnmergedGone each the record drops: for newer ones, since the
	// file says the same, or for a person. UnmergedYielded is each of those that went for
	// a newer one, merged by nobody and deleted by nobody: a job that still has it leaves
	// it again ([HarnessSavedFile]'s Unkept).
	Unmerged      []HarnessUnmerged     `json:"unmerged,omitempty"`
	UnmergedAgain []HarnessUnmergedText `json:"unmerged_again,omitempty"`
	UnmergedGone  []HarnessUnmergedText `json:"unmerged_gone,omitempty"`

	UnmergedYielded []HarnessUnmergedText `json:"unmerged_yielded,omitempty"`

	// Saved is what the record says of its job's saved copies, nil for a job that
	// saves nothing while it runs.
	Saved *HarnessSaved `json:"saved,omitempty"`

	// ByPerson is that a person deleted what Remove names: no run writes one back but
	// by writing it again, and no text of one is kept for a run to merge.
	ByPerson bool `json:"by_person,omitempty"`

	// AsOf is the instant a late apply's change is of, its capture's filing
	// ([HarnessTurn.FiledAt]); zero on every other record, whose change is of
	// the instant it lands at.
	AsOf time.Time `json:"as_of,omitzero"`

	// Wide is whether the record writes or removes more files, or holds more keyed
	// entries, than a build that doesn't read this field applies ([HarnessFiles.isWide]):
	// said, since what a record needs is judged by its fields and no count.
	Wide bool `json:"wide,omitempty"`

	// SeenRemoval is [Capture.SeenRemoval] for the set: a record decided
	// before a removal of its seat it did not see writes nothing landing
	// after it.
	SeenRemoval int64 `json:"seen_removal,omitempty"`
}

// isWide is what [HarnessFiles.Wide] says of the record's files.
func (p HarnessFiles) isWide() bool {
	keyed := 0
	for _, put := range p.Put {
		for _, group := range put.Entries {
			for _, key := range group.Keys {
				if key != "" {
					keyed++
				}
			}
		}
	}
	return len(p.Put) > harnessNarrowFiles || len(p.Remove) > harnessNarrowFiles || keyed > harnessNarrowEntries
}

// HarnessPut is one file a record writes whole: its content inline, or the
// sealed object holding it where the record had no room ([HarnessInlineMaxBytes]).
type HarnessPut struct {
	Path   string                `json:"path"`
	Kind   executorkeep.FileKind `json:"kind"`
	Format string                `json:"format"`

	// Digest is the content's SHA-256 ([executorkeep.FileDigest]) and Size
	// its length.
	Digest string `json:"digest"`
	Size   int64  `json:"size"`

	// Executable is whether it is kept with its executable bit
	// ([executorkeep.MergeExecutable]).
	Executable bool `json:"executable,omitempty"`

	// Unloaded is whether its harness keeps it and never loads it
	// ([HarnessFile.Unloaded]).
	Unloaded bool `json:"unloaded,omitempty"`

	// Binary is whether it is a store its harness's row declares, kept whole
	// in its object and never inline ([HarnessFile.Binary]).
	Binary bool `json:"binary,omitempty"`

	// Content is the file inline; empty where Object names it.
	Content string `json:"content,omitempty"`

	// Object, ObjectHash, ObjectSize and ContentKey name the sealed object
	// holding the content ([HarnessAAD]); empty where it is inline.
	Object     string `json:"object,omitempty"`
	ObjectHash string `json:"object_hash,omitempty"`
	ObjectSize int64  `json:"object_size,omitempty"`
	ContentKey string `json:"content_key,omitempty"`

	// Entries is every entry the file holds, grouped by the turn that wrote
	// it ("" for one written whole by the record's actor): the complete set,
	// which replaces the file's entries.
	Entries []HarnessEntries `json:"entries"`
}

// HarnessEntries is the keys of a file's entries one turn wrote.
type HarnessEntries struct {
	Turn string   `json:"turn,omitempty"`
	Keys []string `json:"keys"`
}

// Inline reports whether the put carries its content rather than an object.
func (f HarnessPut) Inline() bool { return f.Object == "" }

// BoxArchive names, takes or releases the sealed box a turn left (ADR-0204),
// on its conversation's subject. Its writers wait until every reader reads
// [BoxArchiveNeeds].
//
// NAME writes the turn's row ([executorkeep.BoxArchiveRow]) while the turn's
// session row still names a session, then releases the seat's oldest archives
// while they pass Budget together. TAKE records By as the next turn restoring
// it, where the row names Object, By is live and continues this turn's session
// (its row's base), and the row is held as Held says: By's launch found that
// holder over. RELEASE removes the row where it names Object and is held so, for
// Reason. Each writes nothing where the rows no longer admit it.
type BoxArchive struct {
	Handle          string `json:"handle"`
	Turn            string `json:"turn"`
	ConversationKey string `json:"conversation_key"`

	Act BoxArchiveAct `json:"act"`

	// Object is the sealed archive's key, and on a name its digest and size.
	Object     string `json:"object"`
	ObjectHash string `json:"object_hash,omitempty"`
	ObjectSize int64  `json:"object_size,omitempty"`

	// A name's: what the row records ([executorkeep.BoxArchiveRow]), and the
	// seat's budget as the revision the fleet runs states it, which every
	// node applies alike.
	Base     executorkeep.BoxBase `json:"base,omitempty"`
	BaseKey  string               `json:"base_key,omitempty"`
	ImageID  string               `json:"image_id,omitempty"`
	Harness  string               `json:"harness,omitempty"`
	Cell     string               `json:"cell,omitempty"`
	Setup    string               `json:"setup,omitempty"`
	BoxSince time.Time            `json:"box_since,omitzero"`
	Budget   int64                `json:"budget,omitempty"`

	// LeftOut and LeftOutMore are a name's: what its box's scan removed.
	LeftOut     []string `json:"left_out,omitempty" untrusted:"name"`
	LeftOutMore int      `json:"left_out_more,omitempty"`

	// MemoryLaunch is a name's: the digest of its box's last launch's memory
	// record ([executorkeep.BoxArchiveRow.MemoryLaunch]).
	MemoryLaunch string `json:"memory_launch,omitempty"`

	// By is a take's next turn, or a return's; Reason a release's.
	By     string                  `json:"by,omitempty"`
	Reason executorkeep.BoxRelease `json:"reason,omitempty"`

	// Held is every take's and return's, and a release's of a box some turn holds.
	Held *BoxHeld `json:"held,omitempty"`
}

// BoxHeld is who held a sealed box as an act's writer read its row, and what the row
// counts from the act on: ONE OBJECT, so one row of the field table, for all an act on
// a held box arrives with. A return is the act no build without it knows, and always
// carries it.
type BoxHeld struct {
	// By is the turn that held the box, "" for none, on a take or a release: held by any
	// other by then, the act writes nothing, so one that lands late changes nothing of
	// what a later turn does with the box. A return's holder is its own turn, which it
	// names already.
	By string `json:"by,omitempty"`

	// Tries is what the row counts from a take or a return on
	// ([executorkeep.BoxArchiveRow.Tries]).
	Tries int `json:"tries,omitempty"`
}

// holder is the turn the act's writer read as the box's, "" for none.
func (p BoxArchive) holder() string {
	if p.Held == nil {
		return ""
	}
	return p.Held.By
}

// counted is the restores the act leaves counted on the row.
func (p BoxArchive) counted() int {
	if p.Held == nil {
		return 0
	}
	return max(p.Held.Tries, 0)
}

// PlansReset is a person's reset of a conversation's plans, on its
// conversation's subject, written once every reader reads [PlanResetNeeds]:
// every session a turn of it read before the record restores without its plans.
// The person is the record's actor; Turn is the one they named, for the audit.
type PlansReset struct {
	Handle          string `json:"handle"`
	ConversationKey string `json:"conversation_key"`
	Turn            string `json:"turn"`
}

// FollowUpSet is a follow-up a seat scheduled of its own seat (package doc, "A
// seat's follow-ups"), on the seat's subject, written once every reader reads
// [FollowUpNeeds], and naming its work item, its order, whose words it came with
// and a person's word that goes along once every one reads [FollowUpItemNeeds],
// [FollowUpAskedNeeds], [FollowUpWordsNeeds] and [FollowUpFreedNeeds]. The seat is
// the record's actor.
// Next is the first fire as the writer computed it from At or the cron in Timezone
// ("" is UTC), since the applier reads no zone database; Until ends a recurrence.
type FollowUpSet struct {
	Handle          string `json:"handle"`
	ID              string `json:"id"`
	Turn            string `json:"turn"`
	ConversationKey string `json:"conversation_key,omitempty"`
	// Task is the seat's own words to its later turn, which may carry what
	// it read.
	Task       string            `json:"task" untrusted:"fence"`
	At         time.Time         `json:"at,omitzero"`
	Cron       string            `json:"cron,omitempty"`
	Timezone   string            `json:"timezone,omitempty"`
	Until      time.Time         `json:"until"`
	WorkingFor *types.WorkingFor `json:"working_for,omitempty"`
	// WorkItem is the work item the scheduling turn was on, nil for none.
	WorkItem *types.WorkItem `json:"work_item,omitempty"`
	// Asked is who asked for the scheduling turn's work, zero where that is
	// not kept ([NewFollowUp.Asked]).
	Asked types.Asked `json:"asked,omitzero"`
	// Emails is what the scheduling turn held of its agent's emails, which Task may say
	// ([Capture.Emails]).
	Emails executorkeep.EmailHeld `json:"emails,omitempty"`
	Next   time.Time              `json:"next"`
}

// FollowUpCancel takes one of a seat's pending follow-ups off, on the seat's
// subject; who asked is the record's actor.
type FollowUpCancel struct {
	Handle string `json:"handle"`
	ID     string `json:"id"`
}

// FollowUpFired is the engine's fire of a follow-up, on the seat's subject:
// Fire the instant it stood for and Label its fire label. Next is the
// recurrence's next fire as the writer computed it, zero where the follow-up
// is done (a one-shot, or a recurrence past its until).
type FollowUpFired struct {
	Handle string    `json:"handle"`
	ID     string    `json:"id"`
	Fire   time.Time `json:"fire"`
	Label  string    `json:"label"`
	Next   time.Time `json:"next,omitzero"`
}

// BoxArchiveAct is what a [BoxArchive] record does.
type BoxArchiveAct string

const (
	// BoxArchiveName names a new sealed box.
	BoxArchiveName BoxArchiveAct = "name"
	// BoxArchiveTake records the next turn restoring it.
	BoxArchiveTake BoxArchiveAct = "take"
	// BoxArchiveReturn gives it back from a turn whose restore came to no job, for
	// the conversation's next.
	BoxArchiveReturn BoxArchiveAct = "return"
	// BoxArchiveRelease takes its row off.
	BoxArchiveRelease BoxArchiveAct = "release"
)

// BoxArchiveActs are every act this build names.
var BoxArchiveActs = []BoxArchiveAct{BoxArchiveName, BoxArchiveTake, BoxArchiveReturn, BoxArchiveRelease}

// Valid reports whether a is one this build names.
func (a BoxArchiveAct) Valid() bool { return slices.Contains(BoxArchiveActs, a) }

// Eviction is a node's eviction from this log, or its readmission. As a gate
// it may carry no versioned field, so its shape only grows by addition.
type Eviction struct {
	NodeID string `json:"node_id"`

	EvictedBy string    `json:"evicted_by,omitempty"`
	EvictedAt time.Time `json:"evicted_at"`

	// Readmitted makes this the inverse commit rather than a delete, so a
	// node evicted, readmitted and evicted again reads correctly.
	Readmitted bool `json:"readmitted,omitempty"`

	// Stands is where the evicted node stood as this was written ([statelog.Standings.Gone]).
	// An older build applies the record without it.
	Stands *statelog.PeerStands `json:"stands,omitempty"`

	// Past is what the gate was decided without, for whoever reads it: no applier goes by it ([statelog.GatePast]).
	Past *statelog.GatePast `json:"past,omitempty"`
}

// Generation is a reanchor's record: this log was recreated, and every
// position below this generation is comparable and safely stale.
type Generation struct {
	Generation  uint32    `json:"generation"`
	By          string    `json:"by,omitempty"`
	PrevHighest uint64    `json:"prev_highest,omitempty"`
	StreamAt    time.Time `json:"stream_created_at"`

	// From is the generations of this log the re-anchored rows went through, nil from a
	// build that doesn't say, and GivenUp whose rows the operator accepted losing ([statelog.Decided]).
	From    []uint32           `json:"from,omitempty"`
	GivenUp []statelog.GivenUp `json:"given_up,omitempty"`

	// Gates is what it says of the node gates on its log ([statelog.Decided]).
	Gates statelog.DecidedGates `json:"gates,omitzero"`

	// Rows is every reanchor those rows stand after, this one first ([statelog.Decided]).
	Rows []statelog.ReanchoredRows `json:"rows,omitempty"`
}

// DecodeMutation reads the typed payload for one record. It dispatches on
// (kind, op) alone, so an unknown pair is an error naming both, not a nil
// payload the applier would read as an empty change.
func DecodeMutation(rec MutationRecord) (any, error) {
	k, op := rec.Subject.Kind, rec.Op
	switch {
	case k == KindConversation && op == OpBegin:
		return decodePayload[Begin](rec)
	case k == KindConversation && op == OpCapture:
		return decodePayload[Capture](rec)
	case k == KindConversation && op == OpEnd:
		return decodePayload[End](rec)
	case k == KindConversation && op == OpDelete:
		return decodePayload[Delete](rec)
	case k == KindConversation && op == OpBoxArchive:
		return decodePayload[BoxArchive](rec)
	case k == KindConversation && op == OpPlansReset:
		return decodePayload[PlansReset](rec)
	case k == KindSeat && op == OpSeatDelete:
		return decodePayload[SeatDelete](rec)
	case k == KindSeat && op == OpDelete:
		return decodePayload[Delete](rec)
	case k == KindSeat && op == OpFollowUpSet:
		return decodePayload[FollowUpSet](rec)
	case k == KindSeat && op == OpFollowUpCancel:
		return decodePayload[FollowUpCancel](rec)
	case k == KindSeat && op == OpFollowUpFired:
		return decodePayload[FollowUpFired](rec)
	case k == KindHarness && (op == OpHarnessApply || op == OpHarnessRemove || op == OpHarnessRemoveEntry):
		return decodePayload[HarnessFiles](rec)
	case k == KindEviction && op == OpEviction:
		return decodePayload[Eviction](rec)
	case k == KindGeneration && op == OpGeneration:
		return decodePayload[Generation](rec)
	case k == KindBarrier && op == OpBarrier, k == KindTrimmed && op == OpTrimmed:
		// The two payload-free records: nil is their value, not an
		// absence; the applier's case for each writes nothing here.
		return nil, nil
	}
	return nil, fmt.Errorf("executordomain: no payload shape for (%s, %s): a "+
		"record's kind and op together name its payload, and a pair this build "+
		"does not know is a newer peer's record rather than an empty one", k, op)
}

// decodePayload reads one typed payload.
func decodePayload[T any](rec MutationRecord) (T, error) {
	var out T
	if len(rec.Mutation) == 0 {
		return out, fmt.Errorf("executordomain: the record on %s carries no "+
			"payload, and (%s, %s) needs one", rec.Subject, rec.Subject.Kind, rec.Op)
	}
	if err := json.Unmarshal(rec.Mutation, &out); err != nil {
		return out, fmt.Errorf("executordomain: decode the %s payload on %s: %w",
			rec.Op, rec.Subject, err)
	}
	return out, nil
}

// EncodeBarrier renders the read index's payload-free append (the framework
// owns when, the domain owns the record's shape). An op id is refused: it
// would become the broker's message id, and a repeat in the duplicate window
// is answered from the dedupe cache with no quorum round trip, the one claim
// a barrier must never fake.
func EncodeBarrier(env statelog.Envelope) ([]byte, error) {
	if env.Kind != statelog.BarrierKind {
		return nil, fmt.Errorf("executordomain: %q is not a barrier envelope", env.Kind)
	}
	if env.OpID != "" {
		return nil, fmt.Errorf("executordomain: a barrier carries no op id and " +
			"this one has one: an op id becomes a message id, and a duplicate " +
			"acknowledgement is served with no quorum round trip at all")
	}
	return Encode(MutationRecord{
		RecordEnvelope: RecordEnvelope{
			Subject: BarrierSubject(), Op: OpBarrier,
			Scope: ScopeSet{Subject: true}, Gen: env.Gen,
		},
	})
}

// EncodeTrimmed renders the trim's trimmed record ([statelog.TrimmedEnvelope],
// ADR-0080) as a record this domain's applier decodes (the framework owns when,
// what it removes and its floor; the domain owns the record's shape).
//
// The writer travels, unlike a barrier's: the record removes rows, so the
// eviction gate must be able to drop an evicted node's. No op id: it would
// become a message id and a ledger row nothing resolves. The floor is checked
// here at the write, not in [Subject.Validate], which the read path runs too:
// a refusal there would stop the applier on every node.
func EncodeTrimmed(env statelog.Envelope) ([]byte, error) {
	if env.Kind != statelog.TrimmedKind || env.Subject.Kind != statelog.TrimmedKind {
		return nil, fmt.Errorf("executordomain: a %q envelope on %q is not a trimmed record",
			env.Kind, env.Subject)
	}
	if env.OpID != "" {
		return nil, fmt.Errorf("executordomain: a trimmed record carries no op id and " +
			"this one has one: an op id becomes a message id and a ledger row nothing " +
			"resolves")
	}
	floor, err := statelog.TrimmedFloor(Domain{}.Stream().Name, env.Subject)
	if err != nil {
		return nil, fmt.Errorf("executordomain: %w", err)
	}
	return Encode(MutationRecord{
		RecordEnvelope: RecordEnvelope{
			Subject: TrimmedSubject(floor), Op: OpTrimmed,
			Scope: ScopeSet{Subject: true}, Gen: env.Gen, Writer: env.Writer,
		},
	})
}
