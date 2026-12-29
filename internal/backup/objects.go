package backup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/crewlet/crewlet/internal/backoff"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/store"
)

// ObjectsDirName holds the objects a backup carries, each under the name the
// store keeps it under ([objstore.Key.Name]) — the layout an S3 backend's
// bucket has under its prefix, so restoring them is one sync of the directory
// into the bucket (docs/guides/backup.md).
const ObjectsDirName = "objects"

// ObjectIndexName is the digest list of every object a backup carries in its
// objects directory, one `<sha256>  files/<key>` line each in sha256sum's
// format, so `sha256sum -c` checks it and a restore verifies each object
// against it before a byte reaches a bucket.
const ObjectIndexName = "SHA256SUMS"

// Objects is how a backup reaches the company's files' bytes.
//
// The collector deletes a removed file's object once it is over a day old, so a
// week-old backup would restore rows whose objects a live store no longer
// holds. The backup carries every object a REQUIRED table of the store copy
// names, and every object a record the restore replays names (the package
// doc's "The objects follow the log"), read against internal/objstore/references:
// exactly the tables the collector's audit walks.
//
// A RETIRED OR DERIVED REFERENCE IS NOT CARRIED (ADR-0081): a retired row only
// holds a replaced object for a grace, and a derived row's object can be
// rebuilt, so neither is owed, copied, asked after or recorded lost.
type Objects struct {
	// Open streams one object back, checked against the row naming it
	// ([objstore.Store.Open]): a stream of the wrong bytes ends in
	// [objstore.ErrCorrupt] short of the object's size, never whole.
	Open func(ctx context.Context, o objstore.Object) (io.ReadCloser, error)

	// Stat asks the store what it holds under a key — the check a backup
	// whose objects ride a stream snapshot makes once the snapshot is
	// taken ([Objects.Stream]).
	Stat func(ctx context.Context, k objstore.Key) (objstore.Info, error)

	// Stream is which broker stream every object is in — the NATS backend's
	// bucket — which the backup snapshots with every other stream, so it copies
	// no object beside it: the snapshot is the copy, restored with the streams it
	// was taken with. "" where some object is elsewhere, and nil where none ever
	// is in one.
	//
	// ASKED ONCE, AS A BACKUP BEGINS, and still once the snapshot is taken: its
	// error, as [ErrObjectsMoved], is that the snapshot may lack some.
	Stream func() (name string, still func(ctx context.Context) error)

	// Bucket is the broker's stream that they may ride, "" where they never do. Where
	// some object is elsewhere the backup leaves it out: each is copied by itself then,
	// and a restore of what the bucket still has would take the bucket's whole
	// reservation of the broker for nobody.
	Bucket string
}

// ride is which stream every object is in as a backup begins, "" where it copies
// each by itself, and whether they all still are.
func (o *Objects) ride() (stream string, still func(context.Context) error) {
	if o != nil && o.Stream != nil {
		if stream, still = o.Stream(); stream != "" {
			return stream, still
		}
	}
	return "", func(context.Context) error { return nil }
}

// leftOut is the stream that a backup doesn't copy whose objects ride stream: the bucket
// that they may ride, and don't, every one of them.
func (o *Objects) leftOut(stream string) string {
	if o == nil || o.Bucket == stream {
		return ""
	}
	return o.Bucket
}

// ErrObjectsMoved is a backup that began while every object was in one stream, and
// ran on as they began to move elsewhere: one stored since is named by the logs'
// snapshots, and isn't in the stream's. The next backup copies each by itself.
var ErrObjectsMoved = errors.New("backup: the company's files began to move to another object store while it was " +
	"taken, so it may lack some of them: take it again")

// ObjectArtifact describes the objects inside a backup.
type ObjectArtifact struct {
	// Dir is where they are, relative to the backup directory — or, when
	// Stream is set, empty: the objects are in that stream's snapshot.
	Dir    string `json:"dir,omitempty"`
	Stream string `json:"stream,omitempty"`

	// Objects and Bytes are how many and how large — every object the
	// copy's Required rows or a replayed record names that the artefact
	// holds, a reused one included, since shipping the directory ships it.
	// On a stream, every such object the store was found holding once the
	// snapshot was taken, whose bytes that stream's snapshot already
	// counts.
	Objects int   `json:"objects"`
	Bytes   int64 `json:"bytes"`

	// Replayed is how many of Objects no row of the copy names: each named
	// by a record a restore replays from the copy's position — a file
	// written while the backup ran, whose row the restored log writes.
	Replayed int `json:"replayed,omitempty"`

	// Reused is how many of them were taken from this node's previous
	// backup on the same host (ReusedFrom) rather than read from the
	// store: a key is minted for one upload and never names other bytes,
	// so one an earlier backup already holds is the same object — linked
	// where the filesystem allows and copied where it does not, and read
	// back against its row either way. Each is a complete file of this
	// artefact, never a reference into the other one.
	Reused     int    `json:"reused,omitempty"`
	ReusedFrom string `json:"reused_from,omitempty"`

	// IndexSHA256 is the digest of the directory's [ObjectIndexName], which
	// lists Objects lines; empty when the objects ride a stream.
	IndexSHA256 string `json:"index_sha256,omitempty"`

	// Lost is every object the restored rows name that the object store does
	// not hold, or holds as other bytes than the row records, each with the file
	// naming it. ONLY WHERE THE RESTORED ROWS NAME IT: an object whose file a
	// record past the copy replaced or removed is owed by nothing a restore
	// brings back. A file rewritten by a record the applier reads past (an
	// evicted writer's) reads as replaced; the daily audit reports it anyway.
	//
	// RECORDED RATHER THAN REFUSED: refusing would not bring the object back and
	// would refuse every later backup, so the trim's backup term never advances
	// and every log grows over one lost file (`objects_missing` alerts). An
	// object the store could not ANSWER about may be intact: the backup is
	// refused ([ErrObjectsUnreachable]).
	Lost []LostObject `json:"lost,omitempty"`
}

