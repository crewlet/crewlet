// Package backup takes a restorable copy of everything a node holds.
//
// # Why this is in the engine at all
//
// A node's durable state is split across two estates that an outside tool
// cannot reach, for two different reasons.
//
// The STORE is two files on a data node — its own and the replicated estate
// beside it — each of which this process owns exclusively for the life of its
// handle, and the driver does not support a second process on a database file
// — so every SQLite-ecosystem backup tool, all of which work by being a
// second opener, is unavailable. Copying a file underneath a running engine is
// worse than unavailable: committed data lives in the file and its -wal, and a
// copy of either alone is torn.
//
// The STREAM ESTATE — the agent mailboxes and every coordination bucket, which
// is where the fleet's leases, ledgers, counters and sealed credentials live —
// runs on a broker EMBEDDED in this process, which is its only client. There is
// no address to point the `nats` CLI at.
//
// Both are reachable from exactly one place: inside the running engine. That
// is what this package is, and it is why `crewlet backup` is a client of a
// route rather than a command that opens files.
//
// # What a backup is
//
// A directory holding the store copy, one snapshot per stream, and a
// manifest. The manifest is written LAST and its presence is the claim: a
// directory with one is a complete backup, a directory without one is the
// debris of an attempt that did not finish. Nothing else in the directory
// says so, and an operator restoring from a half-written backup is the
// failure this ordering exists to prevent.
//
// # What it is a copy OF
//
// A moment, not an instant. The engine is not stopped, the store copy and
// each stream snapshot are taken one after another, and work continues
// throughout — so the pieces are separated by however long the copy took.
//
// The store copy is one moment ([store.DB.Backup]): it holds every commit that
// returned before it began and is VERIFIED before it counts. The hold below
// pins the log at the position the node stood at just before the copies, so a
// copy older than that would leave the records between pinned by nothing.
//
// THE STORE IS COPIED FIRST, and the order is now MANDATORY rather than
// preferable. The reason it used to have — "nothing in the store decides
// whether work runs again" — died the moment the store became the durable home
// of the company's own history: the tracker's rows are derived from an ordered
// log by an applier that keeps its checkpoint in the same transaction as the
// rows, so the store copy carries a POSITION, and a position is a claim about
// what has already been applied.
//
// Copy the store first and the artefact holds a store at position P beside a
// log that has since moved past it. A restore replays the difference; the gap
// is bounded and replayable, and it costs a few minutes of work being applied
// twice — which is free, because the applier's guard is monotone in the
// position.
//
// Copy the store LAST and the artefact holds a store at position P beside a
// log whose newest record is BELOW P. Every subsequent record then lands at a
// sequence the store has already marked applied, and the version-guarded
// upsert drops it SILENTLY. That is not a gap, it is a permanent hole that
// nothing reports — a restored company quietly missing whatever was written
// during the copy, for ever.
//
// So the order trades a bounded, replayable gap against a permanent, silent
// one. See docs/guides/backup.md.
//
// # The hold and the assertion
//
// The gap is only replayable while the log still HAS the records. The trim
// deletes a record once every counted node has committed past it, and a backup
// is not a counted node — so between the store copy and the stream snapshot the
// trim can delete exactly the records the artefact needs. Two things close it,
// and they are different kinds of thing:
//
//   - THE HOLD is a heartbeated pin in the fleet's own register, taken at the
//     pre-copy position and released when the manifest is written. It is what
//     makes the race not happen. Heartbeated, because a pin that outlived its
//     owner would stop the trim for ever and the log would grow to its ceiling.
//   - THE ASSERTION is `first_seq <= position + 1`, per domain, checked after
//     the stream snapshots from the bounds those snapshots already captured (on the
//     usage log, from what the trim removed: [Options.GoneBelow]). It
//     is what makes "restorable" a CHECKABLE inequality rather than a hope, and
//     it is why the hold failing is a refused backup instead of a corrupt one.
//
// A backup that cannot assert it writes NO manifest, which is exactly how a
// reader tells debris from a backup.
//
// # The disk it goes to
//
// A node whose disk fills stops committing, and its broker with it, so a backup
// going to a disk the node writes to itself (a database's, or its own broker's)
// never takes the last gibibyte of it ([nodeReserve]). One the node's own
// schedule takes leaves what `volume_low` asks for there besides, or the room a
// new box fills: nobody chose its moment, so it neither raises that alarm nor
// stops an agent's build ([share.leaves]). On any other disk running out costs
// the backup alone.
//
// What a backup will write is KNOWN IN PART before it starts ([Service.measure]):
// each database at its file's size, each object it cannot link from the last
// backup at the size its row records, and each stream at the rate the last
// backup's snapshot shrank by. One that cannot fit even so is refused before
// anything is pinned or copied. Nothing is counted on a guess, because the
// broker compresses its snapshots and a guess refuses backups that fit. So what
// was not counted is caught as it is written ([disk.spend]), and a backup
// stopped there removes what it wrote: left, it would hold the room the node is
// short of.
//
// # The objects follow the log
//
// ADR-0082. A restore brings the copy back at position P on each declaring log
// and replays the log to the last sequence L its snapshot captured — the
// snapshot is point-in-time at the state its answer states, however much is
// appended while it transfers — and a build that can read a record the copy's
// applier deferred applies that too. So, for each declaring log,
//
//	carried ⊇ named_required(copy at P) ∪ { o : a record r, deferred or with
//	          P < seq(r) ≤ L, has Records(r) naming o }
//
// and the right-hand side holds every object the restored rows name: a row
// naming o after the replay either was touched by no record the restore applied
// (then it named o at P, in the copy) or the last applied record touching it
// set it to o (then that record names o). Every record is read, applied or not,
// so whichever records a restore's applier drops — an evicted writer's, a
// redelivery its guard skips — the union still holds what the restore names; a
// dropped record only adds an object nobody restores. No gate is repeated here,
// which is the point: the backup never decides which records apply.
//
// THE COPY'S OBJECTS ARE READ BEFORE THE STREAMS ARE SNAPSHOTTED (`s3`), which
// is what makes the loss rule exact. The collector deletes an object only once
// a complete read of its estate finds no declared table naming it — and past a
// grace measured from the object's UPLOAD, never from when it stopped being
// named, so a weeks-old object goes within the hour of the record that
// un-names it. An object the copy names that the store no longer holds was
// therefore un-named by a record the collector's estate had applied before the
// deletion, and so a record already on the log; the deletion came before this
// backup read the object, which came before the snapshot began, so the record
// lies in (P, L] — the window holds it, and it says whether the restore still
// names the object. THE WINDOW'S OBJECTS ARE READ
// AFTER, once L is fixed; they are young, and an upload precedes the record
// naming it, so the store holds them. On `nats` the bucket is a stream the
// backup snapshots AFTER every log, so every object a captured record names was
// in the bucket before the bucket's snapshot began, and a stat after the
// snapshots says whether the snapshot holds it.
//
// THE OBVIOUS ALTERNATIVE — wait for this node's applier to reach L and read
// the live rows — lands at some R ≥ L the applier's runs cannot pin, so a file
// written during the copy and rewritten before R is named by the restore and by
// neither read. A node that dialled an external cluster takes no snapshot and
// has no L, so it carries what its copy names alone (docs/guides/backup.md).
//
// One residual is stated rather than hidden: a record a restore's applier reads
// past that rewrote a file is read here as having rewritten it, so an object
// the store lost whose file such a record touched is counted as replaced rather
// than lost. It needs an eviction and a store loss on one file inside one
// backup; the collector's daily audit reports the object either way.
//
// # Restoring
//
// [Verify] reads a backup back and refuses it unless every file is the one the
// backup wrote (each store copy's and snapshot's SHA-256, each object against
// the directory's [ObjectIndexName], which the manifest's digest covers) and
// this build can restore it: a manifest decoded STRICTLY, since a field this
// build does not know describes something it would leave behind, and no schema
// version or state log the build does not carry. Every restore step is a method
// of what it answers ([Verified]), so nothing restores an unverified backup.
// Which node it goes onto, and in what order, is internal/engine's Restore.
//
// A stream comes back by the server's own protocol, as its snapshot was taken:
// a restore request naming the stream with the manifest's configuration and
// state VERBATIM, raw JSON, then the snapshot in chunks, each answered with the
// server's credit or refusal, then an empty message answered with the restored
// stream. Verbatim because a field this build does not know must survive, and
// because the instant a node's rows are keyed to is the one the stream's
// creator stamped into its configuration (statelog.CreatedAtKey): handed back
// changed, every node refuses the log as recreated. The server rebuilds the
// stream's duplicate window from its records' operation ids before it answers
// the restore (nats-server 2.15.3); TestARestoredStreamHoldsWhatWasSnapshotted
// pins it. The server also ends a restore whose next chunk it has not taken in
// five seconds, counting the time it spends storing the chunks before, so the
// broker a restore writes into must not fsync each message: internal/engine
// opens the node's own with jetstream.OpenRestore.
//
// ITS CONSUMERS ARE HELD TO THE SNAPSHOT, each to the exact place it has there: a server of a cluster can lose one, or its place, while
// the stream comes in (lostReaders), and answers the restore as if nothing was. That stream is deleted and restored again.
//
// # Testing a restore
//
// A backup is checked as it is written, which says nothing of its files a week
// later. [Service.Test] reads one back and opens its store copies somewhere else,
// as a restore would, on the node that holds it, whose schedule asks for one a day
// (internal/backupschedule). One it finds no restore would take is taken back from
// the fleet's register ([Service.Withdraw]).
//
// A BACKUP ENDS A TEST THAT IS RUNNING, rather than wait for it or share a disk
// with it: the test is asked for again, and whoever asked for the backup may not.
package backup

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/references"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/version"
)

