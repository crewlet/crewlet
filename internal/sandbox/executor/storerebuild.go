package executor

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/store"
)

// A SESSION STORE IS REBUILT THROUGH THE DRIVER, never rewritten in place
// (docs/concepts/code-sandbox.md, "A harness's SQLite store is rebuilt", has
// why): each store and its write-ahead log set aside, gzipped, as the first
// reading meets them ([storeAside]); once the archive is read, each unpacked
// in the node's rebuild room, read through the driver and written again into
// a fresh file, every value scrubbed at its own length ([rebuildStore]), the
// file checked ([checkRebuilt]) and kept at the archive's end. Each harness
// resumes the rebuild as its own store, and Grok Build's blobs keep their
// SHA-256 keys, which 2.0.15 does not check on resume:
// testdata/agy/1.5.30/store-rebuild/ and testdata/grok/2.0.15/store-rebuild/,
// each a measured.txt.

// extStore and extSQLite are the extensions of a member a take keeps as a
// session store: Antigravity CLI's conversation (`conversations/<id>.db`) and
// Grok Build's session store (`session.sqlite`), each a SQLite file.
const (
	extStore  = ".db"
	extSQLite = ".sqlite"
)

// storeLogSuffix names a store's write-ahead log beside it, which the driver
// replays as it reads the store; storeJournalSuffix its rollback journal,
// which no take keeps: a hot one refuses its store ([hotJournal]), and any
// other says nothing of it.
const (
	storeLogSuffix     = "-wal"
	storeJournalSuffix = "-journal"
)

// sqliteJournalMagic begins a rollback journal's header, and the count of the
// pages it holds follows it.
const sqliteJournalMagic = "\xd9\xd5\x05\xf9\x20\xa1\x63\xd7"

// hotJournal reports whether r, a rollback journal, holds pages of a write that
// did not end, which SQLite would play back before anything reads the store and
// the driver does not: its header's magic, and a page count that is not zero.
// Between writes journal_mode=PERSIST leaves the file with its header zeroed,
// and a count of zero is a write that had not yet reached the store.
func hotJournal(r io.Reader) (bool, error) {
	var head [len(sqliteJournalMagic) + 4]byte
	switch _, err := io.ReadFull(r, head[:]); {
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return false, nil // shorter than a header, which SQLite plays nothing of
	case err != nil:
		return false, err
	}
	magic, count := head[:len(sqliteJournalMagic)], head[len(sqliteJournalMagic):]
	return string(magic) == sqliteJournalMagic && binary.BigEndian.Uint32(count) != 0, nil
}

// errHotJournal refuses the store name for its hot journal.
func errHotJournal(name string) error {
	return errStoreRefused(name, "its rollback journal holds pages of a write that did not end")
}

// memberAside is the plan's kind for a member set aside ([storeAside]): no
// tar kind, so the second reading writes nothing where it stood. Its store is
// planned again, rebuilt, at the archive's end.
const memberAside byte = 0xff

// storeMember says what of a store the member name is: the store itself, its
// log, or its journal, named by the store's own member name; ok is false for
// a member that is none of them.
func storeMember(name string) (store string, log, journal, ok bool) {
	if base, found := strings.CutSuffix(name, storeLogSuffix); found && storeExt(base) {
		return base, true, false, true
	}
	if base, found := strings.CutSuffix(name, storeJournalSuffix); found && storeExt(base) {
		return base, false, true, true
	}
	return name, false, false, storeExt(name)
}

// storeExt says whether name is a session store's by its extension.
func storeExt(name string) bool {
	ext := path.Ext(name)
	return ext == extStore || ext == extSQLite
}

// errStoreRefused is a store a take does not keep, which refuses the take:
// the redaction's refusal ([errRedaction]), so the session is stamped with
// the reason and not kept.
func errStoreRefused(name, why string, args ...any) error {
	return &storeRefusal{name: name, why: fmt.Sprintf(why, args...)}
}

// storeRefusal is [errStoreRefused]'s error: the store's name and why, which
// a rebuild's child answers with ([storeRebuildAnswer]).
type storeRefusal struct{ name, why string }

func (r *storeRefusal) Error() string {
	return fmt.Sprintf("%v: the store %s is not kept: %s", errRedaction, memberNamed(r.name), r.why)
}

func (r *storeRefusal) Unwrap() error { return errRedaction }

// storeAside is a take's stores and their logs, each set aside gzipped as the
// spool writes, in a directory of its own in the take's spool directory and
// counted in the take's spool room ([spoolPlace.take]): what the spool would
// have held of them, so setting them aside asks no room of its own. Once the
// archive is read, each is rebuilt in the node's rebuild room
// ([storeAside.rebuildOne]). Every file it holds is removed by
// [storeAside.remove], which the plan's end calls on every way out.
type storeAside struct {
	place  spoolPlace
	stores []*asideStore
	// raw is what the stores and logs set aside come to as the archive holds
	// them, held to [executorkeep.StoreMaxBytes].
	raw int64
}

// asideStore is one store set aside: its directory, holding `store.gz` and,
// where the archive carries it, `store-wal.gz`; the archive members each came
// from (-1 for none yet), each's size in the archive and gzipped on the disk,
// and what its kept header holds.
type asideStore struct {
	name, kept, dir string
	storeAt, logAt  int
	storeN, logN    int64
	storeZ, logZ    int64
	mode            int64
	modTime         time.Time
	// releases are the holds its rebuild ends ([storeRelease]): none for a
	// session's store, whose run goes on from it.
	releases []storeRelease
}