// LostObject is one object a backup could not carry, and the file that names
// it: a key alone is a name nobody can look up.
type LostObject struct {
	Object  objstore.Key `json:"object"`
	NamedBy string       `json:"named_by"`
}

// ErrObjectsUnreachable is a backup owing objects it could not read and whose
// absence is not definite: the object store did not answer for them. It is
// refused rather than written without them, which would restore files whose
// bytes the fleet may still have.
var ErrObjectsUnreachable = errors.New("backup: the backup owes objects it could not read")

// backupFetchConcurrency is how many objects a backup reads from the store at
// once, on a store whose objects it copies (`s3`).
// THIRTY-TWO, because a first copy is bound by REQUEST LATENCY (in flight =
// rate x time per request): 1 Gbit/s of the large model's 550 KB objects needs
// about 230 GETs a second, each 100 to 200 ms to its first byte, so about
// thirty in flight. BenchmarkCarry at 100 ms: sixteen carried 107 to 117
// objects a second, thirty-two 193 to 199. NOT MORE: past the link, it sets the
// copy's length. Under S3's 5,500 GET a second per prefix; AT
// httpx.MaxIdleConnsPerHost (32), which a test holds, so every GET rides a warm
// pooled connection. A CLOSED LOOP: an object goes out only when one finishes,
// so a store that stopped answering is not sent the rest of a terabyte. Each
// worker streams through io.Copy's buffer: thirty-two buffers, never objects.
const backupFetchConcurrency = 32

// streamCheckConcurrency is how many objects a backup asks the store about at
// once, on a store whose objects ride a stream snapshot (`nats`).
//
// THIRTY-TWO, EQUAL TO THE COLLECTOR'S AUDIT ON PURPOSE: the question is the
// same one — a stat, on `nats` one read from the bucket stream's leader — asked
// of the same objects, and the audit's bound (collect.auditConcurrency) is
// where its measurement is recorded: natsobj's benchmark answered 4,800–8,600
// stats a second one at a time on a member and 15,000–19,000 with thirty-two
// out, so two million objects are about two minutes rather than four to seven.
// Asked one at a time, as the backup used to, they were the latter end to end.
// A closed loop for the reason [backupFetchConcurrency] is.
const streamCheckConcurrency = 32

// reference is one object a backup owes: what it must be, the row naming it
// and that row's table.
type reference = objstore.Reference

// objectPass is one backup's objects: the ones the store copy's Required
// tables name, read from the copy a page at a time and carried (`s3`) or asked
// after (`nats`) as they are read — never gathered first — and the ones the
// records a restore replays past the copy name ([window]).
//
// WHY STREAMED. Two million objects are two million references, half a
// gibibyte if all held before the first object is read. The copy is walked in
// ONE KEY ORDER across every Required table ([objstore.MergeWalks]), holding a
// page of each: a key two rows name comes out twice in a row, so
// de-duplicating is a comparison with the previous one, which also catches a
// key named as two different objects.
type objectPass struct {
	objs *Objects
	// stream is the one that they all ride, "" where each is copied.
	stream   string
	required []objstore.ReferenceTable
	// copyPath is the replicated copy the references are read from, opened
	// for each read and quiesced only once every read is done.
	copyPath string
	// root is <dir>/objects, where a copied object is written (`s3`), and
	// prev the previous backup's objects directory on this host, or empty.
	root, prev string
	// disk is the one root is on, which every object written draws on.
	disk *disk
	// pageRead is called after each read of the copy — nil but in a test,
	// which counts them to see that the copy is walked a page at a time.
	pageRead func()
	// deferredRead is called after each read of the records the copy
	// deferred, with how many it answered — nil but in a test.
	deferredRead func(rows int)

	// verifiers opens each declaring log's signed frames, by domain
	// ([verifiers]), under the service's keyring.
	verifiers map[string]*recordseal.Verifier

	// win is what the records past the copy name, read once the streams
	// are snapshotted ([objectPass.readWindow]) and only then.
	win window

	// mu guards everything below, written by up to a bound's visits at
	// once.
	mu sync.Mutex
	// art is the artefact, nil until the first object is owed — a backup
	// owing none carries no objects section at all.
	art *ObjectArtifact
	// unheld is the copy's objects the store answered it does not hold
	// (`s3`): read before the window is, so whether a restore names each is
	// judged once it has been ([objectPass.finish]). As many as the store
	// has lost — what the manifest lists anyway — never the inventory.
	unheld map[objstore.Key]reference
	// removed is how many objects the copy names that the store does not
	// hold and no restored row names: a record past the copy replaced or
	// removed the file.
	removed int

	// index is the open [ObjectIndexName] (`s3`), opened with the first
	// object carried, and indexSum the digest of what has been written to it.
	index    *os.File
	indexSum hash.Hash

	// retried is how many objects the store failed to answer for at least
	// once and then answered ([objectPass.retrying]) — logged when the pass
	// ends, so a store that is answering a backup only on its second try is
	// seen before it stops answering it at all.
	retried atomic.Int64
}