var log = logging.Get("backup")

// ManifestName is the file whose presence marks a directory as a finished
// backup. Exported because it is the thing an operator, a restore procedure
// or a shipping script has to look for — see docs/guides/backup.md.
const ManifestName = "manifest.json"

// storeFileNames are the database copies inside a backup directory, one per
// estate. Named rather than derived, because these strings are what a restore
// procedure and every shipping script look for — see docs/guides/backup.md.
var storeFileNames = map[store.Estate]string{
	store.EstateNode:       "store.db",
	store.EstateReplicated: "store-replicated.db",
}

// streamDirName holds the stream snapshots.
const streamDirName = "streams"

// ErrBadDestination marks every refusal that is about the destination the
// CALLER named rather than about this node.
//
// One sentinel over the class, because its consumers ask "the operator's
// mistake or ours?", and listing refusals lets a new one report as an engine
// failure. IT IS RETURNED ONLY BEFORE A BYTE IS COPIED: POST /backup leaves
// such a refusal out of the audit. One arriving once an estate is in the
// directory is NOT wrapped (a partial copy is left to clear): [Service.Take]
// returns it bare, audited as the failed backup it is.
var ErrBadDestination = errors.New("backup: unusable destination")

// ErrNotEmpty reports a destination that already holds something.
var ErrNotEmpty = fmt.Errorf("%w: not empty", ErrBadDestination)

// ErrBackupRunning refuses a backup asked for while another runs on this node.
//
// TWO AT ONCE WOULD SHARE ONE TRIM HOLD. The hold is keyed on the node and the
// purpose ([HoldPurpose]) — which is what lets an operator read a stalled trim
// as "node-0's backup" — so a second backup's pin is the first's, and the first
// to finish releases the pin the other's gap still needs: the trim may then
// delete exactly the records the slower copy has to replay, and that backup is
// refused at its assertion after however long it spent copying. One at a time
// also keeps one copy's I/O, not two, competing with the applier's own commits.
//
// NOT A DESTINATION REFUSAL (the directory is fine) and returned before a
// byte is written, the directory included.
var ErrBackupRunning = errors.New("backup: a backup is already running on this node — " +
	"take this one once it finishes; two at once would share the node's one trim " +
	"hold, and the first to finish would release the other's pin")

// ErrLogGap refuses a backup whose store copy a restore could not replay to
// the snapshot: a record the log no longer holds lies between the copy's
// position and the snapshot's last sequence — the trim ran past the copy
// (the assertion), or the window a restore replays has a hole in it.
//
// ONE NAME FOR BOTH, because they are one fact to whoever reads the refusal —
// the log a restore needs is missing records — with one remedy: take the
// backup again, whose copy stands past them, and look at the trim hold if it
// is refused the same way. Nothing is wrong with the request, and a 500 would
// send an operator to a node log for a backup the next attempt takes.
var ErrLogGap = errors.New("backup: the log a restore replays from the copy is missing records")

// Manifest describes one backup: what was captured, from where, and when.
//
// It is the artifact a restore reads, so every field here is something a
// restore or an operator checking one actually needs — not a record of the
// run for its own sake.
type Manifest struct {
	// TakenAt is when the backup started. The start rather than the end,
	// because it is the bound that matters: nothing in this backup is
	// older than the state at this instant.
	TakenAt time.Time `json:"taken_at"`

	// FinishedAt is when the manifest was written.
	FinishedAt time.Time `json:"finished_at"`

	// NodeID is the node this was taken from. A restore goes onto that one, or
	// under another id where somebody says so, and the company's records then
	// have the new one in its place.
	NodeID string `json:"node_id"`

	// EngineVersion is the binary that took it. A restore into an older
	// binary than the schema in the copy is not supported, and this is
	// what lets an operator see that before trying.
	EngineVersion string `json:"engine_version"`

	// Keys names every key in the taking node's file (secrets.keys), each
	// with a fingerprint ([KeyFingerprint]), never the material: any of them opens
	// the fleet's own keys, which everything in the backup is sealed and signed
	// under, so a restore refuses a node whose file has none of them.
	Keys []KeyRef `json:"keys,omitempty"`

	// Stores describes the database copies, one per estate: the node's own
	// store and the replicated estate beside it, which every node opens
	// together.
	Stores []StoreArtifact `json:"stores,omitempty"`

	// Streams is every stream captured, coordination buckets included.
	// Absent on a node that dialled an external NATS cluster, whose streams
	// are backed up at that cluster (see [Options.Conn]).
	Streams []StreamArtifact `json:"streams,omitempty"`

	// Objects describes the objects the backup owes — the store copy's
	// required tables' and the replayed records' — absent when it owes none.
	Objects *ObjectArtifact `json:"objects,omitempty"`

	// Domains is where each state-log domain's applier stood IN THE COPY,
	// keyed by domain stream.
	//
	// EVERY LOG THE BUILD REGISTERS ([Options.Logs]), and nothing else. A log
	// with no checkpoint in the copy is named at the zero position (a restore
	// replays it from its first record); left out, no backup would cover it and
	// its trim and alarm would wait for one that could never name it.
	//
	// READ FROM THE VERIFIED COPY, never the live database: the checkpoint
	// commits with the rows, so the position inside a file is the only one
	// describing it, and the live cursor names where the node was when the copy
	// STARTED. A restore replays the log from it.
	Domains map[string]statelog.Position `json:"domains,omitempty"`

	// Positions is every node's row of the positions register as it stood BEFORE THE FIRST
	// COPY, by its key there. The register's bucket is copied after the logs, so on a fleet
	// that writes it names records the copied logs don't hold; what these name, they do, and
	// a restore puts them back. Nil without Streams: the register comes back with the
	// cluster's own restore then.
	Positions map[string]coord.NodePositions `json:"positions,omitzero"`

	// PositionsUnread is the nodes whose row didn't decode then: a restore leaves such a row to
	// its node, whose next write alone replaces it. A backup is taken all the same, since the
	// row of a node that is gone would keep the fleet from every one.
	PositionsUnread []string `json:"positions_unread,omitempty"`

	// Evicted is every node id that a state log had evicted as the backup began or as it ended, since its copy of the log is
	// of some moment between. Such a log drops what a node writes under that id, so a restore refuses to run one there.
	Evicted []string `json:"evicted,omitempty"`
}

// StoreArtifact describes one database copy inside a backup.
//
// ONE PER ESTATE THE NODE HOLDS, and a backup carries every one of them or it
// carries none: a data node is two databases, and a restore holding one of
// them has a company whose tracker and whose audit log are from different
// moments — which is not a partial restore, it is an inconsistent one.
type StoreArtifact struct {
	// Estate is which of the node's databases this copy is.
	Estate store.Estate `json:"estate"`

	// File is the copy, relative to the backup directory.
	File string `json:"file"`

	// Source is the path it was copied from, for an operator matching a
	// backup to the node that produced it.
	Source string `json:"source"`

	// Bytes is its size.
	Bytes int64 `json:"bytes"`

	// SHA256 is the hex digest of the copy as it was written, taken by the
	// engine at the moment the copy passed its integrity check. What it
	// answers is the one question a shipped artifact raises: whether the
	// file that arrived is the file that was verified.
	SHA256 string `json:"sha256"`

	// Migrations is the schema the copy carries. What a restore brings
	// back, and the thing to compare against a binary before restoring
	// into it.
	Migrations []string `json:"migrations"`
}