// setAside gzips a store's or its log's member, member's place among the
// archive's members and h its header, into its store's directory. A reading
// that goes on from an earlier unit reads every member past it again, so what
// was set aside from member on is dropped first.
func (a *storeAside) setAside(member int, h *tar.Header, kept string, body io.Reader) error {
	name, log, journal, _ := storeMember(h.Name)
	if journal {
		hot, err := hotJournal(body)
		if err == nil && hot {
			err = errHotJournal(name)
		}
		return err
	}
	a.dropFrom(member)
	e := a.find(name)
	if e == nil {
		dir, err := os.MkdirTemp(a.place.dir, storeDirPrefix+"*")
		if err != nil {
			return fmt.Errorf("executor: a directory to rebuild a store in on this node's disk: %w", err)
		}
		e = &asideStore{name: name, dir: dir, storeAt: -1, logAt: -1}
		a.stores = append(a.stores, e)
	}
	if (log && e.logAt >= 0) || (!log && e.storeAt >= 0) {
		return errStoreRefused(name, "the archive holds %s twice", memberNamed(h.Name))
	}
	if h.Size < 0 || h.Size > executorkeep.StoreMaxBytes-a.raw {
		return errStoreRefused(name, "the take's stores and their logs come to more than the %d bytes a take "+
			"rebuilds", executorkeep.StoreMaxBytes)
	}
	f, err := os.OpenFile(e.packedPath(log), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("executor: setting a store aside on this node's disk: %w", err)
	}
	if log {
		e.logAt, e.logN = member, h.Size
	} else {
		e.storeAt, e.storeN, e.kept, e.mode, e.modTime = member, h.Size, kept, h.Mode&0o777, h.ModTime
	}
	a.raw += h.Size
	w := &takenWriter{w: f, place: a.place}
	n, err := gzipInto(w, io.LimitReader(body, h.Size))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if log {
		e.logZ = w.n
	} else {
		e.storeZ = w.n
	}
	if err == nil && n != h.Size {
		err = errMemberChanged(h.Name)
	}
	return err
}

// gzipInto writes src to w gzipped at the spool's level, and how many bytes
// of src it read.
func gzipInto(w io.Writer, src io.Reader) (int64, error) {
	zw, err := gzip.NewWriterLevel(w, unitSpoolGzipLevel)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(zw, src)
	if cerr := zw.Close(); err == nil {
		err = cerr
	}
	return n, err
}

// takenWriter is w with every byte taken from the take's spool room before it
// is written, n what it holds taken.
type takenWriter struct {
	w     io.Writer
	place spoolPlace
	n     int64
}

func (t *takenWriter) Write(p []byte) (int, error) {
	if t.place.take != nil {
		if err := t.place.take(int64(len(p))); err != nil {
			return 0, fmt.Errorf("%w: %w", errUnitSpoolPastRoom, err)
		}
	}
	n, err := t.w.Write(p)
	t.n += int64(n)
	if short := len(p) - n; short > 0 && t.place.give != nil {
		t.place.give(int64(short))
	}
	return n, err
}

// storeDirPrefix names a store's directory in its take's spool directory.
const storeDirPrefix = "store-"

// first is the first of the archive's members e set aside.
func (e *asideStore) first() int {
	if e.storeAt < 0 || (e.logAt >= 0 && e.logAt < e.storeAt) {
		return e.logAt
	}
	return e.storeAt
}

func (e *asideStore) storePath() string { return filepath.Join(e.dir, "store") }
func (e *asideStore) logPath() string   { return e.storePath() + storeLogSuffix }
func (e *asideStore) copyPath() string  { return filepath.Join(e.dir, "copy") }

// packedPath is where the store's member, or its log's, is set aside gzipped.
func (e *asideStore) packedPath(log bool) string {
	if log {
		return e.logPath() + ".gz"
	}
	return e.storePath() + ".gz"
}

// find is the store set aside as name, nil for none.
func (a *storeAside) find(name string) *asideStore {
	for _, e := range a.stores {
		if e.name == name {
			return e
		}
	}
	return nil
}

// dropFrom drops every file set aside from the archive's member member on.
func (a *storeAside) dropFrom(member int) {
	for _, e := range a.stores {
		if e.storeAt >= member {
			a.drop(e.packedPath(false), &e.storeZ)
			a.raw -= e.storeN
			e.storeAt, e.storeN = -1, 0
		}
		if e.logAt >= member {
			a.drop(e.packedPath(true), &e.logZ)
			a.raw -= e.logN
			e.logAt, e.logN = -1, 0
		}
	}
	a.stores = slices.DeleteFunc(a.stores, func(e *asideStore) bool {
		if e.storeAt < 0 && e.logAt < 0 {
			_ = os.RemoveAll(e.dir)
			return true
		}
		return false
	})
}

// drop removes the file at p, giving the n bytes it held back to the take's
// spool room.
func (a *storeAside) drop(p string, n *int64) {
	_ = os.Remove(p)
	if a.place.give != nil && *n > 0 {
		a.place.give(*n)
	}
	*n = 0
}

// forget removes e's files and gives back what they held.
func (a *storeAside) forget(e *asideStore) {
	a.drop(e.packedPath(false), &e.storeZ)
	a.drop(e.packedPath(true), &e.logZ)
	a.raw -= e.storeN + e.logN
	_ = os.RemoveAll(e.dir)
	a.stores = slices.DeleteFunc(a.stores, func(x *asideStore) bool { return x == e })
}

// remove removes every file set aside and gives back what they held: the
// plan's end, on every way out ([tarPlan.letGo]).
func (a *storeAside) remove() {
	if a == nil {
		return
	}
	a.dropFrom(0)
}

// rebuildInto rebuilds every store set aside into the plan's spool, each a
// regular member at the archive's end under its own kept header, in the
// order the archive held them, and removes it.
func (a *storeAside) rebuildInto(ctx context.Context, plan *tarPlan, s scrubber, ended func() error) error {
	slices.SortFunc(a.stores, func(x, y *asideStore) int { return x.first() - y.first() })
	for len(a.stores) > 0 {
		e := a.stores[0]
		if e.storeAt < 0 {
			return errStoreRefused(e.name, "the archive holds its write-ahead log without the store")
		}
		var n *counted
		if err := a.rebuildOne(ctx, e, plan.gate, s, ended, func() (io.Writer, error) {
			if err := writeMemberHeader(plan.spool, e.kept, e.mode, e.modTime); err != nil {
				return nil, err
			}
			plan.members.putByte(tar.TypeReg)
			n = &counted{w: plan.spool}
			return n, nil
		}); err != nil {
			return err
		}
		plan.members.putNumber(uint64(n.n))
		a.forget(e)
		if err := plan.holdPast(); err != nil {
			return err
		}
	}
	return nil
}