// newObjectPass is the objects of the backup going to dest, read from the
// replicated copy at copyPath, those the last backup's objects directory at prev
// holds taken from it, none where they ride stream.
func (s *Service) newObjectPass(dest *disk, copyPath, prev, stream string) (*objectPass, error) {
	required, err := s.requiredTables()
	if err != nil {
		return nil, err
	}
	p := &objectPass{objs: s.objects, stream: stream, required: required, copyPath: copyPath, disk: dest,
		root: filepath.Join(dest.dir, ObjectsDirName), pageRead: s.pageRead,
		deferredRead: s.deferredRead, win: newWindow(), unheld: map[objstore.Key]reference{}}
	// EVERY DECLARING LOG'S VERIFIER BEFORE A BYTE IS READ, for the reason
	// each declaration is held to name its log: a keyring that cannot open one
	// is found now, not once the copy has been carried.
	if p.verifiers, err = verifiers(p.required, s.ring); err != nil {
		return nil, fmt.Errorf("backup: open the declaring logs' records: %w", err)
	}
	if len(p.required) > 0 && !p.inStream() {
		p.prev = prev
	}
	return p, nil
}

// requiredTables is the declared tables whose objects a backup carries.
//
// EVERY DECLARATION IS VALIDATED BEFORE ANY IS LEFT OUT: sorted by
// [objstore.PassBackup]'s question alone, one stating no standing would be
// skipped as though it were retired — a live table missing from the backup
// with nothing failing, the default the standing exists to forbid. A RETIRED
// OR DERIVED TABLE IS LEFT OUT — see [Objects] — and its walk, built for the
// backup's pass, refuses to be read. And every Required one is held to say how
// its log names objects ([objstore.ReferenceTable.ValidateLog]) before a byte
// is read, rather than once the copy has been carried.
func (s *Service) requiredTables() ([]objstore.ReferenceTable, error) {
	var required []objstore.ReferenceTable
	for _, t := range s.tables {
		if err := t.Validate(); err != nil {
			return nil, fmt.Errorf("backup: %w", err)
		}
		// AFTER Validate, which has refused a standing that is none of the
		// three: only a Required table's objects are the company's to carry.
		if objstore.PassBackup.Reads(t.Standing) {
			required = append(required, t)
		}
	}
	for _, t := range required {
		if err := t.ValidateLog(); err != nil {
			return nil, fmt.Errorf("backup: %w", err)
		}
	}
	return required, nil
}

// inStream reports whether the objects ride a stream the backup snapshots.
func (p *objectPass) inStream() bool { return p.stream != "" }

// artifact is the pass's artefact, made on the first object owed. The caller
// holds mu.
func (p *objectPass) artifact() *ObjectArtifact {
	if p.art == nil {
		if p.inStream() {
			p.art = &ObjectArtifact{Stream: p.stream}
		} else {
			p.art = &ObjectArtifact{Dir: ObjectsDirName, ReusedFrom: p.prev}
		}
	}
	return p.art
}

// carryCopy copies every object the copy names into the backup, up to
// [backupFetchConcurrency] at once, taking each from the previous backup on
// this host where it is there and intact and reading the rest from the store.
//
// BEFORE THE STREAMS ARE SNAPSHOTTED, which makes an object the store no longer
// holds judgeable: the collector deletes an object only once a complete read of
// its estate finds no table naming it, so a copy's object it has deleted was
// un-named by a record applied before the deletion, hence before this read and
// the snapshot. That record lies in (P, L], which the window reads, and says
// whether a restore names the object ([objectPass.finish]). The collector's
// grace runs from the upload, so an old object goes within the hour of that
// record. On a stream it does nothing: the snapshot is the copy.
func (p *objectPass) carryCopy(ctx context.Context) error {
	if len(p.required) == 0 || p.inStream() {
		return nil
	}
	return p.walkCopy(ctx, backupFetchConcurrency, func(ctx context.Context, ref reference) error {
		return p.place(ctx, ref, false)
	})
}