// Options configures a [Service].
type Options struct {
	// Store is this node's database. Required: every node opens one, and
	// [New] refuses to build without it.
	Store *store.DB

	// Estate is which of the node's databases it HOLDS — the engine's
	// answer for its configuration ([HoldingFor] over
	// engine.HoldsEstate), never whether the replicated estate happens to
	// be open. Required: the zero value is refused.
	//
	// WHY NOT WHAT IS OPEN: a replicated estate an adoption holds closed
	// between rename and reopen, or whose reopen failed, is still held, with
	// rows no other artefact carries; read off what is open, the backup left it
	// out and claimed to be complete. Asked of the holding, it must be copied
	// and cannot be right now: a refusal ([store.ErrNoEstate]), not a smaller
	// backup.
	Estate EstateHolding

	// Conn is the broker connection the streams are snapshotted over.
	//
	// Nil on a node that DIALLED an external NATS cluster, which is a real
	// deployment: the stream estate then belongs to that cluster and is
	// backed up there, with `nats account backup`, so the manifest holds
	// the store copies and no streams. The CLI says so when it prints one.
	Conn *nats.Conn

	// API is the JetStream API the streams are addressed in over Conn —
	// the embedded fleet's domain (see internal/jsapi). Required with a
	// Conn: a snapshot is a raw request past the client library, and one
	// sent to the wrong API is answered by nothing.
	API jsapi.API

	// Timing is the stream broker's provisioning timing
	// (jsprovision.Clustered's, for the topology the engine runs), which the
	// snapshots' and the reads' metadata requests are asked at: a loaded
	// member's answer outlasts the client's five seconds (#2482). Required
	// with a Conn.
	Timing jsprovision.Timing

	// NodeID is this node's RESOLVED id (config.ResolveNodeID), never the
	// raw `node.id` field. Required, and [New] refuses a blank one.
	//
	// It is more than a label in the manifest: it keys this node's trim
	// hold and the backup point announced to the fleet. The raw field is
	// empty on the node a container orchestrator runs, which names itself
	// through CREWLET_NODE_ID, and a blank id is a hold every such node
	// shares (one node's copy releasing another's pin) and a point the
	// register refuses, so the trim waits on a backup nobody can announce.
	NodeID string

	// Holds is the fleet's trim-hold register. Required: every node opens
	// the fleet store, and [New] refuses to build without it.
	//
	// The hold is what makes the race with the trim not happen; the
	// assertion (see the package doc) is what makes a hold that failed
	// loud, as a refused backup rather than an unrestorable one.
	Holds coord.HoldRegister

	// Register is where every node's row is read before the first copy
	// ([Manifest.Positions]). Required with a Conn.
	Register PositionReader

	// Backups is where a finished copy is announced to the fleet. Required,
	// exactly as Holds is.
	//
	// WITHOUT IT THE TRIM CANNOT ADVANCE AT ALL, which is why it is here
	// rather than left to a caller: the trim's backup term refuses to
	// delete anything the newest backup does not hold, the node evaluating
	// that term is not necessarily this one, and a copy nobody announced
	// is a copy the fleet cannot see. A backup that ran and said nothing
	// leaves a log that grows for ever with a healthy backup schedule
	// behind it — the most confusing shape this gate has.
	Backups coord.BackupRegister

	// Objects is how the objects the backup owes are reached. Nil is a node
	// that runs no object store, which is refused only when it owes an
	// object — see [ErrObjectsUnreachable].
	Objects *Objects

	// Keyring is the fleet keyring the state logs' records are signed under
	// (ADR-0031) — the engine's own (engine.Engine.RecordKeyring), never a
	// second reading of Tier A. Required where the node holds the replicated
	// estate, and refused at [New] when it cannot verify a record.
	//
	// WHAT THE WINDOW IS READ THROUGH: every record a restore replays past
	// the copy, on its log or among those the copy deferred, is a signed
	// frame. Each is opened and its signature checked first, as the applier
	// does, and a record this node cannot verify refuses the backup rather than
	// being guessed at (see [objectPass.noteRecord]). A node holding no
	// replicated estate reads no log and needs none.
	Keyring recordseal.Source

	// File is the keys in this node's file, which the manifest names
	// ([Manifest.Keys]). Empty names none, and a restore asks for none.
	File secrets.Keyring

	// KeysStream is the stream that has the fleet's own keys, snapshotted after
	// every other ([snapshotStreams]). Empty names none.
	KeysStream string

	// Logs is the stream of every state-log domain this build registers
	// (the engine's register). Required where the node holds the replicated
	// estate, and refused at [New] when empty or repeated.
	//
	// THE BUILD'S LIST, NEVER THE COPY'S ROWS. A checkpoint row is written
	// by the first apply, so a log nobody has written yet has none; read
	// off the rows alone, the backup named only the logs that had applied
	// something, and the rest were covered by no backup at all.
	Logs []string

	// GoneBelow is the sequence below which records a copy at the checkpoint at of
	// stream lacks may be gone from it, first and last being what the snapshot of it
	// holds. Asked only where first is past the copy's next record, and only of a log
	// this build registers. Nil answers first.
	//
	// FIRST ITSELF ON EVERY LOG BUT ONE: the usage log keeps one record a subject, so a
	// newer record raises it too, and what a restore replays has lost nothing by that.
	GoneBelow func(ctx context.Context, stream string, at statelog.FileCursor, first, last uint64) (uint64, error)

	// Evicted is every node id that a state log has evicted now ([Manifest.Evicted]), and why not every log could say.
	// That fails no backup: whoever restores it under such an id then finds out by a node that can't write. Nil
	// names none.
	Evicted func(ctx context.Context) ([]string, error)

	// StreamDir is the directory this node's own broker keeps its streams
	// in, and empty where it runs none: a disk a backup must not fill, as a
	// database's is.
	StreamDir string

	// Boxes says where this node's own boxes run now, and how much a new one
	// wants free there, which a scheduled backup leaves it. Nil, or nothing
	// wanted, is a node whose boxes run elsewhere.
	Boxes func() (dir string, wants int64)

	// Closing says why no further database may be copied, nil while one may:
	// the engine's teardown, whose store close waits for a copy that runs.
	// A nil Closing is a service whose store outlives it.
	Closing func() error

	// Metrics is where the copy's duration is recorded. Nil records
	// nothing, which is a legal deployment and leaves the `backup_taken`
	// log line as the only account of how long it took.
	Metrics *metrics.Recorder

	// Now is the clock, injectable for tests.
	Now func() time.Time

	// Clock is the fleet's time the announced point's instant is stamped on
	// ([coord.BackupPoint.At]), so the trim on any node ages the copy as old
	// as it is, whatever this node's own clock reads. REQUIRED: the engine's
	// FleetTime().
	Clock fleettime.Clock
}

// EstateHolding is which of a node's two databases it holds, and therefore
// which a backup of it copies.
type EstateHolding string

const (
	// HoldsNodeOnly is a node without the `data` role: its own file, and no
	// replicated estate at all.
	HoldsNodeOnly EstateHolding = "node_only"

	// HoldsReplicated is a data node: its own file and the replicated
	// estate beside it.
	HoldsReplicated EstateHolding = "replicated"
)

// Valid reports whether h is one of the two. The zero value is not: a holding
// nobody declared is not quietly the node's own file alone, which would be a
// data node's backup without its tracker.
func (h EstateHolding) Valid() bool { return h == HoldsNodeOnly || h == HoldsReplicated }

// HoldingFor is the holding of a node that does, or does not, hold the
// replicated estate — engine.HoldsEstate's answer for its configuration.
func HoldingFor(replicated bool) EstateHolding {
	if replicated {
		return HoldsReplicated
	}
	return HoldsNodeOnly
}

// PositionReader lists every node's row of the positions register, and the nodes whose row
// doesn't decode.
type PositionReader interface {
	ReadablePositions(ctx context.Context) (rows []coord.NodePositions, unread []string, err error)
}