// rebuildOne rebuilds e into what into opens, once e is unpacked, in the room
// its rebuild reserves of the node's (executorkeep.StoreRebuildBytes): its
// store and log unpacked for the driver, their gzip given back to the spool,
// and the copy.
//
// LOCK ORDER: the take's spool room (held since before the scrub), then the
// scrub's large slot for a store past [scrubPieceBaseBytes], as any one text
// the scrub redacts as one holds it ([pieceGate.pieces]), and which a take
// may hold already ([tarPlan.holdPast]), then the rebuild room. A holder of
// the rebuild room waits for neither, the spool's writes refusing rather than
// waiting, so a take waiting for it holds nothing its holders wait for.
func (a *storeAside) rebuildOne(ctx context.Context, e *asideStore, gate pieceGate, s scrubber,
	ended func() error, into func() (io.Writer, error)) error {
	if gate.hold != nil && e.storeN+e.logN > scrubPieceBaseBytes {
		if err := gate.hold(); err != nil {
			return err
		}
		if gate.drop != nil {
			defer gate.drop()
		}
	}
	release := func() {}
	if a.place.rebuild != nil {
		var err error
		if release, err = a.place.rebuild(ctx, e.storeN+e.logN); err != nil {
			return fmt.Errorf("executor: the store %s was not rebuilt: %w", memberNamed(e.name), err)
		}
	}
	defer release()
	defer func() {
		for _, p := range []string{e.storePath(), e.logPath()} {
			_ = os.Remove(p)
		}
	}()
	if err := e.unpack(ended); err != nil {
		return err
	}
	a.drop(e.packedPath(false), &e.storeZ)
	a.drop(e.packedPath(true), &e.logZ)
	dst, err := into()
	if err != nil {
		return err
	}
	return rebuildStore(ctx, e, dst, s, ended)
}

// unpack writes e's store and its log out of their gzip, for the driver to
// read.
func (e *asideStore) unpack(ended func() error) error {
	if err := unpackFile(e.packedPath(false), e.storePath(), e.storeN, ended); err != nil {
		return err
	}
	if e.logAt < 0 {
		return nil
	}
	return unpackFile(e.packedPath(true), e.logPath(), e.logN, ended)
}

// unpackFile writes the n bytes gzipped at from to a new file at to.
func unpackFile(from, to string, n int64, ended func() error) error {
	in, err := os.Open(from) //nolint:gosec // the take's own spool directory
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	zr, err := gzip.NewReader(in)
	if err != nil {
		return fmt.Errorf("executor: reading a store set aside: %w", err)
	}
	out, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("executor: writing a store out to rebuild it: %w", err)
	}
	_, err = io.CopyN(out, endingRead{r: zr, ended: ended}, n)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}

// sqliteHeader is the 100 bytes a SQLite file begins with, of which the
// rebuild reads its magic, its page size and its text encoding.
const (
	sqliteHeaderBytes = 100
	sqliteMagic       = "SQLite format 3\x00"
)

// readStoreHeader reads a store's page size off its header, refusing a file
// that is no SQLite file, or whose text is UTF-16, which the driver does not
// read.
func readStoreHeader(name, p string) (pageSize int, err error) {
	f, err := os.Open(p) //nolint:gosec // the take's own spool directory
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()
	h := make([]byte, sqliteHeaderBytes)
	if _, err = io.ReadFull(f, h); err != nil || string(h[:len(sqliteMagic)]) != sqliteMagic {
		return 0, errStoreRefused(name, "it is no SQLite file")
	}
	if enc := binary.BigEndian.Uint32(h[56:60]); enc != 0 && enc != 1 {
		return 0, errStoreRefused(name, "its text is UTF-16 (encoding %d), which the driver does not read", enc)
	}
	pageSize = int(binary.BigEndian.Uint16(h[16:18]))
	if pageSize == 1 {
		pageSize = 1 << 16
	}
	return pageSize, nil
}

// storeObject is one row of a store's schema.
type storeObject struct {
	kind, name string
	sql        sql.NullString
}

// rebuildStore rebuilds the store e holds, its log replayed, into a fresh file
// through the driver, in a process of its own ([rebuildInChild]), and writes
// that file to dst: its page size, every table with every row at its own
// rowid and each value scrubbed at its own length ([scrubStoreValue]), every
// index, view and trigger, its user_version and application_id; then the
// engine checks the file ([checkRebuilt]). Every refusal names why
// ([errStoreRefused]).
func rebuildStore(ctx context.Context, e *asideStore, dst io.Writer, s scrubber, ended func() error) error {
	copyLog := e.copyPath() + storeLogSuffix
	defer func() {
		for _, p := range []string{e.copyPath(), copyLog} {
			_ = os.Remove(p)
		}
	}()
	if err := rebuildInChild(ctx, e, storeRebuildLimitsOf(e.storeN+e.logN), s); err != nil {
		return err
	}
	if err := checkRebuilt(e.name, e.copyPath(), s); err != nil {
		return err
	}
	f, err := os.Open(e.copyPath())
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	_, err = io.Copy(dst, endingRead{r: f, ended: ended})
	return err
}

// refusedRead is a store the driver could not open or read: refused, named
// as a virtual table where its file declares one, which the driver does not
// read.
func refusedRead(e *asideStore, err error) error {
	if fileHolds(e.storePath(), "CREATE VIRTUAL TABLE") {
		return errStoreRefused(e.name, "it declares a virtual table, which the driver does not read: %v", err)
	}
	return errStoreRefused(e.name, "the driver cannot read it: %v", err)
}

// fileHolds says whether the file at p holds word, in any case, read a
// mebibyte at a time.
func fileHolds(p, word string) bool {
	f, err := os.Open(p) //nolint:gosec // the take's own spool directory
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	want, buf := []byte(word), make([]byte, 1<<20)
	var tail []byte
	for {
		n, err := f.Read(buf)
		joined := bytes.ToUpper(append(slices.Clip(tail), buf[:n]...))
		if bytes.Contains(joined, want) {
			return true
		}
		tail = joined[max(0, len(joined)-len(want)+1):]
		if err != nil {
			return false
		}
	}
}