// place carries one object into the backup (`s3`): counted when it lands —
// as replayed where only a record past the copy names it — and, when the store
// answers it does not hold it, set aside (an object of the copy, judged once
// the window is read) or judged at once (an object of the window, which is
// read by then).
func (p *objectPass) place(ctx context.Context, ref reference, replayed bool) error {
	if p.objs == nil || p.objs.Open == nil {
		return fmt.Errorf("%w: the backup owes objects — %s (%s) the first of them — and "+
			"this node runs no object store", ErrObjectsUnreachable, ref.NamedBy, ref.Object.Key)
	}
	reused, err := p.carry(ctx, ref)
	p.mu.Lock()
	defer p.mu.Unlock()
	art := p.artifact()
	switch {
	case err == nil:
		if ierr := p.indexLocked(ref.Object); ierr != nil {
			return ierr
		}
		art.Objects++
		art.Bytes += ref.Object.Size
		if reused {
			art.Reused++
		}
		if replayed {
			art.Replayed++
		}
		return nil
	case errors.Is(err, objstore.ErrNotFound), errors.Is(err, objstore.ErrCorrupt):
		if replayed {
			p.judgeReplayedLocked(ref)
		} else {
			p.unheld[ref.Object.Key] = ref
		}
		return nil
	case errors.Is(err, errDestination):
		// THE DESTINATION, not the store: every other object would fail
		// the same way, so the backup stops here.
		return err
	}
	return unanswered(ref, err)
}

// judgeCopiedLocked records an object of the copy the store does not hold:
// LOST where a restore names it, and otherwise removed — a record past the copy
// replaced or removed its file, and nothing restored names it. The caller
// holds mu.
//
// EXACT ON `s3`, where the copy's objects are read before the snapshot: one
// the collector had deleted was un-named before the snapshot began, by a record
// the window holds. On `nats` the question comes after the snapshot, so an
// object the collector deleted between the object stream's snapshot and the
// question is the one case judged lost although the snapshot holds it — the
// conservative direction.
func (p *objectPass) judgeCopiedLocked(ref reference) {
	if p.win.owesCopied(ref) {
		p.artifact().Lost = append(p.artifact().Lost, LostObject{Object: ref.Object.Key, NamedBy: ref.NamedBy})
		return
	}
	p.removed++
}

// judgeReplayedLocked records an object only the window names that the store
// does not hold: LOST where the row's last record leaves the restore naming it
// — a young object, which the collector never takes, so a store fault — and
// nothing where a later record replaced it again. The caller holds mu.
func (p *objectPass) judgeReplayedLocked(ref reference) {
	if p.win.owesReplayed(ref) {
		p.artifact().Lost = append(p.artifact().Lost, LostObject{Object: ref.Object.Key, NamedBy: ref.NamedBy})
	}
}

// finish completes the pass once the streams are snapshotted and the window
// read, and answers its artefact, nil when the backup owes no object. ON `s3`
// it judges the copy's objects the store did not hold, then carries every
// object only the window names ([backupFetchConcurrency] at once).
//
// ON `nats` it asks the store about every object the copy or only the window
// names ([streamCheckConcurrency] at once); one not held, held as other bytes
// than the row records, or unreadable ([objstore.ErrCorrupt]) is judged as on
// `s3`. AFTER THE SNAPSHOT, so a present answer means the snapshot holds it (a
// key is never reused); asked before, a deletion in between would restore a
// file with no bytes. The object stream is snapshotted after every log
// ([snapshotStreams]), so an object a log's record names was already stored.
func (p *objectPass) finish(ctx context.Context) (*ObjectArtifact, error) {
	if len(p.required) == 0 {
		return nil, nil
	}
	if p.inStream() {
		if err := p.walkCopy(ctx, streamCheckConcurrency, p.askCopied); err != nil {
			return nil, err
		}
	} else {
		p.mu.Lock()
		for _, k := range sortedKeys(p.unheld) {
			p.judgeCopiedLocked(p.unheld[k])
		}
		p.mu.Unlock()
	}
	keys := p.windowKeys()
	copied, err := p.copyNames(ctx, keys)
	if err != nil {
		return nil, err
	}
	if p.inStream() {
		err = bounded(ctx, streamCheckConcurrency, p.windowOnly(keys, copied), p.askReplayed)
	} else {
		err = bounded(ctx, backupFetchConcurrency, p.windowOnly(keys, copied),
			func(ctx context.Context, ref reference) error { return p.place(ctx, ref, true) })
	}
	if err != nil {
		return nil, err
	}
	if p.art != nil {
		sortLost(p.art.Lost)
		if !p.inStream() {
			if err := p.sealIndex(); err != nil {
				return nil, err
			}
			p.art.IndexSHA256 = hex.EncodeToString(p.indexSum.Sum(nil))
		}
	}
	return p.art, nil
}

// indexLocked appends one carried object to [ObjectIndexName], opening it on
// the first. The caller holds mu.
func (p *objectPass) indexLocked(o objstore.Object) error {
	if err := p.openIndexLocked(); err != nil {
		return err
	}
	line := fmt.Sprintf("%s  %s\n", o.Hash, o.Key.Name())
	if _, err := p.index.WriteString(line); err != nil {
		return fmt.Errorf("%w: write %s: %w", errDestination, p.index.Name(), err)
	}
	p.indexSum.Write([]byte(line))
	return nil
}