// Service takes backups.
type Service struct {
	store   *store.DB
	holding EstateHolding
	conn    *nats.Conn
	api     jsapi.API
	timing  jsprovision.Timing
	holds   coord.HoldRegister
	backups coord.BackupRegister
	rows    PositionReader
	nodeID  string
	objects *Objects
	// tables is the declared tables a copy is read against —
	// references.All, which only a test replaces (export_test.go), since a
	// table no migration creates can never be in the one list.
	tables []objstore.ReferenceTable
	// ring is the keyring each declaring log's records are opened with
	// ([Options.Keyring]).
	ring recordseal.Source
	// file is the keys that the manifest names ([Options.File]).
	file secrets.Keyring

	keysStream string
	// logs is every registered domain's stream ([Options.Logs]).
	logs []string
	// goneBelow is what a snapshotted log lost ([Options.GoneBelow]).
	goneBelow func(ctx context.Context, stream string, at statelog.FileCursor, first, last uint64) (uint64, error)
	evicted   func(ctx context.Context) ([]string, error)
	metrics   *metrics.Recorder
	now       func() time.Time
	// clock is the fleet's time the announced point is stamped on
	// ([Options.Clock]).
	clock fleettime.Clock
	// closing says why no further database may be copied
	// ([Options.Closing]).
	closing func() error
	// pageRead is called after each read of the copy's references — nil but
	// in a test (export_test.go), which counts the reads to see that the
	// copy is walked a page at a time rather than gathered first.
	pageRead func()
	// deferredRead is called after each read of the records a copy
	// deferred, with how many the read answered — nil but in a test, which
	// sees that the table is walked a page at a time.
	deferredRead func(rows int)
	// running is set while a backup runs, so a second is refused
	// ([ErrBackupRunning]).
	running atomic.Bool
	// testing is the test restore that is running, nil while none is, which a
	// backup that begins ends ([Service.Test]).
	testing atomic.Pointer[testRun]
	// announcing is held over each change of this node's own point in the
	// register, since taking one back reads it first ([Service.Withdraw]).
	announcing sync.Mutex
	// streamDir is where this node's own broker keeps its streams
	// ([Options.StreamDir]), and boxes where its boxes run ([Options.Boxes]).
	streamDir string
	boxes     func() (dir string, wants int64)
	// volumeFree measures what a volume has free ([machine.FreeBytes]), and
	// sameVolume whether two directories share one ([machine.SameVolume]). Only
	// a case replaces them (export_test.go), since the disks of the machine
	// running it are no condition a case can state.
	volumeFree func(dir string) (int64, error)
	sameVolume func(a, b string) bool
}

// HoldPurpose names this subsystem in the trim-hold register, so an operator
// reading a stalled trim sees what is pinning it rather than which node is.
const HoldPurpose = "backup"

// New builds the service.
//
// A MISSING STORE, HOLD REGISTER OR BACKUP REGISTER IS REFUSED. `crewlet run`
// builds this beside an engine holding all three, so a nil is a wiring mistake,
// and a backup that quietly did less around it (the streams without the store,
// a copy with no trim pin or no announcement) would be an artefact the trim
// cannot see or one missing the node's own estate. A blank node id is refused
// for the same reason: see [Options.NodeID].
func New(opts Options) (*Service, error) {
	switch {
	case strings.TrimSpace(opts.NodeID) == "":
		return nil, errors.New("backup: Options.NodeID is required: it keys this " +
			"node's trim hold and its announced backup point, so pass the id " +
			"config.ResolveNodeID answers rather than the raw node.id field")
	case opts.Store == nil:
		return nil, errors.New("backup: Options.Store is required: a node's " +
			"backup starts with its own store, which the engine opens")
	case !opts.Estate.Valid():
		return nil, fmt.Errorf("backup: Options.Estate is %q, and it is required: "+
			"a backup copies every database the node holds, and only the engine "+
			"can say whether that includes the replicated estate — pass "+
			"backup.HoldingFor(engine.HoldsEstate(boot))", opts.Estate)
	case opts.Holds == nil:
		return nil, errors.New("backup: Options.Holds is required: without the " +
			"fleet's trim-hold register the trim can delete what the copy needs")
	case opts.Backups == nil:
		return nil, errors.New("backup: Options.Backups is required: a copy the " +
			"fleet is never told about is one the trim can never advance against")
	case opts.Conn != nil && !opts.API.Named():
		return nil, errors.New("backup: Options.API is required with a Conn: the " +
			"stream snapshots are raw requests, and only the API names where " +
			"they are answered")
	case opts.Conn != nil && opts.Register == nil:
		return nil, errors.New("backup: Options.Register is required with a Conn: what each " +
			"node's row said before the first copy is what a restore puts back")
	}
	if opts.Conn != nil {
		if err := opts.Timing.Unset(); err != nil {
			return nil, fmt.Errorf("backup: Options.Timing is required with a Conn, the "+
				"terms a snapshot's requests are asked at — pass jsprovision.Clustered's "+
				"Timing for the stream's topology: %w", err)
		}
	}
	if opts.Estate == HoldsReplicated {
		if err := checkLogs(opts.Logs); err != nil {
			return nil, err
		}
		// ASKED OF EVERY DECLARING LOG'S DOMAIN NOW, rather than when its
		// first record turns up: a keyring that cannot verify one is a
		// wiring mistake, and found at the first record past a copy it
		// would be a backup that works until a file is written while one
		// runs.
		if _, err := verifiers(references.All, opts.Keyring); err != nil {
			return nil, fmt.Errorf("backup: Options.Keyring is required on a node holding "+
				"the replicated estate — the records a restore replays past the copy are "+
				"signed, and are read for the files they name only once verified; pass "+
				"the engine's own: %w", err)
		}
	}
	if opts.Clock.IsZero() {
		return nil, errors.New("backup: Options.Clock is required: the announced point's " +
			"instant is stamped on the fleet's time, so another node's trim never ages " +
			"the copy younger than it is; pass the engine's FleetTime()")
	}
	now := opts.Now
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	ring := opts.Keyring
	if ring == nil {
		ring = recordseal.Keyring{}
	}
	return &Service{store: opts.Store, holding: opts.Estate, conn: opts.Conn, api: opts.API, timing: opts.Timing, holds: opts.Holds,
		backups: opts.Backups, rows: opts.Register, nodeID: opts.NodeID, objects: opts.Objects,
		tables: references.All, ring: ring, file: opts.File, keysStream: opts.KeysStream, logs: slices.Clone(opts.Logs),
		goneBelow: opts.GoneBelow, evicted: opts.Evicted, closing: opts.Closing,
		metrics: opts.Metrics, now: now, clock: opts.Clock, streamDir: opts.StreamDir, boxes: opts.Boxes,
		volumeFree: machine.FreeBytes, sameVolume: machine.SameVolume}, nil
}

// checkLogs refuses a register a backup of the replicated estate cannot name
// every log by: none at all, a blank stream, or one stream twice.
func checkLogs(logs []string) error {
	if len(logs) == 0 {
		return errors.New("backup: Options.Logs is required on a node holding the " +
			"replicated estate: the manifest names every registered log, and a log " +
			"it leaves out is covered by no backup; pass the engine's register")
	}
	seen := make(map[string]bool, len(logs))
	for _, stream := range logs {
		switch {
		case strings.TrimSpace(stream) == "":
			return errors.New("backup: Options.Logs names a blank stream")
		case seen[stream]:
			return fmt.Errorf("backup: Options.Logs names %s twice", stream)
		}
		seen[stream] = true
	}
	return nil
}

// placed is where every registered log stands in rows, the checkpoints one
// estate holds (where names it in a refusal): a log with no row at the zero
// position, since its applier has applied nothing.
//
// A ROW ON A LOG THE BUILD DOES NOT REGISTER IS REFUSED. No applier of this
// build writes one, so the file and the build disagree about which logs exist,
// and a restore by this build would leave that log's rows unreplayed.
func (s *Service) placed(rows map[string]statelog.Position, where string) (
	map[string]statelog.Position, error) {

	out := make(map[string]statelog.Position, len(s.logs))
	for _, stream := range s.logs {
		at, held := rows[stream]
		if !held {
			at = statelog.Position{Stream: stream}
		}
		out[stream] = at
	}
	for stream := range rows {
		if _, registered := out[stream]; !registered {
			return nil, fmt.Errorf("backup: %s holds a checkpoint on %s, which this "+
				"build registers no domain for, so a restore by it would never replay "+
				"that log; take the backup with the build that wrote the file", where, stream)
		}
	}
	return out, nil
}