// rebuild is one store's rebuild in flight.
type rebuild struct {
	e        *asideStore
	from, to *sql.DB
	s        scrubber
	marks    *storeMarkers
	// buffers lends every value's redaction the one set of stage buffers it
	// writes through ([scrubStoreValue]).
	buffers *redact.StageBuffers
	ended   func() error
	// room is what the copy and its log may hold of the store's rebuild room,
	// beside the store and log it reads ([executorkeep.StoreCopyBytes]), each
	// file held to it by the child's file-size limit; held is what the copy's
	// pages are held to, the room or [executorkeep.StoreMaxBytes], the less.
	room, held int64
	// sequenced says the store holds sqlite_sequence.
	sequenced bool
}

// driverTablePrefix begins the name of every object the driver keeps of its
// own, and driverSequencePrefix the table it keeps beside each AUTOINCREMENT
// table, the table's name after it.
const (
	driverTablePrefix    = "__turso_internal_"
	driverSequencePrefix = driverTablePrefix + "seq___turso_internal_autoincrement_"
)

// storeCopyPageFloor is the least page size a copy is written at: SQLite's
// default. The store's own is kept above it; below it, the driver's insert of
// a row costs twice the memory (measured: a 239 MiB row at 512-byte pages, the
// child's peak 1.83 GiB resident with the copy at 4096 and 2.07 at 512).
// Readers take a file's page size from its header, so nothing reads it
// differently.
const storeCopyPageFloor = 4096

// run writes the copy.
func (r *rebuild) run(ctx context.Context, pageSize int) error {
	var userVersion, appID int64
	if err := r.from.QueryRowContext(ctx, "PRAGMA user_version").Scan(&userVersion); err != nil {
		return refusedRead(r.e, err)
	}
	if err := r.from.QueryRowContext(ctx, "PRAGMA application_id").Scan(&appID); err != nil {
		return refusedRead(r.e, err)
	}
	objects, err := r.schema(ctx)
	if err != nil {
		return err
	}
	// A SCRATCH FILE: nothing of it outlives the take, so no commit waits on
	// the disk. Its pages are held within its room, so the copy's own file,
	// which a checkpoint may write past its end, never meets the file-size
	// limit ([rebuild.refused]); a room short of one page holds no copy, and
	// the driver would write its first page past it. Its cache is twice those
	// pages, so a row's pages reach the log once, as it commits: the driver
	// spills a row's pages into the log past its cache, and the commit writes
	// them again (measured: a 40 MiB row's log at 1.9 times it at the default,
	// a 250 MiB row's at 1.07 with the bound's pages). It takes memory as it fills.
	pageSize = max(pageSize, storeCopyPageFloor)
	r.held = min(r.room, executorkeep.StoreMaxBytes)
	pages := r.held / int64(pageSize)
	if pages < 1 {
		return r.pastRoom()
	}
	if err = r.pragmas(ctx, fmt.Sprintf("PRAGMA page_size = %d", pageSize), "PRAGMA synchronous = OFF",
		fmt.Sprintf("PRAGMA max_page_count = %d", pages), fmt.Sprintf("PRAGMA cache_size = %d", 2*pages)); err != nil {
		return err
	}
	for _, o := range objects {
		if o.kind == "table" {
			if err = r.exec(ctx, o); err != nil {
				return err
			}
		}
	}
	var tables []string
	for _, o := range objects {
		if o.kind == "table" {
			if err = r.copyTable(ctx, o.name); err != nil {
				return err
			}
			tables = append(tables, o.name)
		}
	}
	for _, rl := range r.e.releases {
		if err = r.release(ctx, rl, tables); err != nil {
			return err
		}
	}
	if err = r.carrySequences(ctx); err != nil {
		return err
	}
	for _, kind := range []string{"index", "view", "trigger"} {
		for _, o := range objects {
			if o.kind == kind && o.sql.Valid {
				if err = r.exec(ctx, o); err != nil {
					return err
				}
			}
		}
	}
	if err = r.pragmas(ctx, fmt.Sprintf("PRAGMA user_version = %d", userVersion),
		fmt.Sprintf("PRAGMA application_id = %d", appID)); err != nil {
		return err
	}
	if err = r.fold(ctx); err != nil {
		return err
	}
	var integrity string
	if err = r.to.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		return errStoreRefused(r.e.name, "its copy fails the driver's integrity check: %q %v", integrity, err)
	}
	return nil
}

// schema reads the store's schema, in the order it was written, refusing a
// virtual table and a table WITHOUT ROWID, neither of which the rebuild writes
// as SQLite does. SQLite's own objects are left out: its automatic indexes,
// which their tables' constraints make again, ANALYZE's statistics, which hold
// copies of indexed values and which no harness needs to resume, and
// sqlite_sequence, which the copy's AUTOINCREMENT tables make again and
// [rebuild.carrySequences] fills. So is the driver's sequence of each of the
// store's AUTOINCREMENT tables, which a store rebuilt before holds and its
// table makes again. Any other object named as the driver's is refused: the
// driver refuses to write it, and no store it did not write has one.
func (r *rebuild) schema(ctx context.Context) ([]storeObject, error) {
	rows, err := r.from.QueryContext(ctx, "SELECT type, name, sql FROM sqlite_schema ORDER BY rowid")
	if err != nil {
		return nil, refusedRead(r.e, err)
	}
	var all []storeObject
	for rows.Next() {
		var o storeObject
		if err = rows.Scan(&o.kind, &o.name, &o.sql); err != nil {
			_ = rows.Close()
			return nil, refusedRead(r.e, err)
		}
		all = append(all, o)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, refusedRead(r.e, err)
	}
	autoincrement := map[string]bool{}
	for _, o := range all {
		if o.kind == "table" && autoincrementTable(o.sql.String) {
			autoincrement[strings.ToLower(o.name)] = true
		}
	}
	var objects []storeObject
	for _, o := range all {
		lower := strings.ToLower(o.name)
		switch {
		case lower == "sqlite_sequence":
			r.sequenced = true
			continue
		case o.kind == "table" && strings.HasPrefix(lower, driverSequencePrefix) &&
			autoincrement[strings.TrimPrefix(lower, driverSequencePrefix)]:
			continue
		case strings.HasPrefix(lower, driverTablePrefix):
			return nil, errStoreRefused(r.e.name, "its %s %s takes a name the driver keeps for its own",
				keptString(r.s, o.kind), keptString(r.s, o.name))
		case strings.HasPrefix(lower, "sqlite_"):
			continue
		case o.kind == "table" && virtualTable(o.sql.String):
			return nil, errStoreRefused(r.e.name, "its table %s is a virtual table, which the rebuild does not write",
				keptString(r.s, o.name))
		case o.kind == "table" && withoutRowid(o.sql.String):
			return nil, errStoreRefused(r.e.name, "its table %s is WITHOUT ROWID, which the driver writes only "+
				"under an experimental feature", keptString(r.s, o.name))
		}
		objects = append(objects, o)
	}
	return objects, nil
}

