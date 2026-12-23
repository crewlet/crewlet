package executorkeep

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/secrets"
)

// THE BOUNDS ON WHAT IS KEPT. The executor log's writer is where a value is
// refused (or, for prose, cut) before it is published, and the pieces that
// capture and restore sessions stop at the same numbers: so each is declared
// once, here, where both read it (see the package doc).
const (
	// SessionMaxBytes bounds one captured session's TEXT, before it is
	// sealed: a harness's transcript and its sidecars, packed, less the large
	// payloads a take keeps apart, which [SessionKeptMaxBytes] bounds with it;
	// a take keeping none apart holds its whole archive to it.
	//
	// FORTY-EIGHT MEBIBYTES: one whole 20 MiB PDF read inline (40.13 MiB, gzip
	// level 7) beside about 8 MiB of work; a text session meets
	// [SessionPlainMaxBytes] first. A capture or restore streams it a chunk at
	// a time ([secrets.StreamChunkBytes]), the store keeps [SealedMaxBytes],
	// pinned against objstore.RecordWithin in internal/objstore/references.
	SessionMaxBytes = 48 << 20

	// CompletedWorkMaxBytes and BlockedOnMaxBytes bound the reviewer's
	// account of what landed and the executor's evidence of what stopped a
	// blocked round: a paragraph each, four kibibytes, cut on a rune
	// boundary. They are model-written prose the next turn reads as the
	// ending of this one, so the cut is marked rather than silent.
	CompletedWorkMaxBytes = 4 << 10
	BlockedOnMaxBytes     = 4 << 10

	// StopReasonMaxBytes and FailureMaxBytes bound a stop's reason (a
	// person's sentence or two) and the engine's guard or loss account (one
	// of its own sentences).
	StopReasonMaxBytes = 1 << 10
	FailureMaxBytes    = 1 << 10

	// UnkeptReasonMaxBytes bounds why the turn's newest capture was not kept
	// ([Unkept]): the engine's sentence, quoting the refusal it met, as a
	// failure's account does.
	UnkeptReasonMaxBytes = 1 << 10

	// SpentMaxSessions bounds [Ending.SpentSessions]. EIGHT: a launch names at most
	// two sessions (the one it continued, the one its script started beside it), so
	// four launches of one turn that each spent theirs, past what a reviewer lets a
	// turn do.
	SpentMaxSessions = 8

	// WordMaxBytes bounds the ending's engine words: the reviewer's
	// decision, the surface a reply was delivered to and the engine's own
	// answer outcome. Each is a short identifier the engine chooses, so one
	// longer than this is refused rather than cut.
	WordMaxBytes = 32

	// DeliveredMaxSurfaces bounds the surfaces an ending names a reply owed on
	// ([Ending.DeliveredTo] and [Ending.DeliveredAlso] together): the answers a
	// turn can owe, internal/sandbox's MaxOwedAnswers, which a test there
	// holds it to, so an ending names every one.
	DeliveredMaxSurfaces = 33

	// NodeIDMaxBytes bounds the node an ending names as keeping its turn's
	// box ([Ending.KeptOn]): the longest id a node runs under (config's
	// node id pattern, held to this by its TestANodeIDFitsTheExecutorLog).
	NodeIDMaxBytes = 64

	// WorkItemMaxBytes bounds the reference of the work item an end names
	// (a tracker's word and the item's id there): an id is a UUID or a vendor's
	// short key, and a turn on one longer is recorded as on none
	// ([WorkItemWithin]).
	WorkItemMaxBytes = 256

	// ActorMaxBytes bounds who stopped a turn: a seat's handle, a person's
	// login or a machine's `kind:name`, each at most iam.MaxLogin, with
	// room for the kind.
	ActorMaxBytes = 128

	// HarnessVersionMaxBytes bounds the harness's version as the box
	// reported it, and SessionIDMaxBytes the harness's own session id:
	// Claude Code's is a UUID, OpenCode's a `ses_` prefix and twenty-six
	// characters. The executor log refuses a row past either, and the
	// sandbox holds what a box names to the same bounds where its runner
	// reads the box and again as a launch's record is published
	// (sandbox.ValidRelease, sandbox.ValidSessionID): declared here, the
	// leaf both read, because the sandbox links no state log.
	HarnessVersionMaxBytes = 64
	SessionIDMaxBytes      = 128

	// TurnIDMaxBytes bounds a turn's id (a 36-byte UUIDv7) and HarnessMaxBytes
	// the harness's name as the box reported it.
	//
	// PathMaxBytes bounds the writer box's home and workspace paths, which a
	// resumed launch maps onto its own box: the engine's are a few dozen
	// bytes, and a kibibyte admits a seat's own image without a path no box
	// would mount.
	//
	// HERE, BESIDE THE VERSION'S AND THE SESSION ID'S, for their reason: the
	// executor log refuses a row past any of them, and the sandbox holds a
	// capture's stamp to the same bounds first (sandbox.SessionCapture.Bounded).
	TurnIDMaxBytes  = 64
	HarnessMaxBytes = 32
	PathMaxBytes    = 1024

	// EntryMaxBytes bounds the providers.llm entry a session ran under, an
	// identity of 32 hex characters (internal/providers/llm/harness's
	// Provider.EntryID): twice that, so the bound is never what refuses a
	// well-formed one.
	EntryMaxBytes = 64
)