// evictedToo is already with everybody whom a state log has evicted now, in order. What a log can't say fails no backup ([Options.Evicted]).
func (s *Service) evictedToo(ctx context.Context, dir string, already []string) []string {
	if s.evicted == nil {
		return already
	}
	now, err := s.evicted(ctx)
	if err != nil {
		log.WarnContext(ctx, "backup_evictions_unread", "dir", dir, "error", err,
			"detail", "the backup may not name every node id that a state log has evicted, and a restore under one that it "+
				"doesn't name makes a node whose writes that log drops")
	}
	all := slices.Concat(already, now)
	slices.Sort(all)
	return slices.Compact(all)
}

// positions reads every node's row of the register into m, by its key. A REGISTER THAT DOESN'T ANSWER
// FAILS THE BACKUP: without the rows, a restore would take their nodes for ones that had never read
// anything. A row that doesn't decode is named instead.
func (s *Service) positions(ctx context.Context, m *Manifest) error {
	rows, unread, err := s.rows.ReadablePositions(ctx)
	if err != nil {
		return fmt.Errorf("backup: read where every node stands, before the first copy: %w", err)
	}
	m.Positions, m.PositionsUnread = make(map[string]coord.NodePositions, len(rows)), unread
	for _, row := range rows {
		// The store's instant isn't in the row, and by it an engine last ran there.
		row.LastRan = row.Ran()
		m.Positions[coord.PositionKey(row.NodeID)] = row
	}
	if len(unread) > 0 {
		log.WarnContext(ctx, "backup_positions_unread", "nodes", strings.Join(unread, ","),
			"detail", "their rows in the positions register don't decode, so the backup doesn't say where these "+
				"nodes stood. Each writes its row again when it starts")
	}
	return nil
}

// Take writes a complete backup somebody asked for into dir and returns its
// manifest.
//
// dir must not exist, or must be empty: a backup is a SET of files whose meaning
// depends on being one set, so it is never merged into another.
//
// EVERY PART OR NONE. A backup missing an estate is not a partial backup, it is
// an unrestorable one, so a failure anywhere leaves the directory WITHOUT a
// manifest, which is how a reader tells debris from a backup. One a disk had no
// room for leaves nothing at all ([NoRoomError]).
func (s *Service) Take(ctx context.Context, dir string) (Manifest, error) {
	return s.take(ctx, dir, false)
}

// TakeScheduled is [Service.Take] for the node's own schedule, which leaves a
// disk the node writes to more of its room ([share.leaves]).
func (s *Service) TakeScheduled(ctx context.Context, dir string) (Manifest, error) {
	return s.take(ctx, dir, true)
}