// autoincrementTable says whether a table's CREATE text declares an
// AUTOINCREMENT column: the keyword as a word of the text ([sqlToken]), never
// within a string, a quoted name or a comment, where the text may spell it as
// anything.
func autoincrementTable(create string) bool {
	for i := 0; i < len(create); {
		_, word, next, ok := sqlToken(create, i)
		if !ok {
			return false
		}
		if strings.EqualFold(word, "AUTOINCREMENT") {
			return true
		}
		i = next
	}
	return false
}

// carrySequences sets each AUTOINCREMENT table's sequence in the copy to the
// store's where that is past the copy's own: the copy's rows set it only to
// their largest id, and a harness's next row must take an id past every one
// the store gave, a deleted row's included. A row is kept under the table's
// name as the copy holds it, which the driver may have lowercased. A store
// whose every AUTOINCREMENT table is dropped keeps sqlite_sequence empty, and
// carries nothing.
func (r *rebuild) carrySequences(ctx context.Context) error {
	if !r.sequenced {
		return nil
	}
	rows, err := r.from.QueryContext(ctx, "SELECT name, seq FROM sqlite_sequence")
	if err != nil {
		return refusedRead(r.e, err)
	}
	type sequence struct {
		name string
		seq  int64
	}
	var seqs []sequence
	for rows.Next() {
		var s sequence
		if err = rows.Scan(&s.name, &s.seq); err != nil {
			_ = rows.Close()
			return refusedRead(r.e, err)
		}
		seqs = append(seqs, s)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return refusedRead(r.e, err)
	}
	for _, s := range seqs {
		name, err := r.scrubbedName(ctx, s.name)
		if err != nil {
			return err
		}
		var table string
		err = r.to.QueryRowContext(ctx, "SELECT name FROM sqlite_schema WHERE type = 'table' AND lower(name) = "+
			"lower(?)", name).Scan(&table)
		if errors.Is(err, sql.ErrNoRows) {
			continue // a row naming no table the store holds, which nothing reads
		}
		if err != nil {
			return r.refused(err)
		}
		var have sql.NullInt64
		err = r.to.QueryRowContext(ctx, "SELECT seq FROM sqlite_sequence WHERE name = ?", table).Scan(&have)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			_, err = r.to.ExecContext(ctx, "INSERT INTO sqlite_sequence(name, seq) VALUES (?, ?)", table, s.seq)
		case err == nil && have.Int64 < s.seq:
			_, err = r.to.ExecContext(ctx, "UPDATE sqlite_sequence SET seq = ? WHERE name = ?", s.seq, table)
		}
		if err != nil {
			return r.refused(err)
		}
	}
	return r.account(ctx)
}

// virtualTable says whether a table's CREATE text declares a virtual table.
func virtualTable(create string) bool {
	return strings.HasPrefix(strings.ToUpper(strings.Join(strings.Fields(create), " ")), "CREATE VIRTUAL TABLE")
}

// withoutRowid says whether a table's CREATE text ends WITHOUT ROWID: among
// its options after the column list's closing parenthesis.
func withoutRowid(create string) bool {
	opts := create[strings.LastIndexByte(create, ')')+1:]
	return strings.Contains(strings.ToUpper(strings.Join(strings.Fields(opts), " ")), "WITHOUT ROWID")
}

// exec runs a schema row of the store's on the copy, its text scrubbed as a
// value is and refused unless it is one statement making an object of its
// row's kind ([oneStatementOf]).
func (r *rebuild) exec(ctx context.Context, o storeObject) error {
	scrubbed, err := scrubStoreValue(ctx, []byte(o.sql.String), r.s, r.marks, r.buffers)
	if err != nil {
		return err
	}
	if !oneStatementOf(o.kind, string(scrubbed)) {
		return errStoreRefused(r.e.name, "its %s %s is not one statement making a %s", keptString(r.s, o.kind),
			keptString(r.s, o.name), keptString(r.s, o.kind))
	}
	if _, err = r.to.ExecContext(ctx, string(scrubbed)); err != nil {
		return r.refused(err)
	}
	return r.account(ctx)
}

// fold checkpoints the copy's log into the copy ([store.Checkpoint]), since
// the copy alone is handed back: a checkpoint the copy refused is read as any
// statement ([rebuild.refused]), and one that left the log unfolded is handed
// on as it is, the volume's ([copyVolumeErrno]).
func (r *rebuild) fold(ctx context.Context) error {
	err := store.Checkpoint(ctx, r.to, r.e.copyPath())
	if err == nil || errors.Is(err, store.ErrCheckpointIncomplete) {
		return err
	}
	return r.refused(err)
}

// pragmas runs each of ps on the copy, a refusal read as any statement's
// ([rebuild.refused]): a pragma writes frames too, which can pass the room.
func (r *rebuild) pragmas(ctx context.Context, ps ...string) error {
	for _, p := range ps {
		if _, err := r.to.ExecContext(ctx, p); err != nil {
			return r.refused(fmt.Errorf("%q: %w", p, err))
		}
	}
	return nil
}