// SealedMaxBytes is the largest object a session is stored as: an archive of
// [SessionMaxBytes] sealed under a keyring key of the longest id a sealed
// stream can name. Every object is uploaded under this limit, and it is what
// the object store's pacing is held to.
var SealedMaxBytes = secrets.SealedStreamSize(SessionMaxBytes,
	strings.Repeat("k", secrets.MaxStreamKeyIDBytes))

const (
	// SessionKeptMaxBytes bounds what one capture keeps in all: its archive's
	// text object and every media object it names ([MediaObject]), before
	// they are sealed. The log refuses a capture past it, sealed
	// ([KeptSealedMaxBytes]).
	//
	// NINETY-FOUR MEBIBYTES, ruled with the drain of crewlet/crewlet#2020:
	// a take of a session at it, its scrub spool drained into its sealed
	// spools, peaks at 95.15 MiB before its objects' seal headers and
	// members, inside one take's room (internal/sandbox's takeRoomBytes,
	// 96.23 MiB); 95 MiB would leave them under a tenth of a mebibyte. Two
	// whole-file Claude Code reads (80.3 MiB kept) fit beside 13.7 MiB of text.
	SessionKeptMaxBytes = 94 << 20

	// MediaMaxCount bounds the media objects one capture names. THIRTY-TWO:
	// each object begun costs a whole objstore.MiBPace of its upload's
	// pace, sixteen minutes at the cap, and about 8 KiB of record.
	MediaMaxCount = 32
)

// SessionPlansMaxBytes bounds the plan and task text one read of a
// session's plans hands out: what the API node reads, through
// executorread, of the archive the executor log names, as it reads the
// transcript (internal/api/queries' executor_session), so it is the
// transcript's page bound (sandbox/executor's TranscriptMaxBytes, which a
// test holds it to). The pack carries them whole within [SessionMaxBytes],
// shedding the largest first only past it ([ShedPlans]);
// a seat's read of plans pages or cuts to ToolAnswerBytes (64 KiB), as
// builtin sessions.go does.
const SessionPlansMaxBytes = 1 << 20

// KeptSealedMaxBytes is the most a capture's objects hold together, and so
// the most any one of its media objects holds: [SessionKeptMaxBytes] sealed,
// and the header and last chunk's tag each of [MediaMaxCount] more objects
// adds. It is what a media object is uploaded under and what the object
// store's pacing is held to for a capture's uploads.
var KeptSealedMaxBytes = KeptSealedFor(SessionKeptMaxBytes)