// openIndexLocked creates [ObjectIndexName] once. The caller holds mu, or is
// the only goroutine left.
func (p *objectPass) openIndexLocked() error {
	if p.index != nil {
		return nil
	}
	if err := os.MkdirAll(p.root, 0o700); err != nil {
		return fmt.Errorf("%w: create %s: %w", errDestination, p.root, err)
	}
	f, err := os.OpenFile(filepath.Join(p.root, ObjectIndexName), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("%w: create the object index: %w", errDestination, err)
	}
	p.index, p.indexSum = f, sha256.New()
	return nil
}

// sealIndex syncs and closes [ObjectIndexName], creating it empty where no
// object was carried, so every objects directory has one.
func (p *objectPass) sealIndex() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.openIndexLocked(); err != nil {
		return err
	}
	f := p.index
	p.index = nil
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("%w: sync the object index: %w", errDestination, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("%w: close the object index: %w", errDestination, err)
	}
	return nil
}

// dropIndex closes an index a failed pass left open. Safe on nil and twice.
func (p *objectPass) dropIndex() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.index != nil {
		_ = p.index.Close()
		p.index = nil
	}
}

// askCopied asks the store whether it holds one object the copy names, on a
// stream backup — see [objectPass.finish].
func (p *objectPass) askCopied(ctx context.Context, ref reference) error {
	held, err := p.ask(ctx, ref)
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !held {
		p.judgeCopiedLocked(ref)
		return nil
	}
	art := p.artifact()
	art.Objects++
	art.Bytes += ref.Object.Size
	return nil
}

// askReplayed asks the store whether it holds one object only the window
// names, on a stream backup.
func (p *objectPass) askReplayed(ctx context.Context, ref reference) error {
	held, err := p.ask(ctx, ref)
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !held {
		p.judgeReplayedLocked(ref)
		return nil
	}
	art := p.artifact()
	art.Objects++
	art.Bytes += ref.Object.Size
	art.Replayed++
	return nil
}

// ask is the store's answer about one object of a stream backup: held as the
// row records it, or definitely not — or the refusal of a store that did not
// answer.
func (p *objectPass) ask(ctx context.Context, ref reference) (bool, error) {
	if p.objs.Stat == nil {
		return false, fmt.Errorf("%w: the backup owes objects in %s — %s (%s) the first of "+
			"them — and this node cannot ask the store about them",
			ErrObjectsUnreachable, p.stream, ref.NamedBy, ref.Object.Key)
	}
	var info objstore.Info
	err := p.retrying(ctx, objstore.ReadBase, func(ctx context.Context) error {
		var serr error
		info, serr = p.objs.Stat(ctx, ref.Object.Key)
		return serr
	})
	switch {
	case errors.Is(err, objstore.ErrNotFound), errors.Is(err, objstore.ErrCorrupt):
		return false, nil
	case err != nil:
		return false, unanswered(ref, err)
	}
	return info.Size == ref.Object.Size && (info.Digest == "" || info.Digest == ref.Object.Hash), nil
}

// windowKeys is every object the window names, in key order — the order a
// store lists in and a refusal names the same object by every time.
func (p *objectPass) windowKeys() []objstore.Key { return sortedKeys(p.win.objects) }

// windowOnly yields the window's objects at keys the copy does not name, in
// key order; copied is the ones it does ([objectPass.copyNames]), whose object
// the copy's pass has carried or judged already — and a key the copy names as
// another object than the window does is refused, as two rows disagreeing are.
//
// NO I/O, because [bounded] calls it on its one feeding goroutine: what the
// copy names was looked up before the hand-off began, so a large object is
// never re-read on the goroutine every slot waits on.
func (p *objectPass) windowOnly(keys []objstore.Key,
	copied map[objstore.Key]reference) func(context.Context) (reference, bool, error) {

	next := 0
	return func(context.Context) (reference, bool, error) {
		for next < len(keys) {
			ref := p.win.objects[keys[next]]
			next++
			if c, also := copied[ref.Object.Key]; also {
				if c.Object != ref.Object {
					return reference{}, false, contradiction(c, ref)
				}
				continue
			}
			return ref, true, nil
		}
		return reference{}, false, nil
	}
}

// copyNames answers which of keys — the window's — the copy's Required tables
// name, and as what: a batch of [objstore.WalkPage] keys a statement, each a
// seek of the key column's index.
//
// ASKED OF THE COPY, never of the bytes the backup carried: whether a window
// object was already handled, and whether both name its key as one object, are
// questions about the copy's ROWS. Re-reading the carried file would cost a
// read and a digest of every such object (a gibibyte apiece at the tracker's
// largest) on the one goroutine handing objects to the readers. BOUNDED BY THE
// WINDOW, never by the inventory.
func (p *objectPass) copyNames(ctx context.Context, keys []objstore.Key) (map[objstore.Key]reference, error) {
	copied := map[objstore.Key]reference{}
	if len(keys) == 0 {
		return copied, nil
	}
	db, err := store.OpenEstate(ctx, store.EstateReplicated, p.copyPath, store.Options{})
	if err != nil {
		return nil, fmt.Errorf("backup: open the copy to ask which objects it names: %w", err)
	}
	defer func() { _ = db.Close() }()
	for _, t := range p.required {
		for from := 0; from < len(keys); from += objstore.WalkPage {
			batch := keys[from:min(from+objstore.WalkPage, len(keys))]
			query, err := t.ReferencesAmong(len(batch))
			if err != nil {
				return nil, fmt.Errorf("backup: %w", err)
			}
			args := make([]any, len(batch))
			for i, k := range batch {
				args[i] = k.String()
			}
			var found []reference
			if err := db.Read(ctx, func(tx *sql.Tx) error {
				// RESET ON EVERY RUN, for the reason the walk's pages are.
				found = found[:0]
				rows, qerr := tx.QueryContext(ctx, query, args...)
				if qerr != nil {
					return qerr
				}
				defer func() { _ = rows.Close() }()
				return t.ScanReferences(rows, func(obj objstore.Object, namedBy string) error {
					found = append(found, reference{Object: obj, NamedBy: namedBy, Table: t.Table})
					return nil
				})
			}); err != nil {
				return nil, fmt.Errorf("backup: ask the copy which of the objects past it %s "+
					"names: %w", t.Table, err)
			}
			for _, ref := range found {
				copied[ref.Object.Key] = ref
			}
		}
	}
	return copied, nil
}