// refused is a statement on the copy the copy refused, the marks read
// first, since a mark names its refusal whatever the files hold: two values
// the scrub made equal colliding in a unique column (the constraint mark,
// [store.ErrConstraint], its kind in the words behind it); a copy past its
// pages (the full mark, [store.ErrFull], which a full disk never carries),
// told past whichever bound held them; the volume's refusal (the errno the
// store marks), none of the store's, handed on as it is
// ([storeRebuildAnswer.Volume]); a log at its room, the file-size
// limit's refusal, which the driver hands on as words alone (the kernel
// writes up to the limit and refuses past it, and the log is written in
// order, so a log refused stands at its room); or else what the driver said.
func (r *rebuild) refused(err error) error {
	if errors.Is(err, store.ErrConstraint) && strings.Contains(err.Error(), "UNIQUE constraint failed") {
		return errStoreRefused(r.e.name, "two of its values the scrub made equal collide in a unique column: %v", err)
	}
	if errors.Is(err, store.ErrFull) && r.held < executorkeep.StoreMaxBytes {
		return r.pastRoom()
	}
	if errors.Is(err, store.ErrFull) {
		return errStoreRefused(r.e.name, "its copy would pass the %d bytes a store is rebuilt within",
			executorkeep.StoreMaxBytes)
	}
	if copyVolumeErrno(err) != 0 {
		return err
	}
	if fileBytes(r.e.copyPath()+storeLogSuffix) >= r.room {
		return r.pastRoom()
	}
	return errStoreRefused(r.e.name, "its copy refused %v", err)
}

// pastRoom is a statement on a copy past the room its rebuild holds for it.
func (r *rebuild) pastRoom() error {
	return errStoreRefused(r.e.name, "its copy or the copy's log would pass the %d bytes its rebuild holds "+
		"for them", r.room)
}

// copyTable copies table's every row at its rowid, each value scrubbed, one
// row a transaction, so the copy's log holds one row's pages past what
// [rebuild.account] last let it reach. INSERT OR ABORT overrides a table's own
// REPLACE: a row the scrub made equal to another refuses the store rather than
// replacing it. Each column is read as `+column`, SQLite's no-op on any value,
// so the driver sees no declared type: it parses a text in a column declared
// DATE, DATETIME or TIMESTAMP into a time and writes it back in its own format.
//
// A ROW PAST [storeRowApartBytes] IS COPIED APART, once the table's read has
// ended: read again by its rowid and its read closed before its write, so the
// driver's hold of it as read and the engine's as scanned are gone while the
// driver writes it, the costliest moment of a rebuild.
func (r *rebuild) copyTable(ctx context.Context, table string) error {
	cols, err := r.columns(ctx, table)
	if err != nil {
		return err
	}
	names, reads := []string{"rowid"}, []string{"rowid"}
	for _, c := range cols {
		names, reads = append(names, quoteIdent(c)), append(reads, "+"+quoteIdent(c))
	}
	read := "SELECT " + strings.Join(reads, ", ") + " FROM " + quoteIdent(table)
	copied, err := r.scrubbedName(ctx, table)
	if err != nil {
		return err
	}
	insert, err := r.to.PrepareContext(ctx, "INSERT OR ABORT INTO "+quoteIdent(copied)+"("+strings.Join(names, ", ")+
		") VALUES("+strings.TrimSuffix(strings.Repeat("?, ", len(names)), ", ")+")")
	if err != nil {
		return r.refused(err)
	}
	defer func() { _ = insert.Close() }()
	row := newStoreRow(len(names))
	apart, err := r.copyRows(ctx, read, row, insert)
	if err != nil {
		return err
	}
	for _, rowid := range apart {
		debug.FreeOSMemory() // the read's copies of this row, and the last row's
		if err = r.readApart(ctx, read+" WHERE rowid = "+strconv.FormatInt(rowid, 10), row); err != nil {
			return err
		}
		if err = r.copyRow(ctx, row, insert, true); err != nil {
			return err
		}
	}
	return nil
}

// storeRowApartBytes is the row past which [rebuild.copyTable] copies a row
// apart: at 1 MiB the extra read by rowid costs nothing beside the row's own
// copies, and no harness's row is near it. Measured, a 239 MiB row at
// 512-byte pages peaked at 3.0 GiB resident copied in place and at 2.07 GiB
// apart.
const storeRowApartBytes = 1 << 20

// storeRow is one row as read and as written: its cells as scanned, the
// pointers the scan writes through, and its values as scrubbed.
type storeRow struct {
	cells  []storeCell
	ptrs   []any
	values []any
}

func newStoreRow(n int) *storeRow {
	row := &storeRow{cells: make([]storeCell, n), ptrs: make([]any, n), values: make([]any, n)}
	for i := range row.cells {
		row.ptrs[i] = &row.cells[i]
	}
	return row
}

// bytes is what the row's texts and blobs hold.
func (row *storeRow) bytes() int64 {
	var n int64
	for _, c := range row.cells {
		switch v := c.v.(type) {
		case string:
			n += int64(len(v))
		case []byte:
			n += int64(len(v))
		}
	}
	return n
}

// copyRows copies the rows read reads through insert, and answers the rowid
// of each row past [storeRowApartBytes] in place of copying it.
func (r *rebuild) copyRows(ctx context.Context, read string, row *storeRow, insert *sql.Stmt) ([]int64, error) {
	rows, err := r.from.QueryContext(ctx, read)
	if err != nil {
		return nil, refusedRead(r.e, err)
	}
	defer func() { _ = rows.Close() }()
	var large []int64
	for rows.Next() {
		if err = readEnded(r.ended); err != nil {
			return nil, err
		}
		if err = rows.Scan(row.ptrs...); err != nil {
			return nil, refusedRead(r.e, err)
		}
		if rowid, ok := row.cells[0].v.(int64); ok && row.bytes() > storeRowApartBytes {
			large = append(large, rowid)
			clear(row.cells)
			continue
		}
		if err = r.copyRow(ctx, row, insert, false); err != nil {
			return nil, err
		}
	}
	if err = rows.Err(); err != nil {
		return nil, refusedRead(r.e, err)
	}
	return large, nil
}