// KeptSealedFor is what a capture keeping n bytes in all holds sealed, its
// objects at the most there may be ([KeptSealedMaxBytes]).
func KeptSealedFor(n int64) int64 {
	key := strings.Repeat("k", secrets.MaxStreamKeyIDBytes)
	return secrets.SealedStreamSize(n, key) + MediaMaxCount*secrets.SealedStreamSize(0, key)
}

// KeptPaceMiB is the store's pace units (objstore.PaceFor, a mebibyte begun
// each) a capture at the kept bound uploads in all: [KeptSealedMaxBytes]
// begun, and one more for each of [MediaMaxCount] objects beside the text,
// since Σ⌈sᵢ⌉ ≤ ⌈Σsᵢ⌉ + k for k+1 objects. 127. The take's media are paced
// to it and its keep is budgeted at it (internal/sandbox's
// SessionKeepBudget), so the two rise together; one object's pace alone would
// leave a capture near the bound room for none of its media.
var KeptPaceMiB = (KeptSealedMaxBytes+objstore.MiB-1)/objstore.MiB + MediaMaxCount

// GzipMostBytes is the most Go's gzip writes of n bytes it cannot shrink, at
// any level, in one member: flate stores such input as it came, five bytes of
// header to a block, and its levels end a block of literals at 32 KiB (seven
// to nine) or 64 KiB (one to six); counted here at 16 KiB, twice as often as
// any does, beside the member's own [GzipMemberBytes]. On 48 MiB of random
// bytes level seven writes 7,700 bytes more than it was given and one 3,865;
// internal/sandbox/executor's spool test holds it at the spool's level.
func GzipMostBytes(n int64) int64 {
	const block = 16 << 10
	return n + (n+block-1)/block*5 + GzipMemberBytes
}

// GzipMemberBytes is what one gzip member adds to its data: its 10-byte header,
// its 8-byte trailer and flate's last empty block, five.
const GzipMemberBytes = 10 + 8 + 5

// SpoolMembersMostBytes is the most a take's scrub spool adds in gzip members
// past its first: one for each unit that outgrows the 64 KiB a way of it is
// held in, and so at most one for each 64 KiB of the 256 MiB of plaintext a
// reading reads, each [GzipMemberBytes]: 92 KiB. A unit that writes more than
// it reads opens more, which the take's room then counts, closed.
// internal/sandbox/executor's wayRoomBytes and scrubPlainMax are those bounds,
// which its test holds together with these.
const SpoolMembersMostBytes = (256<<20/(64<<10) + 1) * GzipMemberBytes

// SpoolSegmentBytes is the size of each file a take's scrub spool is written
// in, which its second reading removes as it reads past it, so the sealed
// spools write into the room the scrub's gives back (internal/sandbox's
// takeRoomBytes). ONE MEBIBYTE: a take's drain holds at most one file it has
// read, so this is the drain's peak overhead, beside the store's and the box
// read's pace unit (objstore.MiB); 94 files a take at [SessionKeptMaxBytes]
// cost nothing a disk notices, and a smaller file only opens more.
const SpoolSegmentBytes = objstore.MiB

// StoreMaxBytes bounds a take's session stores and their write-ahead logs
// together as the archive holds them (internal/sandbox/executor's
// storerebuild.go), and the copy of one it rebuilds, whose page count the
// driver holds to it. [SessionPlainMaxBytes]: a store is plaintext the take
// reads, whatever it packs to, so a session whose store is all the take reads
// still rebuilds, and its copy is kept within [SessionKeptMaxBytes] packed.
const StoreMaxBytes = SessionPlainMaxBytes

// StoreLogMaxBytes is the most a rebuilt copy's write-ahead log holds before
// it is checkpointed into the copy: FOUR MEBIBYTES, four of the spool's files,
// so the log adds a sliver beside the copy and the checkpoints that empty it
// stay few.
const StoreLogMaxBytes = 4 << 20