// walkCopy hands every object the copy's Required tables name to visit, once
// each, in key order, up to limit at once ([bounded]). The copy is open for the
// walk and closed when it ends, however it ends.
func (p *objectPass) walkCopy(ctx context.Context, limit int,
	visit func(context.Context, reference) error) error {

	db, err := store.OpenEstate(ctx, store.EstateReplicated, p.copyPath, store.Options{})
	if err != nil {
		return fmt.Errorf("backup: open the copy to read the objects it names: %w", err)
	}
	defer func() { _ = db.Close() }()
	return bounded(ctx, limit, objectsNamed(db, p.required, p.pageRead), visit)
}

// objectsNamed yields every object db's required tables name, once each, in key
// order: read a page at a time, a key two rows name de-duplicated, and refused
// where they name it as two objects. pageRead, unless nil, is called after each
// read.
func objectsNamed(db *store.DB, required []objstore.ReferenceTable,
	pageRead func()) func(context.Context) (reference, bool, error) {

	read := func(ctx context.Context, fn func(*sql.Tx) error) (bool, error) {
		// COMPLETE, always: a copy is a file, and no record it could not
		// apply is pending against it. Of a live estate only the room a
		// backup needs is asked, which a pending record barely moves.
		rerr := db.Read(ctx, fn)
		if pageRead != nil {
			pageRead()
		}
		return true, rerr
	}
	walks := make([]objstore.NamedWalk, 0, len(required))
	for _, t := range required {
		walks = append(walks, objstore.NamedWalk{Name: t.Table,
			Walk: t.WalkOf(read, objstore.PassBackup)})
	}
	m := objstore.MergeWalks(walks...)
	var (
		prior reference
		begun bool
	)
	return func(ctx context.Context) (reference, bool, error) {
		for {
			ref, ok, err := m.Next(ctx)
			switch {
			case err != nil:
				return reference{}, false, fmt.Errorf("backup: %w", err)
			case !ok:
				return reference{}, false, nil
			}
			// THE MERGE HANDS A KEY TWO ROWS NAME ON ADJACENT, so the
			// one before is the only one it can repeat.
			if begun && ref.Object.Key == prior.Object.Key {
				if ref.Object != prior.Object {
					return reference{}, false, contradiction(prior, ref)
				}
				continue
			}
			prior, begun = ref, true
			return ref, true, nil
		}
	}
}

// bounded hands every reference next yields to visit, with up to limit visits
// running at once.
//
// NEXT IS CALLED ON THIS GOROUTINE ALONE — for the copy, a page of it read at a
// time — and only once a visit has a free slot: a hand-off waits for one. A
// VISIT THAT FAILS ENDS THE PASS — its context ends the others' and nothing more
// is handed on — and bounded returns only once every visit it started has
// ended, answering the first failure: nothing a visit started outlives the
// pass.
func bounded(ctx context.Context, limit int, next func(context.Context) (reference, bool, error),
	visit func(context.Context, reference) error) error {

	visits, vctx := errgroup.WithContext(ctx)
	visits.SetLimit(limit)
	var nextErr error
	for vctx.Err() == nil {
		ref, ok, err := next(vctx)
		if err != nil {
			nextErr = err
			break
		}
		if !ok {
			break
		}
		visits.Go(func() error { return visit(vctx, ref) })
	}
	// ON EVERY PATH, so no visit outlives the pass. A visit that failed is
	// the root of a walk that stopped for it, so it is the one reported —
	// unless the backup itself was stopped, whose visits all fail for that
	// reason and none of them for the store's.
	err := visits.Wait()
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case err != nil:
		return err
	}
	return nextErr
}