func (s *Service) take(ctx context.Context, dir string, scheduled bool) (_ Manifest, failed error) {
	if dir == "" {
		return Manifest{}, errors.New("backup: no destination directory")
	}
	if !filepath.IsAbs(dir) {
		// An engine's working directory is not something an operator
		// driving it over HTTP can see, so a relative path would land
		// somewhere they did not choose.
		return Manifest{}, fmt.Errorf("%w: %s is relative; name an absolute directory, "+
			"because it is resolved on the engine's host rather than yours",
			ErrBadDestination, dir)
	}
	if len(dir) > coord.MaxBackupDirBytes {
		// The fleet's backup register names the directory, and its row is
		// held to a small value: refused before a byte is copied rather
		// than taken and left unannounced, which blocks the trim.
		return Manifest{}, fmt.Errorf("%w: %s is %d bytes, past the %d the backup register "+
			"names; choose a shorter path", ErrBadDestination, dir, len(dir), coord.MaxBackupDirBytes)
	}
	// ONE AT A TIME, refused before anything is written — the directory
	// included — and after the two refusals above, which are the caller's
	// own mistakes and answered the same whatever is running.
	if !s.running.CompareAndSwap(false, true) {
		return Manifest{}, ErrBackupRunning
	}
	defer s.running.Store(false)
	if err := s.endTest(ctx); err != nil {
		return Manifest{}, err
	}
	made, err := emptyDir(dir)
	if err != nil {
		return Manifest{}, (&disk{dir: dir}).ranOut(err)
	}
	// A FAILED BACKUP LEAVES NO EMPTY DIRECTORY OF ITS OWN: each would count
	// toward operate.backup_limit, and three refusals would read as a full one.
	// One that holds anything is not removed.
	defer func() {
		if failed != nil && made {
			_ = os.Remove(dir)
		}
	}()

	// THE COPY'S START ON THE FLEET'S TIME, at its earliest edge: nothing in
	// the copy is older, and no node judges the point fresh late.
	proved := s.clock.Proved()
	started := s.now()
	manifest := Manifest{
		TakenAt:       started,
		NodeID:        s.nodeID,
		EngineVersion: version.String(),
		Keys:          keyRefs(s.file),
	}

	// EVERY ESTATE THE NODE HOLDS, and none of them is optional. A data
	// node's backup with the node estate alone has every credential and no
	// tracker; with the replicated estate alone it has the tracker and no
	// audit log, no memory and no secret bootstrap. Either one restores
	// into a company that is missing half of itself while looking like a
	// backup.
	files, err := s.estates()
	if err != nil {
		return Manifest{}, err
	}
	last := s.lastBackup(ctx, dir)
	stream, still := s.objects.ride()
	dest, err := s.measure(ctx, dir, files, last, stream, scheduled)
	if err != nil {
		return Manifest{}, err
	}
	defer func() { failed = dest.ranOut(failed) }()

	// THE HOLD IS TAKEN BEFORE THE FIRST BYTE IS COPIED, at the position
	// this node's appliers stand at NOW — the live cursor, deliberately,
	// because the pin has to cover everything the copy is about to include
	// and the copy has not happened yet. A pin at the copy's own position
	// would be taken after the window it is meant to protect.
	release, err := s.hold(ctx, files.replicated)
	if err != nil {
		return Manifest{}, err
	}
	defer release()

	if s.conn != nil {
		if err = s.positions(ctx, &manifest); err != nil {
			return Manifest{}, err
		}
	}
	manifest.Evicted = s.evictedToo(ctx, dir, nil)

	// THE STORE FIRST, and the order is a decision rather than a
	// convenience — see the package doc. A store copy older than the
	// stream estate makes a restore repeat work; the other way round makes
	// it lose work.
	for _, db := range files.all() {
		// ASKED BEFORE EACH: a backup outlives its request, so a node that is
		// stopping would otherwise begin the next copy, and its store's close
		// would wait for a copy the broker's close has already failed.
		if s.closing != nil {
			if err := s.closing(); err != nil {
				return Manifest{}, fmt.Errorf("backup: this node is stopping, so no further "+
					"database is copied; take the backup again once it is back: %w", err)
			}
		}
		name := storeFileNames[db.Estate()]
		info, err := db.Backup(ctx, filepath.Join(dir, name))
		if err != nil {
			return Manifest{}, storeRefusal(err, len(manifest.Stores))
		}
		manifest.Stores = append(manifest.Stores, StoreArtifact{
			Estate:     db.Estate(),
			File:       name,
			Source:     db.Path(),
			Bytes:      info.Bytes,
			SHA256:     info.SHA256,
			Migrations: info.Migrations,
		})
	}

	// THE POSITIONS COME OUT OF THE COPY, not out of the live database.
	// The checkpoint commits with the rows, so the position inside the file
	// is the only one that describes the file — and the applier ran
	// throughout the copy, so the live cursor names where this node was
	// when the copy started.
	var (
		pass    *objectPass
		path    string
		cursors map[string]statelog.FileCursor
	)
	if replicated := copyOf(manifest, store.EstateReplicated); replicated != "" {
		path = filepath.Join(dir, replicated)
		var err error
		cursors, err = statelog.CursorsInFile(ctx, path)
		if err != nil {
			return Manifest{}, fmt.Errorf("backup: read the copy's own "+
				"checkpoints: %w", err)
		}
		// THE POSITIONS ONLY, of every registered log ([Service.placed]).
		// A backup names where the copy got to so a restore knows what the
		// log still has to replay; which stream instance it was is a
		// snapshot's concern, because only a snapshot is adopted into a
		// running fleet.
		if manifest.Domains, err = s.placed(positionsOf(cursors), "the copy"); err != nil {
			return Manifest{}, err
		}
		// THE OBJECTS THE COPY'S REQUIRED TABLES NAME, read from the
		// copy for the reason the positions are: the rows a restore
		// brings back are the ones in this file. Copied now, before the
		// streams, where the backup copies them (`s3`); asked after once
		// the streams are snapshotted where they ride one (`nats`).
		if pass, err = s.newObjectPass(dest, path, last.objects, stream); err != nil {
			return Manifest{}, err
		}
		defer pass.dropIndex()
		if err := pass.carryCopy(ctx); err != nil {
			return Manifest{}, err
		}
	}

	if s.conn != nil {
		// THE OBJECT STREAM AFTER EVERY LOG (`nats`), and the keys' last: see
		// [snapshotStreams].
		streams, err := snapshotStreams(ctx, s.conn, s.api, s.timing, dest, s.objects.leftOut(stream), stream, s.keysStream)
		if err != nil {
			return Manifest{}, err
		}
		if err := still(ctx); err != nil {
			return Manifest{}, err
		}
		manifest.Streams = streams
		// THE ASSERTION, and it is what makes "restorable" checkable.
		// The store is older than the streams by however long the copy
		// took, and that gap is only replayable while the log still
		// HOLDS the records — so a trim that ran inside the window is
		// caught here, from bounds the snapshots already captured, and
		// the manifest is refused rather than written over a hole.
		if err := s.assertReplayable(ctx, manifest, cursors); err != nil {
			return Manifest{}, err
		}
	}
	if pass != nil {
		// THE OBJECTS THE LOG A RESTORE REPLAYS NAMES, read once the
		// snapshots fix where that replay ends — see "The objects follow
		// the log" in the package doc.
		if err := pass.readWindow(ctx, s.conn, s.api, s.timing, manifest, cursors); err != nil {
			return Manifest{}, err
		}
		// THE OBJECTS A STREAM CARRIES are asked about once its snapshot
		// is taken, and the window's are carried — see [objectPass.finish]
		// for why after and not before.
		var err error
		if manifest.Objects, err = pass.finish(ctx); err != nil {
			return Manifest{}, err
		}
		if retried := pass.retried.Load(); retried > 0 {
			log.WarnContext(ctx, "backup_objects_retried",
				"dir", dir, "retried", retried,
				"detail", "the object store failed to answer for these objects at first and "+
					"answered when asked again; the backup carries them, and a store that "+
					"needs a second try this often is one to look at before it stops answering")
		}
		if pass.removed > 0 {
			log.InfoContext(ctx, "backup_objects_removed_since_copy",
				"dir", dir, "removed", pass.removed,
				"detail", "the copy names files a record after it replaced or removed, whose "+
					"objects the store no longer holds; a restore replays those records and "+
					"names none of them")
		}
		// READING A DATABASE CREATES SIDECARS, even for a read, so the
		// copy is folded back into one file — a -wal left inside the
		// artefact is debris carrying the reader's own umask rather than
		// this directory's deliberate 0700, and a restore script looking
		// for a set of named files finds one it does not know. HERE,
		// after every read of the copy: the stream backup's question
		// about each object it names re-opens it once the streams are
		// snapshotted.
		if err = store.QuiesceCopy(ctx, path); err != nil {
			return Manifest{}, err
		}
		// AND THE DIGEST IS RETAKEN, because it now describes a file this
		// package has opened since the copy was verified. A checksum that
		// named the bytes before that open would answer the ONE question a
		// shipped artefact raises — is the file that arrived the file that
		// was verified — with a number that never matched what was written.
		digest, err := store.FileDigest(ctx, path)
		if err != nil {
			return Manifest{}, err
		}
		size, err := os.Stat(path)
		if err != nil {
			return Manifest{}, fmt.Errorf("backup: measure the copy: %w", err)
		}
		for i := range manifest.Stores {
			if manifest.Stores[i].Estate == store.EstateReplicated {
				manifest.Stores[i].SHA256 = digest
				manifest.Stores[i].Bytes = size.Size()
			}
		}
	}
	if lost := manifest.Objects; lost != nil && len(lost.Lost) > 0 {
		log.WarnContext(ctx, "backup_objects_lost",
			"dir", dir, "lost", len(lost.Lost), "objects", lost.Objects+len(lost.Lost),
			"detail", "a restore of this backup names files whose objects the store does "+
				"not hold, or holds as other bytes; the backup carries everything else and "+
				"lists them in its manifest, and the objects_missing alarm counts them")
	}

	manifest.Evicted = s.evictedToo(ctx, dir, manifest.Evicted)
	manifest.FinishedAt = s.now()
	if err := writeManifest(dir, manifest); err != nil {
		return Manifest{}, err
	}
	// AFTER THE MANIFEST AND ONLY ON SUCCESS. What this measures is how
	// long the trim hold covered and how much I/O the copy spent competing
	// with the applier's own commits — both of which are properties of a
	// backup that FINISHED. A failed run's partial duration would be
	// mixed into the same distribution and would make the p95 an operator
	// sizes a maintenance window against shorter than any real copy.
	if s.metrics != nil {
		s.metrics.Observe(metrics.BackupDuration,
			manifest.FinishedAt.Sub(started), nil)
	}
	// AFTER THE MANIFEST, because the manifest is the claim: a point
	// announced before it would name an artefact a crash could leave as
	// debris, and the trim would delete the log against a backup that does
	// not exist. See [Service.announce] for why a failure here does not
	// fail the backup.
	s.announce(ctx, dir, manifest, proved)
	var objects, reused, replayed int
	if manifest.Objects != nil {
		objects, reused, replayed = manifest.Objects.Objects, manifest.Objects.Reused,
			manifest.Objects.Replayed
	}
	log.InfoContext(ctx, "backup_taken",
		"dir", dir,
		"store_bytes", storeBytes(manifest),
		"streams", len(manifest.Streams),
		"stream_bytes", snapshotSize(manifest.Streams),
		"objects", objects,
		"objects_reused", reused,
		"objects_replayed", replayed,
		"object_bytes", objectBytes(manifest),
		"took", manifest.FinishedAt.Sub(started).String())
	return manifest, nil
}

// held is the database handles a backup copies: the node's own store, and the
// replicated estate beside it on a node that holds one.
type held struct {
	node       *store.DB
	replicated *store.DB
}

// all is every handle, in copy order: the node's own first.
func (h held) all() []*store.DB {
	if h.replicated == nil {
		return []*store.DB{h.node}
	}
	return []*store.DB{h.node, h.replicated}
}

// estates is every database a backup copies: the node's own store, and the
// replicated estate where the node HOLDS one.
//
// WHAT THE NODE HOLDS, NOT WHAT HAPPENS TO BE OPEN (see [Options.Estate]). A
// held estate that is not open is REFUSED with [store.ErrNoEstate]: the backup
// would otherwise be missing every replicated row and say nothing. And an open
// estate on a node that holds none is refused too, because a backup that copied
// what the engine says and skipped what is actually open would be as silent the
// other way.
func (s *Service) estates() (held, error) {
	replicated, err := s.store.ReplicatedDB()
	switch {
	case s.holding == HoldsNodeOnly && err == nil:
		return held{}, fmt.Errorf("backup: the replicated estate is open on this "+
			"node, which is configured to hold none — a backup copies what the "+
			"node holds, and this one would leave an open file (%s) out",
			replicated.Path())
	case s.holding == HoldsNodeOnly:
		return held{node: s.store}, nil
	case err != nil:
		return held{}, fmt.Errorf("backup: this node holds the replicated estate "+
			"and it is not open — an adoption is replacing its file, or reopening "+
			"it failed; take the backup again once the node reports its estate "+
			"serving: %w", err)
	}
	return held{node: s.store, replicated: replicated}, nil
}

// storeRefusal classifies a store copy that failed, copied estates into.
//
// The store's own destination refusals join this package's, so one question
// answers for the whole subsystem — but only while the directory is still
// empty. Once an estate has been copied the directory holds part of a backup,
// and a refusal then is a failed backup with debris rather than a request
// refused before it began: [ErrBadDestination] promises nothing was copied.
func storeRefusal(err error, copied int) error {
	destination := errors.Is(err, store.ErrBackupExists) || errors.Is(err, store.ErrBadBackupPath)
	if !destination {
		return err
	}
	if copied > 0 {
		return fmt.Errorf("backup: refused after %d estate(s) were already copied, "+
			"so the directory holds a partial copy with no manifest — clear it "+
			"before naming it again: %w", copied, err)
	}
	return fmt.Errorf("%w: %w", ErrBadDestination, err)
}