// readApart scans the one row read reads into row and closes its read, so
// neither the driver nor database/sql holds a copy of it once it returns.
func (r *rebuild) readApart(ctx context.Context, read string, row *storeRow) error {
	if err := readEnded(r.ended); err != nil {
		return err
	}
	rows, err := r.from.QueryContext(ctx, read)
	if err != nil {
		return refusedRead(r.e, err)
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		if err = rows.Err(); err == nil {
			err = errors.New("the row is gone")
		}
		return refusedRead(r.e, err)
	}
	if err = rows.Scan(row.ptrs...); err != nil {
		return refusedRead(r.e, err)
	}
	return nil
}

// copyRow writes row, each value scrubbed, through insert; for a row copied
// apart, with the garbage of its read and scrub given back to the system
// first.
func (r *rebuild) copyRow(ctx context.Context, row *storeRow, insert *sql.Stmt, large bool) error {
	var err error
	for i := range row.cells {
		v := row.cells[i].v
		row.cells[i].v, row.values[i] = nil, nil
		if row.values[i], err = r.scrubbed(ctx, v); err != nil {
			return err
		}
	}
	if large {
		debug.FreeOSMemory()
	}
	_, err = insert.ExecContext(ctx, row.values...)
	clear(row.values)
	if err != nil {
		return r.refused(err)
	}
	return r.account(ctx)
}

// columns are table's columns as `SELECT *` names them, read off a statement
// that reads no row.
func (r *rebuild) columns(ctx context.Context, table string) ([]string, error) {
	rows, err := r.from.QueryContext(ctx, "SELECT * FROM "+quoteIdent(table)+" LIMIT 0")
	if err != nil {
		return nil, refusedRead(r.e, err)
	}
	defer func() { _ = rows.Close() }()
	cols, err := rows.Columns()
	if err != nil {
		return nil, refusedRead(r.e, err)
	}
	return cols, nil
}

// storeCell is one value of a row as the driver hands it over: database/sql
// passes a Scanner the driver's value itself, where a scan into an any copies
// a blob first.
type storeCell struct{ v any }

func (c *storeCell) Scan(src any) error {
	c.v = src
	return nil
}

// scrubbedName is a table's name as the copy's scrubbed CREATE text names it.
func (r *rebuild) scrubbedName(ctx context.Context, name string) (string, error) {
	scrubbed, err := scrubStoreValue(ctx, []byte(name), r.s, r.marks, r.buffers)
	return string(scrubbed), err
}

// scrubbed is a value read from the store as the copy holds it: text and blob
// scrubbed at their own length, each kept its own kind; a number or NULL as
// it came. ONE COPY IS WORKED ON and one written out, the value's own let go
// once copied: a row is as large as the store, and every copy of it is held in
// the child's memory at once (docs/concepts/code-sandbox.md).
func (r *rebuild) scrubbed(ctx context.Context, v any) (any, error) {
	switch x := v.(type) {
	case string:
		out, err := scrubStoreValue(ctx, []byte(x), r.s, r.marks, r.buffers)
		return handOver(out), err
	case []byte:
		// The driver's bytes, which the scrub may not write.
		return scrubStoreValue(ctx, slices.Clone(x), r.s, r.marks, r.buffers)
	}
	return v, nil
}

// account refuses the store once its copy and the copy's log hold more than
// their share of its rebuild's room ([rebuild.room]), counted after each
// batch, so the disk holds a batch's pages past it at most. The log is
// checkpointed into the copy past [executorkeep.StoreLogMaxBytes] first.
func (r *rebuild) account(ctx context.Context) error {
	logBytes := fileBytes(r.e.copyPath() + storeLogSuffix)
	if logBytes > executorkeep.StoreLogMaxBytes {
		if err := r.fold(ctx); err != nil {
			return err
		}
		logBytes = fileBytes(r.e.copyPath() + storeLogSuffix)
	}
	if now := fileBytes(r.e.copyPath()) + logBytes; now > r.room {
		return errStoreRefused(r.e.name, "%d bytes with its log, its copy and the copy's log came to %d bytes, "+
			"past the %d its rebuild holds for them", fileBytes(r.e.storePath())+fileBytes(r.e.logPath()), now,
			r.room)
	}
	return nil
}

// fileBytes is the size of the file at p, 0 where none is.
func fileBytes(p string) int64 {
	info, err := os.Stat(p)
	if err != nil {
		return 0
	}
	return info.Size()
}

// quoteIdent is name as a SQL identifier.
func quoteIdent(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

// storeMarkers are one store's markers: each distinct text the scrub takes
// out of it gets its own number, counted from 1 in the order the scrub met
// them, held for the store's rebuild alone and never derived from the text.
// Two texts that were distinct stay distinct, as a unique column needs,
// wherever the marker fits ([storeMarkers.fit]).
type storeMarkers struct {
	of   map[string]int
	next int
}

// fit is the marker for secret, at secret's own length: `[r<N>]` and `*` to
// its length, or `*` alone where `[r<N>]` is longer than secret.
func (m *storeMarkers) fit(secret []byte) []byte {
	n, ok := m.of[string(secret)]
	if !ok {
		m.next++
		n = m.next
		m.of[string(secret)] = n
	}
	out := bytes.Repeat([]byte{'*'}, len(secret))
	if tag := "[r" + strconv.Itoa(n) + "]"; len(tag) <= len(secret) {
		copy(out, tag)
	}
	return out
}

// ownMarker says whether b is markers alone, as [storeMarkers.fit] writes
// them: a shape the redaction finds again in a marker is left as it is.
func ownMarker(b []byte) bool {
	for len(b) > 0 {
		if b[0] == '*' {
			b = b[1:]
			continue
		}
		if len(b) < 4 || b[0] != '[' || b[1] != 'r' {
			return false
		}
		j := 2
		for j < len(b) && b[j] >= '0' && b[j] <= '9' {
			j++
		}
		if j == 2 || j == len(b) || b[j] != ']' {
			return false
		}
		b = b[j+1:]
	}
	return true
}

// scrubStoreValue is one value of a store scrubbed at its own length: every
// engine value taken out, then every shape of a secret redacted, as a text's
// are ([scrubber], redact), each marker from the store's own ([storeMarkers]).
// A value's length is its record's layout, and a blob's (a protobuf's frames)
// its own, so nothing moves. Its redaction writes through a set of buffers
// lent by buffers and given back: a stream's own are sized to its stages'
// bounds, whose allocation took most of a small row's rebuild. v is the
// caller's own copy, which the scrub writes over.
func scrubStoreValue(ctx context.Context, v []byte, s scrubber, marks *storeMarkers,
	buffers *redact.StageBuffers) ([]byte, error) {
	out := v
	if s.values != nil {
		for at := 0; at < len(out); {
			matched := s.values.match(out[at:])
			if matched == 0 {
				at++
				continue
			}
			copy(out[at:], marks.fit(out[at:at+matched]))
			at += matched
		}
	}
	pieces := &storePieces{in: out, out: make([]byte, 0, len(out)), marks: marks}
	set, err := buffers.Take(ctx)
	if err != nil {
		return nil, err
	}
	stream := redact.NewPieceStream(pieces)
	stream.Resume(set)
	defer stream.Park()
	_, err = stream.Write(out)
	if cerr := stream.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errRedaction, err)
	}
	if len(pieces.out) != len(v) {
		return nil, fmt.Errorf("%w: a store's value scrubbed to %d bytes of its %d", errRedaction, len(pieces.out),
			len(v))
	}
	return pieces.out, nil
}