// sortedKeys is the keys of m in key order.
func sortedKeys(m map[objstore.Key]reference) []objstore.Key {
	out := make([]objstore.Key, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.SortFunc(out, objstore.Key.Compare)
	return out
}

// contradiction refuses a key two references name as two different objects.
//
// A KEY IS MINTED FOR ONE UPLOAD, so two rows giving it two digests or two
// sizes are a backup that contradicts itself, and one that verified the object
// against either would be certifying the other wrong.
func contradiction(a, b reference) error {
	return fmt.Errorf("backup: object %s is named as %s (%d bytes) by %s and as %s "+
		"(%d bytes) by %s — one key is one upload's bytes", a.Object.Key,
		a.Object.Hash, a.Object.Size, a.NamedBy, b.Object.Hash, b.Object.Size, b.NamedBy)
}

// unanswered is the refusal for an object the store did not answer for.
//
// THE FIRST ENDS THE PASS: the backup is refused for it whatever happens to
// the rest — it may well be intact in a store that did not answer, so a
// manifest without it would be a restore missing a file the fleet still has —
// and a store that stopped answering is not sent the rest of the inventory.
func unanswered(ref reference, err error) error {
	return fmt.Errorf("%w: the object store did not answer for %s (%s): %v — the "+
		"backup stopped asking; take it again once it answers",
		ErrObjectsUnreachable, ref.NamedBy, ref.Object.Key, err)
}

func sortLost(lost []LostObject) {
	sort.Slice(lost, func(i, j int) bool {
		return lost[i].Object.String() < lost[j].Object.String()
	})
}

// errDestination is a failure writing the backup itself rather than reading an
// object — the directory, not the store.
var errDestination = errors.New("backup: the destination")

// carry puts one object into the backup: from the previous backup when it
// holds an intact copy, else from the object store, whose read is retried
// ([objectPass.retrying]). It answers whether it was reused.
func (p *objectPass) carry(ctx context.Context, ref reference) (bool, error) {
	o := ref.Object
	if p.prev != "" {
		if ok, err := reuseObject(ctx, p.disk, p.root, p.prev, o); err != nil || ok {
			return ok, err
		}
	}
	return false, p.retrying(ctx, objstore.ReadBudget(o.Size), func(ctx context.Context) error {
		body, err := p.objs.Open(ctx, o)
		if err != nil {
			return err
		}
		defer func() { _ = body.Close() }()
		return writeObject(p.disk, p.root, o, body)
	})
}

// fetchAttempts is how many times a backup asks the store about one object (a
// read on `s3`, a stat on `nats`) before an indefinite failure refuses it
// ([unanswered]). FOUR, paced at [fetchRetryBase] doubling to
// [fetchRetryCeiling]: seven seconds in all, longer than a broker election's
// five and than a connection reset or stall. Each attempt is a read begun
// again at the first byte; worth it at a backup's scale, where one failure
// would refuse two million reads whole, with no manifest.
//
// NO LONGER THAN ONE BUDGET IN ALL: every attempt runs inside the object's read
// budget ([objstore.ReadBudget]; a stat's is [objstore.ReadBase]), in the SAME
// SLOT, so a retry never holds a slot longer than a single read and the bound
// on what is out at once holds.
const fetchAttempts = 4

// fetchRetryBase and fetchRetryCeiling pace [fetchAttempts] — see there.
const (
	fetchRetryBase    = time.Second
	fetchRetryCeiling = 5 * time.Second
)

// retrying runs try — one question about one object — until it answers, it
// fails definitely, or [fetchAttempts] are spent, all inside budget, and
// answers its last error. Definite is a store's own answer about the object
// ([objstore.ErrNotFound], [objstore.ErrCorrupt]) and a failure of the
// backup's own disk ([errDestination]), each of which asking again cannot
// change; so is the pass ending.
func (p *objectPass) retrying(ctx context.Context, budget time.Duration,
	try func(context.Context) error) error {

	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	for attempt := 1; ; attempt++ {
		err := try(ctx)
		switch {
		case err == nil:
			if attempt > 1 {
				p.retried.Add(1)
			}
			return nil
		case errors.Is(err, objstore.ErrNotFound), errors.Is(err, objstore.ErrCorrupt),
			errors.Is(err, errDestination), attempt == fetchAttempts, ctx.Err() != nil:
			return err
		}
		wait := time.NewTimer(backoff.Jitter(
			backoff.Doubling(attempt, fetchRetryBase, fetchRetryCeiling), 0.2))
		select {
		case <-wait.C:
		case <-ctx.Done():
			wait.Stop()
			return err
		}
	}
}

// reuseObject takes one object from the previous backup's directory, reporting
// false — and leaving nothing behind — when that copy is absent or is not the
// object its row records, so the caller reads it from the store.
//
// LINKED WHERE IT CAN BE, because an object never changes once written and a
// second name for the same file costs no disk at all; COPIED where the link is
// refused, a previous backup on another filesystem among them. Either way the
// bytes are READ BACK against the row before they count: a copy that rotted in
// the earlier artefact would otherwise be carried into every later one, and
// reading a local file is still a fraction of reading it from the store.
func reuseObject(ctx context.Context, dest *disk, root, prev string, o objstore.Object) (bool, error) {
	src := filepath.Join(prev, filepath.FromSlash(o.Key.Name()))
	dst := filepath.Join(root, filepath.FromSlash(o.Key.Name()))
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return false, fmt.Errorf("%w: create %s: %w", errDestination, filepath.Dir(dst), err)
	}
	if linkErr := os.Link(src, dst); linkErr != nil {
		if errors.Is(linkErr, os.ErrNotExist) || !intactAt(ctx, src, o) {
			return false, nil
		}
		f, err := os.Open(src)
		if err != nil {
			return false, nil //nolint:nilerr // A copy that will not open is no copy: it is read from the store instead.
		}
		defer func() { _ = f.Close() }()
		// CHECKED AGAIN AS IT IS COPIED: the file was intact a moment
		// ago, and a copy is the one that counts. A copy that fails the
		// check is read from the store instead; only the destination's
		// own failure stops the backup.
		err = writeObject(dest, root, o, &checked{r: f, o: o, digest: sha256.New()})
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, errDestination):
			return false, err
		}
		return false, nil
	}
	if !intactAt(ctx, dst, o) {
		// THE LINK GOES, never the earlier artefact's file: that one is
		// somebody's backup, and judging it is not this backup's place.
		if err := os.Remove(dst); err != nil {
			return false, fmt.Errorf("%w: remove %s: %w", errDestination, dst, err)
		}
		return false, nil
	}
	return true, nil
}