// StoreCopyBytes is the most a store and its log of n bytes rebuild into: the
// copy and the copy's log together, between rows, and each file alone, at
// any instant (the rebuild's file-size limit): as much as the store, 3/64 of
// it again and the copy's log's slack ([StoreLogMaxBytes]). The log holds a
// row's pages each as a frame, the page and a 24-byte header, and a page is
// 512 bytes at least, so a row as large as the store takes 24/512 of it more
// in the log (a 40 MiB row at 512-byte pages: a log of 42 MiB, measured).
func StoreCopyBytes(n int64) int64 { return n + n*3/64 + StoreLogMaxBytes }

// StoreRebuildBytes is the disk a store and its log of n bytes take to
// rebuild: the two written out for the driver to read, and the copy and the
// copy's log, each up to [StoreCopyBytes]. Both may near it at once: a
// checkpoint writes the log's pages, a row's past the slack among them, into
// the copy while the log still holds them, so one row as large as the store
// takes three times it and its frame headers.
func StoreRebuildBytes(n int64) int64 { return n + 2*StoreCopyBytes(n) }

// StoreRoomBytes is what a store at [StoreMaxBytes] takes to rebuild, the
// room every rebuild on a node shares (internal/sandbox's rebuildRoomBytes):
// 800 MiB.
var StoreRoomBytes = StoreRebuildBytes(StoreMaxBytes)

// StoreRebuildBaseBytes is the data (what Linux counts as VmData and holds
// to RLIMIT_DATA: private writable mappings) a store's rebuild may already
// hold when it sets its limit (internal/sandbox/executor's
// storerebuildchild.go): measured 122 to 137 MiB on a release build at
// GOMAXPROCS 2, its five to nine threads' stacks of [StoreRebuildStackBytes]
// each and 32 MiB the Go heap's index, with 23 MiB or more, nearly three
// threads' stacks, for a runtime or driver that starts more threads. A child
// holding more rebuilds nothing.
const StoreRebuildBaseBytes = 160 << 20

// StoreRebuildStackBytes is the RLIMIT_STACK a store's rebuild runs under, set
// before it starts, and the main stack its reservation holds beside its data
// ([StoreRebuildMemoryBytes]): the C library sizes each thread's stack by it,
// and the main thread's, which RLIMIT_DATA does not count, grows to it in a
// deep recursion of the driver's native code. 8 MiB, Linux's default and the
// limit [StoreRebuildBaseBytes] was measured under: at 16 MiB a child held 170
// to 186 MiB before its limit, past that base, and at none it held 94 to
// 100 MiB, its threads' stacks 2 MiB, but its main stack was unbounded.
const StoreRebuildStackBytes = 8 << 20

// StoreRebuildDataBytes is the data the rebuild of a store and its log of n
// bytes may hold in all, its RLIMIT_DATA: [StoreRebuildBaseBytes], 64 MiB (one
// Go heap arena, the step the runtime maps its heap writable in) and eleven
// times n, 10 to 17% over the least a release build rebuilt a row of 64 MiB or
// more in. The package doc's "A session store's rebuild" has the bisection.
func StoreRebuildDataBytes(n int64) int64 { return StoreRebuildBaseBytes + 64<<20 + 11*n }

// StoreRebuildMemoryBytes is the memory the rebuild of a store and its log of
// n bytes may take, what its room reserves for it (internal/sandbox's
// rebuildRoom): its data ([StoreRebuildDataBytes]) and its main thread's
// stack, which the kernel counts apart ([StoreRebuildStackBytes]).
func StoreRebuildMemoryBytes(n int64) int64 { return StoreRebuildDataBytes(n) + StoreRebuildStackBytes }

// StoreRoomMemoryBytes is the memory every rebuild on a node shares, what a
// store at [StoreMaxBytes] takes, its data and its main stack
// (internal/sandbox's rebuildRoom), so the rebuilds of a node never hold more
// than one at the bound: 3,048 MiB, the line internal/nodebudget keeps for
// them.
var StoreRoomMemoryBytes = StoreRebuildMemoryBytes(StoreMaxBytes)