// match is the length of the longest engine value t holds that b begins
// with, 0 for none.
func (t *valueTable) match(b []byte) int {
	for _, value := range t.byFirst[b[0]] {
		if bytes.HasPrefix(b, value) {
			return len(value)
		}
	}
	return 0
}

// storePieces writes a redaction's pieces ([redact.PieceWriter]) of in, each
// marker the store's own for the text it stands for.
type storePieces struct {
	in, out []byte
	marks   *storeMarkers
}

// WritePiece writes text, or for a marker the store's marker for what it
// replaced.
func (p *storePieces) WritePiece(text []byte, from, to int, marker bool) error {
	if !marker {
		p.out = append(p.out, text...)
		return nil
	}
	if from < 0 || to > len(p.in) || from > to {
		return fmt.Errorf("executor: a redaction marked %d..%d of a value of %d bytes", from, to, len(p.in))
	}
	if stretch := p.in[from:to]; ownMarker(stretch) {
		p.out = append(p.out, stretch...)
	} else {
		p.out = append(p.out, p.marks.fit(stretch)...)
	}
	return nil
}

// windowBytes is the length of the stretches of each engine value the check
// of a rebuilt store looks for ([checkRebuilt]): twelve, half again the
// shortest value the scrub takes out ([minScrubBytes]). A value cut across a
// page's end is found by a part of twelve bytes or more, which one under 24
// bytes may not leave: the check is a backstop behind the rebuild, which
// writes no value unscrubbed, never its proof.
const windowBytes = 12

// checkRebuilt checks a rebuilt store's file byte by byte, its free space and
// its pages' slack among them, refusing it where it holds an engine value, a
// stretch of one of [windowBytes], or a shape of a secret that is not one of
// the store's own markers ([ownMarker]).
func checkRebuilt(name, p string, s scrubber) error {
	f, err := os.Open(p) //nolint:gosec // the take's own spool directory
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	found := &rawHits{file: f}
	values := &valueStream{w: io.Discard, values: s.values, edits: found}
	shapes := redact.NewPieceStream(found)
	windows := engineWindows(s)
	var tail []byte
	buf := make([]byte, 1<<20)
	for {
		n, rerr := f.Read(buf)
		chunk := buf[:n]
		if _, err = values.Write(chunk); err == nil {
			_, err = shapes.Write(chunk)
		}
		if err != nil {
			return fmt.Errorf("%w: %w", errRedaction, err)
		}
		joined := append(slices.Clip(tail), chunk...)
		for i := 0; i+windowBytes <= len(joined) && len(windows) > 0; i++ {
			if _, hit := windows[[windowBytes]byte(joined[i:i+windowBytes])]; hit {
				found.window = true
				break
			}
		}
		tail = append(tail[:0], joined[max(0, len(joined)-windowBytes+1):]...)
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return rerr
		}
	}
	if err = values.Close(); err == nil {
		err = shapes.Close()
	}
	if err != nil {
		return fmt.Errorf("%w: %w", errRedaction, err)
	}
	switch {
	case found.values > 0 || found.window:
		return errStoreRefused(name, "its rebuilt file still holds a value the scrub takes out")
	case found.shapes > 0:
		return errStoreRefused(name, "its rebuilt file still holds %d shapes of a secret outside its values",
			found.shapes)
	}
	return nil
}

// engineWindows is every stretch of [windowBytes] of each engine value s
// takes out.
func engineWindows(s scrubber) map[[windowBytes]byte]struct{} {
	windows := map[[windowBytes]byte]struct{}{}
	if s.values == nil {
		return windows
	}
	for _, values := range s.values.byFirst {
		for _, v := range values {
			for i := 0; i+windowBytes <= len(v); i++ {
				windows[[windowBytes]byte(v[i:i+windowBytes])] = struct{}{}
			}
		}
	}
	return windows
}

// rawHits counts what the check of a rebuilt store finds: each engine value
// the value pass takes out ([valueEdits]) and each marker the redaction
// writes for what is not the store's own marker, read back off the file.
type rawHits struct {
	file           *os.File
	values, shapes int
	window         bool
}

func (h *rawHits) took(int64) { h.values++ }

// WritePiece counts a marker standing for anything but the store's own. A
// stretch the store's own marker begins is one a value's scrub wrote, which
// the file reads on into the bytes of the record beside it.
func (h *rawHits) WritePiece(_ []byte, from, to int, marker bool) error {
	if !marker || to <= from {
		return nil
	}
	stretch := make([]byte, to-from)
	if _, err := h.file.ReadAt(stretch, int64(from)); err != nil {
		return err
	}
	if !ownMarkerBegins(stretch) {
		h.shapes++
	}
	return nil
}

// ownMarkerBegins says whether b begins with a marker [storeMarkers.fit]
// writes: a `*` or a whole `[r<N>]`.
func ownMarkerBegins(b []byte) bool {
	if len(b) > 0 && b[0] == '*' {
		return true
	}
	end := bytes.IndexByte(b, ']')
	return end > 0 && ownMarker(b[:end+1])
}