// intactAt reports whether the file at path is o's bytes, hashing it as it is
// read rather than holding it. A file that will not read is no copy, for the
// reason one that is not o is none: either way the object is read from the
// store instead.
func intactAt(ctx context.Context, path string, o objstore.Object) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	c := &checked{r: f, o: o, digest: sha256.New()}
	_, err = io.Copy(io.Discard, contextReader{ctx: ctx, r: c})
	return err == nil
}

// checked is a local copy of an object read back against its row: it ends in
// io.EOF only where exactly the row's size arrived and hashes to its digest.
type checked struct {
	r      io.Reader
	o      objstore.Object
	digest hash.Hash
	n      int64
}

func (c *checked) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	_, _ = c.digest.Write(p[:n])
	switch {
	case c.n > c.o.Size:
		return n, fmt.Errorf("%w: %s holds more than %d bytes", objstore.ErrCorrupt, c.o.Key, c.o.Size)
	case err == io.EOF && c.n != c.o.Size:
		return n, fmt.Errorf("%w: %s holds %d of %d bytes", objstore.ErrCorrupt, c.o.Key, c.n, c.o.Size)
	case err == io.EOF && objstore.Hash(hex.EncodeToString(c.digest.Sum(nil))) != c.o.Hash:
		return n, fmt.Errorf("%w: %s does not hash to its row's digest", objstore.ErrCorrupt, c.o.Key)
	}
	return n, err
}

// contextReader ends a read once ctx is done, so a backup that was cancelled
// stops hashing a gibibyte it no longer needs.
type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (c contextReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// writeObject streams one object into the backup under its own name, synced:
// written to a temporary name first and renamed once whole, so a file under
// an object's name is always the whole object. A read that fails leaves
// nothing behind and is answered as the read's own error; every failure of
// the backup's own disk is the destination's ([errDestination]).
func writeObject(dest *disk, root string, o objstore.Object, body io.Reader) error {
	path := filepath.Join(root, filepath.FromSlash(o.Key.Name()))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("%w: create %s: %w", errDestination, filepath.Dir(path), err)
	}
	partial := path + ".partial"
	f, err := os.OpenFile(partial, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("%w: write object %s: %w", errDestination, o.Key, err)
	}
	written, err := io.Copy(destWriter{f, dest}, body)
	if err == nil && written != o.Size {
		err = fmt.Errorf("%w: %s read as %d of %d bytes", objstore.ErrCorrupt, o.Key, written, o.Size)
	}
	if err == nil {
		if serr := f.Sync(); serr != nil {
			err = fmt.Errorf("%w: sync object %s: %w", errDestination, o.Key, serr)
		}
	}
	if cerr := f.Close(); err == nil && cerr != nil {
		err = fmt.Errorf("%w: close object %s: %w", errDestination, o.Key, cerr)
	}
	if err == nil {
		if rerr := os.Rename(partial, path); rerr != nil {
			err = fmt.Errorf("%w: name object %s: %w", errDestination, o.Key, rerr)
		}
	}
	if err != nil {
		_ = os.Remove(partial)
		return err
	}
	return nil
}

// destWriter tags a failure writing the backup's own file as the
// destination's, so io.Copy's error says which side failed: the disk having
// come to what the node must be left with ([disk.spend]) is one.
type destWriter struct {
	f    *os.File
	disk *disk
}

func (d destWriter) Write(p []byte) (int, error) {
	if err := d.disk.spend(len(p)); err != nil {
		return 0, fmt.Errorf("%w: write %s: %w", errDestination, d.f.Name(), err)
	}
	n, err := d.f.Write(p)
	if err != nil {
		return n, fmt.Errorf("%w: write %s: %w", errDestination, d.f.Name(), err)
	}
	return n, nil
}

// objectBytes is the size of every object the artefact holds beside its
// stream snapshots, or 0 — none where the objects ride a stream, whose
// snapshot's size already counts them.
func objectBytes(m Manifest) int64 {
	if m.Objects == nil || m.Objects.Stream != "" {
		return 0
	}
	return m.Objects.Bytes
}