// ErrSessionTooLarge reports a session past a bound it is kept within: an
// archive past its take's ([SessionKeptMaxBytes] at most), a text past
// [SessionMaxBytes] sealed, or an object past the store's. Nothing is
// recorded, and the turn's next launch starts from the session the row already
// names, or fresh.
var ErrSessionTooLarge = errors.New("executorkeep: the session is over its size bound")

// THE SEAT'S OTHER SESSIONS a launch hands a harness that searches its own
// store (internal/sandbox's RunRequest.Searched), newest first; a session past
// either bound is left out, and the launch says which.
const (
	// SearchedMaxSessions bounds how many the log's read answers: SIXTEEN, as
	// many ended rows as a conversation's head read already answers in one
	// routed reply (executordomain.MaxEndings), so the read fits where that
	// one does. Each is read whole twice from the object store before the run
	// starts, so the bound is also what a launch waits on.
	SearchedMaxSessions = 16

	// SearchedPlainMaxBytes bounds the plaintext they expand to together: one
	// session's ([SessionPlainMaxBytes]), as much again as the session a box
	// continues may hold, so its store needs at most about twice the room of
	// that session's restore (699 MiB beside 702 MiB, measured in
	// internal/sandbox/executor/testdata/hermes/0.23.3/searched/measured.txt).
	// A session stating none is counted at it, never low.
	SearchedPlainMaxBytes = SessionPlainMaxBytes
)

// SessionPlainMaxBytes bounds one captured session's archive as it expands:
// 256 MiB of plaintext, what its take's scrub reads (internal/sandbox/executor's
// scrubPlainMax, which is this and says why). Text gzips past the ratio of the
// two bounds, so a text session meets this one before [SessionMaxBytes].
const SessionPlainMaxBytes = 256 << 20

// ErrSessionPlainTooLarge reports an archive that expands past
// [SessionPlainMaxBytes]: an [ErrSessionTooLarge], refused as one.
var ErrSessionPlainTooLarge = fmt.Errorf("%w: it expands past %d bytes of plaintext", ErrSessionTooLarge,
	SessionPlainMaxBytes)

// ArchiveMaxBytes bounds the archive a session keeping its media apart
// restores to, every member spliced in at each frame naming it (a capture's
// archive size): its text, which its object's seal holds to [SessionMaxBytes],
// and its payloads at every place they stand, all text one reading of the
// take's scrub read, so at most [SessionPlainMaxBytes] gzipped, which grows it
// by under a 3,000th ([GzipMostBytes]). TWICE that bound beside the text's, so
// it never refuses a take: it keeps off a record, a row and so the deadline a
// restore's read is given (objstore.ReadBudget) a figure no take writes.
const ArchiveMaxBytes = SessionMaxBytes + 2*SessionPlainMaxBytes

// SealedObject is an uploaded session: the object a capture names and the
// keyring key it was sealed under, which the capture records as its content
// key.
type SealedObject struct {
	Object     objstore.Object
	ContentKey string
}

// SealedSpool is a session sealed for an object the executor log's session
// store minted, waiting for its upload: the key the seal's associated data
// names, the keyring key that sealed it, and the sealed bytes' count.
type SealedSpool struct {
	Key        objstore.Key
	ContentKey string
	Size       int64
}

// SearchedKept is when one of the seat's other sessions must have been kept
// for a harness to be handed it: after After, and at Before or earlier, each
// zero for no bound. KEPT is the later of the session's capture and its turn's
// end. A harness that learns from sessions once they have been idle for a while
// is handed none too fresh for it, which on a busy seat would be every one
// [SearchedMaxSessions] leaves room for.
type SearchedKept struct {
	After  time.Time `json:"after,omitzero"`
	Before time.Time `json:"before,omitzero"`
}

// Holds reports whether a session captured and ended then is one.
func (k SearchedKept) Holds(captured, ended time.Time) bool {
	at := captured
	if ended.After(at) {
		at = ended
	}
	return (k.After.IsZero() || at.After(k.After)) && (k.Before.IsZero() || !at.After(k.Before))
}