// destinationFault reports whether preparing a directory failed because of
// the path the caller named — one through a regular file, a parent that does
// not exist, one this user may not write, a read-only mount, a name too long
// or looping — rather than because the host itself failed.
//
// Deliberately a list of the caller's errors rather than of the host's: an
// I/O error or a full disk is not fixed by naming another directory, and an
// errno nobody listed is the engine's until someone decides otherwise, which
// errs toward an operator looking at the node rather than at a typo.
func destinationFault(err error) bool {
	for _, target := range []error{
		fs.ErrNotExist, fs.ErrExist, fs.ErrPermission,
		syscall.ENOTDIR, syscall.EROFS, syscall.ENAMETOOLONG, syscall.ELOOP,
		syscall.EINVAL,
	} {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

// prepareFailure wraps a failure to prepare dir: a destination refusal when
// it is the caller's path at fault, the engine's failure otherwise.
func prepareFailure(what, dir, remedy string, err error) error {
	if destinationFault(err) {
		return fmt.Errorf("%w: cannot %s %s: %w — %s", ErrBadDestination, what, dir, err, remedy)
	}
	return fmt.Errorf("backup: %s %s: %w", what, dir, err)
}

// emptyDir makes dir if it is absent, refuses it if it holds anything, and
// makes sure it is the caller's alone to read, answering whether it made it.
func emptyDir(dir string) (made bool, err error) {
	// 0700 because of what lands in here: the store copy carries every
	// sealed credential the secret store bootstrapped and every seat's
	// memory, and the coordination snapshot carries the company's
	// credentials outright.
	//
	// A FAILURE THAT IS ABOUT THE PATH says so with ErrBadDestination
	// (destinationFault): a path through a regular file, a parent that does
	// not exist or cannot be written, a read-only mount — each is a fact
	// about the directory the caller named, and the fix is to name another.
	// Returned bare, they read as the engine failing, which sent an operator
	// who typed /etc/passwd to the engine's log for a mistake in their own
	// request. An I/O error or a full disk stays the engine's failure.
	_, absent := os.Stat(dir)
	made = errors.Is(absent, fs.ErrNotExist)
	if err = os.MkdirAll(dir, 0o700); err != nil {
		return false, prepareFailure("create", dir,
			"name a directory the engine's host can create and write", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, prepareFailure("read", dir,
			"name a directory the engine's host can read and write", err)
	}
	if len(entries) > 0 {
		return false, fmt.Errorf("%w: %s holds %d entries — name a directory of its own, "+
			"so one backup cannot be read as part of another",
			ErrNotEmpty, dir, len(entries))
	}
	// AND 0700 EVEN IF IT WAS ALREADY THERE. MkdirAll's mode applies only
	// to a directory it creates, so an operator's `mkdir -p` under the
	// usual umask leaves a directory anyone can list — and every file
	// written below is 0600, so what leaks is not the credentials
	// themselves but the shape of the estate: that this company keeps a
	// secrets bucket, how large it is, when it was last copied.
	//
	// Tightened rather than refused, because refusing would reject
	// `mkdir -p /backups/today && crewlet backup -dir /backups/today`,
	// which is how anyone would drive this. The directory is ours by then:
	// it was required to be empty two lines above.
	if err := os.Chmod(dir, 0o700); err != nil {
		return false, prepareFailure("chmod 0700", dir,
			"name a directory the engine's user owns", err)
	}
	return made, nil
}

// manifestPartSuffix names the manifest while it is written.
const manifestPartSuffix = ".part"

// writeManifest writes the manifest last, through a temporary name.
//
// LAST AND ATOMICALLY, because its presence is the only thing that says the
// backup is complete. Written in place, a crash mid-write would leave a
// truncated manifest — a file that exists, making the claim, and cannot be
// parsed to act on it.
func writeManifest(dir string, manifest Manifest) error {
	body, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return fmt.Errorf("backup: encode the manifest: %w", err)
	}
	body = append(body, '\n')
	final := filepath.Join(dir, ManifestName)
	part := final + manifestPartSuffix
	if err := os.WriteFile(part, body, 0o600); err != nil {
		return fmt.Errorf("backup: write %s: %w", part, err)
	}
	if err := os.Rename(part, final); err != nil {
		_ = os.Remove(part)
		return fmt.Errorf("backup: place %s: %w", final, err)
	}
	return nil
}

// KeyRef is one key a backup's node held: its id and [KeyFingerprint].
type KeyRef struct {
	ID          string `json:"id"`
	Fingerprint string `json:"fingerprint"`
}

// keyFingerprintLabel keys the fingerprint's HMAC, so it is a value nothing
// else derives from the key.
const keyFingerprintLabel = "crewlet backup key fingerprint"

// KeyFingerprint is a non-secret fingerprint of a key's material: an HMAC of a
// fixed label under the key, so two keyrings are compared without either key
// leaving its node, and the fingerprint opens nothing.
func KeyFingerprint(material string) (string, error) {
	key, err := secrets.DecodeKey(material)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(keyFingerprintLabel))
	return hex.EncodeToString(mac.Sum(nil)[:16]), nil
}

// keyRefs is the keys in a node's file as a manifest names them, sorted by id. A key whose
// material is no key (refused at boot) keeps an empty fingerprint.
func keyRefs(file secrets.Keyring) []KeyRef {
	refs := make([]KeyRef, 0, len(file.Keys))
	for _, id := range slices.Sorted(maps.Keys(file.Keys)) {
		fp, _ := KeyFingerprint(secrets.EncodeKey(file.Keys[id]))
		refs = append(refs, KeyRef{ID: id, Fingerprint: fp})
	}
	return refs
}

// storeBytes reports the size of every database copy, or 0 when there is none.
func storeBytes(m Manifest) int64 {
	var total int64
	for _, s := range m.Stores {
		total += s.Bytes
	}
	return total
}

// hold pins the trim at this node's current positions and returns the release.
//
// RENEWED WHILE THE COPY RUNS, because the trim ignores a hold it has watched
// go unrenewed past its stale bound: right for a crashed holder, wrong for a
// 40-minute copy of a large store. The pin is [statelog.HoldTail]'s, the one
// implementation every holder of the tail shares, renewed on
// [statelog.TrimHoldHeartbeat].
//
// A node holding no replicated estate — replicated is nil — gets a no-op
// release and no pin: there is no applier cursor to read a position from, so
// there is nothing to pin at.
func (s *Service) hold(ctx context.Context, replicated *store.DB) (func(), error) {
	if replicated == nil {
		return func() {}, nil
	}
	live, err := s.livePositions(ctx, replicated)
	if err != nil {
		return nil, err
	}
	// EVERY REGISTERED LOG IS PINNED, one this node has applied nothing on at
	// zero: the copy names it there, so a restore replays it from its first
	// record, and the trim must not take that record while the copy runs.
	pin, err := statelog.HoldTail(ctx, statelog.TailHold{
		Register: s.holds,
		Owner:    coord.HoldOwner(s.nodeID, HoldPurpose),
		Streams:  live,
		Reason:   "a backup is copying this node's store",
		Every:    statelog.TrimHoldHeartbeat,
		Logger:   log,
	})
	if err != nil {
		// REFUSED RATHER THAN CARRIED ON WITHOUT. A backup that cannot
		// pin the log is a backup whose own gap may be trimmed away
		// while it runs, and it would report success either way.
		return nil, fmt.Errorf("backup: pin the log's tail before copying: %w", err)
	}
	return pin.Release, nil
}

// livePositions is where the appliers of the replicated estate a backup copies
// stand right now, on every registered log ([Service.placed]).
func (s *Service) livePositions(ctx context.Context, replicated *store.DB) (map[string]coord.Position, error) {
	cursors, err := statelog.Cursors(ctx, replicated)
	if err != nil {
		return nil, fmt.Errorf("backup: read this node's log positions: %w", err)
	}
	placed, err := s.placed(positionsOf(cursors), "this node's replicated estate")
	if err != nil {
		return nil, err
	}
	out := make(map[string]coord.Position, len(placed))
	for stream, at := range placed {
		out[stream] = coord.Position{Stream: stream, Generation: at.Generation, Seq: at.Seq}
	}
	return out, nil
}

// positionsOf is the positions alone of a set of checkpoints.
func positionsOf(cursors map[string]statelog.FileCursor) map[string]statelog.Position {
	out := make(map[string]statelog.Position, len(cursors))
	for stream, cursor := range cursors {
		out[stream] = cursor.Position
	}
	return out
}

// copyOf is the file name one estate's copy was written under.
func copyOf(m Manifest, estate store.Estate) string {
	for _, artifact := range m.Stores {
		if artifact.Estate == estate {
			return artifact.File
		}
	}
	return ""
}

// assertReplayable refuses a backup whose store copy names a position the
// captured log can no longer reach.
//
// A restore replays from the store's position to the log's head, possible only
// while the log still holds `position + 1`; below that, applying what remains
// writes state from a prefix with a hole in it, silently. A restore cannot fix
// that afterwards, so this refuses before the manifest is written, from the
// stream snapshot's first sequence, through [statelog.Replayable], the
// predicate every reader of that boundary shares, so a backup and the node
// restoring it cannot disagree by one; and on the usage log from what is gone below that
// ([Options.GoneBelow]), as that node judges it.
func (s *Service) assertReplayable(ctx context.Context, m Manifest, cursors map[string]statelog.FileCursor) error {
	if len(m.Domains) == 0 {
		return nil
	}
	for _, artifact := range m.Streams {
		at, tracked := m.Domains[artifact.Name]
		if !tracked {
			// Not a state-log domain: a mailbox, a namespace stream,
			// a coordination bucket. Nothing in the store names a
			// position on it.
			continue
		}
		first, last, err := capturedBounds(artifact)
		if err != nil {
			return err
		}
		if s.goneBelow != nil && !statelog.Replayable(at.Seq, first) {
			if first, err = s.goneBelow(ctx, artifact.Name, cursors[artifact.Name], first, last); err != nil {
				return fmt.Errorf("backup: tell whether %s lost a record a restore replays past the "+
					"store copy; take the backup again: %w", artifact.Name, err)
			}
		}
		if !statelog.Replayable(at.Seq, first) {
			return fmt.Errorf("%w: the store copy stands at %s sequence %d "+
				"and the captured log lost what stood below %d: the records between them "+
				"were trimmed while the copy ran, so a restore would apply a "+
				"prefix with a hole in it and report nothing. The trim hold did "+
				"not cover the copy; look for %s in this node's log (a hold "+
				"the trim has watched go unrenewed is read as abandoned), then "+
				"take the backup again",
				ErrLogGap, artifact.Name, at.Seq, first, statelog.HoldNotRenewedEvent)
		}
	}
	return nil
}

// lastBackup is what this node's earlier backups leave the next one, where one is
// still on this host, and zero where none is.
type lastBackup struct {
	// objects is its objects directory, whose files the next one links rather
	// than reads from the store again. Empty where it holds none.
	objects string

	// streams is its stream snapshots, whose sizes say what the next ones are
	// expected to take ([Service.streamWrites]).
	streams []StreamArtifact
}

// lastBackup reads this node's newest backup beside dir, and its last announced
// one for what that does not say.
//
// THE ONE BESIDE IT FIRST, though the other may be newer: its files can be
// LINKED into dir and take no room. The node's schedule announces from its own
// disk several times a day, so read off the register alone, every backup a
// person sends to another disk would hold a whole copy of the company's files.
func (s *Service) lastBackup(ctx context.Context, dir string) lastBackup {
	var last lastBackup
	for _, from := range []string{s.besideBackup(dir), s.announcedBackup(ctx, dir)} {
		if from == "" {
			continue
		}
		objects := filepath.Join(from, ObjectsDirName)
		if info, err := os.Stat(objects); last.objects == "" && err == nil && info.IsDir() {
			last.objects = objects
		}
		// A MANIFEST THAT WILL NOT READ is a backup moved away or written by
		// another build, and what it would have said is an estimate's.
		if manifest, err := readManifest(from); last.streams == nil && err == nil {
			last.streams = manifest.Streams
		}
	}
	return last
}

// besideRead is how many finished backups beside a new one are read, newest
// first, for this node's own. A HUNDRED: a directory a whole fleet backs up into
// holds this node's among the newest few, and a node with none there stops after
// some twenty megabytes of manifests rather than reading years of them.
const besideRead = 100

// besideBackup is this node's newest finished backup among dir's neighbours, and
// empty where it has none there.
func (s *Service) besideBackup(dir string) string {
	parent := filepath.Dir(dir)
	entries, err := os.ReadDir(parent)
	if err != nil {
		return ""
	}
	type finished struct {
		dir string
		at  time.Time
	}
	var beside []finished
	for _, entry := range entries {
		at := filepath.Join(parent, entry.Name())
		if at == filepath.Clean(dir) {
			continue
		}
		if info, err := os.Stat(filepath.Join(at, ManifestName)); err == nil && info.Mode().IsRegular() {
			beside = append(beside, finished{dir: at, at: info.ModTime()})
		}
	}
	slices.SortFunc(beside, func(a, b finished) int { return b.at.Compare(a.at) })
	for _, candidate := range beside[:min(len(beside), besideRead)] {
		if manifest, err := readManifest(candidate.dir); err == nil && manifest.NodeID == s.nodeID {
			return candidate.dir
		}
	}
	return ""
}

// announcedBackup is where this node's last announced backup went, and empty
// where it announced none but dir.
//
// THIS NODE'S OWN ROW of the backup register, whose Dir is a path on this
// host: another owner's names a directory on another machine. A register that
// cannot be read costs what the backup would have learned and nothing else,
// since every object can still be read from the store.
func (s *Service) announcedBackup(ctx context.Context, dir string) string {
	points, err := s.backups.BackupPoints(ctx)
	if err != nil {
		log.WarnContext(ctx, "backup_previous_unknown", "error", err,
			"detail", "unless an earlier backup is beside this one, every object is read "+
				"from the store rather than reused, and the room the stream snapshots need "+
				"is not known before they are written")
		return ""
	}
	for _, p := range points {
		if p.Owner == s.nodeID && p.Dir != "" && filepath.Clean(p.Dir) != filepath.Clean(dir) {
			return p.Dir
		}
	}
	return ""
}

// announce publishes what this backup covers, stamped taken, for the trim.
//
// # Why a failure here does not fail the backup
//
// The artefact on disk is complete and restorable once its manifest is
// written; this call only lets the log be trimmed against it. Failing the
// backup over a lost announcement would throw away the first good to report
// the second, and an operator's cron would report a failure that succeeded.
//
// A lost announcement is bounded and self-correcting: the trim's backup term
// goes on refusing, the log keeps a longer window than needed, and the next
// backup announces again. That safe direction is why this is a WARN.
func (s *Service) announce(ctx context.Context, dir string, manifest Manifest, taken fleettime.Proved) {
	if len(manifest.Domains) == 0 {
		// NO DOMAINS IS NOT AN EMPTY ANNOUNCEMENT. A node holding no
		// replicated estate copies no log's rows, so it has nothing to say
		// about how far a log is covered, and a point claiming to reach no
		// domain would be refused anyway — see [coord.BackupPoint.Validate].
		return
	}
	point := coord.BackupPoint{
		Owner: s.nodeID,
		// THE INSTANT THE COPY STARTED, not the one it finished, on the
		// fleet's time rather than the manifest's own clock. Nothing in the
		// artefact is older than that, and the trim ages the state the copy
		// describes rather than how long writing it took.
		At:       taken,
		Dir:      dir,
		Streams:  map[string]coord.Position{},
		Verified: true,
		// THE WHOLE ARTEFACT, the same three sums the `backup_taken` line
		// logs: what an operator weighs against the disk it went to and
		// the link it is about to be shipped over. The objects were left
		// out, which for a company with files is most of it.
		Bytes: storeBytes(manifest) + snapshotSize(manifest.Streams) + objectBytes(manifest),
	}
	for stream, at := range manifest.Domains {
		point.Streams[stream] = coord.Position{
			Stream: stream, Generation: at.Generation, Seq: at.Seq,
		}
	}
	s.announcing.Lock()
	defer s.announcing.Unlock()
	if err := s.backups.PutBackupPoint(ctx, point); err != nil {
		log.WarnContext(ctx, "backup_unannounced", "dir", dir, "err", err)
	}
}
