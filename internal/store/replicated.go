package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
)

// A node's REPLICATED ESTATE, everything a state log's applier derives, is a
// file beside the node's; this file holds the slot it is kept open in and the
// two handles the runtime hands out. [OpenNode] opens only the node's own file;
// the replicated one is opened on the handle it returns ([DB.OpenReplicated]):
//
//   - A node without `data` holds none: it is told [ErrNoEstate] rather than
//     handed an empty database that reads as a company with nothing in it.
//   - An adoption replaces the file while the node runs ([DB.CloseReplicated],
//     rename, [DB.OpenReplicated]), so the two files cannot share a lifetime.
//   - Its pool is sized by the writers the engine pins there, which only the
//     engine knows: internal/statelog imports this package, so it is passed in.

// replicatedReadFloor is the fewest ordinary readers the replicated estate's
// pool holds beside the identity reserve and the writers its apply loops pin.
//
// TWO, so a long scan — a search reading its candidates, a snapshot being
// taken — never holds the only connection a seat's point read could use. It
// matters only to a node configured with `store.max_open_conns: 1`, whose
// own file keeps the one reader it asked for; the replicated file is read by
// every seat's tools, and one reader there serves them one read at a time
// behind whatever scan is running.
const replicatedReadFloor = 2

// replicatedSlot is the replicated estate a node handle holds open, or none.
type replicatedSlot struct {
	// mu serialises every change to the slot — an open or a close — so two
	// changes cannot each act on a slot the other is changing, and orders
	// both against [DB.Close] (see [DB.stillOpen]).
	mu sync.Mutex

	// open is the replicated estate's handle, or nil while none is open.
	// SWAPPED UNDER mu AND READ WITHOUT IT: [DB.ReplicatedDB] is on every
	// read a domain makes, and the file is opened and closed a handful of
	// times in a node's life.
	open atomic.Pointer[DB]

	// opens counts the openings ([ReplicatedHandle.Opening]). Raised under mu,
	// before the handle is published. A reanchor, in the same file, doesn't raise
	// it: the rows keep all that a place taken before it names.
	opens atomic.Uint64
}

// ErrNotANode is the replicated estate asked of a handle that is not a node's
// own.
//
// The estate is held by the NODE: its handle is what every open, close and
// lookup goes through, so a caller holding the replicated estate's own handle
// — or a copy opened with [OpenEstate] — cannot reach a second replicated
// file through it.
var ErrNotANode = errors.New("store: the replicated estate is held by a node's own handle, and this is not one")

// node refuses a handle that is not a node's own, naming the gesture.
//
// IT DOES NOT JUDGE WHETHER THE NODE IS STILL OPEN, beyond a handle that was
// never opened: that is [DB.stillOpen]'s, asked under the slot's lock by every
// gesture that changes the slot.
func (d *DB) node(gesture string) error {
	switch {
	case d == nil || d.sql == nil:
		return fmt.Errorf("%w: %s: %w", ErrNotANode, gesture, ErrNoEstate)
	case d.slot == nil:
		return fmt.Errorf("%w: %s on the %s handle at %s", ErrNotANode, gesture, d.estate, d.path)
	}
	return nil
}

// stillOpen refuses a gesture on a node that has been closed. A gesture that
// changes the slot asks it holding d.slot.mu.
//
// UNDER THE LOCK, AND ONLY THERE, because that is what orders it against
// [DB.Close]: Close marks the node closed BEFORE it takes the same lock to
// empty the slot, so a gesture that finds the node open here holds the lock
// until its change is in the slot — which Close then takes down — and one
// that comes after finds it closed. Judged before the lock, an open that
// passed the check, waited for the lock while Close emptied the slot, and
// then took it, would open a file into a node nothing will close again: its
// pool, its descriptors and this process's claim on it would outlive the node
// for the life of the process, and another process would be refused the file.
func (d *DB) stillOpen(gesture string) error {
	if d.closed.Load() {
		return fmt.Errorf("store: %s: the node is closed: %w", gesture, ErrNoEstate)
	}
	return nil
}

// ReplicatedFile is where THIS node keeps its replicated estate:
// [ReplicatedPath] for its own file and its store.replicated_path, or the
// file itself asked of the replicated estate's own handle. The estate need
// not be open — an operator reading the path of one an adoption left closed
// needs exactly that answer — and a nil handle answers "".
//
// ASKED OF THE NODE, never derived from a directory alone: the file is
// wherever the node's configuration says, so an answer computed without that
// configuration is right only while the configured name happens to be the
// default — which is the bug `crewlet migrate` had while it derived the path
// itself.
func (d *DB) ReplicatedFile() string {
	switch {
	case d == nil:
		return ""
	case d.estate == EstateReplicated:
		return d.path
	}
	return ReplicatedPath(d.path, d.opened.ReplicatedPath)
}

// OpenReplicated opens the replicated estate's file, creating or migrating it to this
// binary's schema, under this process's exclusive lock, and holds it on this node until
// [DB.CloseReplicated] or [DB.Close]. logs is how many logs' apply loops run on it, each of
// which PINS one writer for the life of the loop ([DB.Writer]), so the pool is sized for
// exactly that many beside its readers. IDEMPOTENT for the estate already open with the same
// logs, which answers the handle it is open as; a different count is refused, because the
// pool was sized for the other one.
//
// before runs on the file it opens, and only then, ahead of anybody else who asks for it; its
// error closes the file again. UNDER THE SLOT'S LOCK: it has the handle it is given, never the
// node's, and takes no lock held while opening or closing it. ONE AT MOST: it may tell others
// where the file stands, and after a later one's failure nobody could read it there.
func (d *DB) OpenReplicated(ctx context.Context, logs int,
	before ...func(context.Context, *DB) error) (*DB, error) {

	if err := d.node("open the replicated estate"); err != nil {
		return nil, err
	}
	if logs < 1 {
		return nil, fmt.Errorf("store: open the replicated estate for %d logs: it "+
			"carries at least one, and each pins a writer on the file", logs)
	}
	if len(before) > 1 {
		return nil, fmt.Errorf("store: open the replicated estate with %d steps before it is read: it takes one, "+
			"so that nothing fails after it", len(before))
	}
	path := d.ReplicatedFile()
	// REFUSED BEFORE THE LOCK, for the reason [OpenNode] refused it before
	// anything: two exclusive claims on one path do not collide inside this
	// process, so one file for both would carry two migration sequences and
	// every applier would write beside the audit log.
	if path == d.path && path != "" && !strings.HasPrefix(path, ":memory:") {
		return nil, fmt.Errorf("%w: %s", ErrOneFile, path)
	}

	d.slot.mu.Lock()
	defer d.slot.mu.Unlock()
	if err := d.stillOpen("open the replicated estate"); err != nil {
		return nil, err
	}
	if held := d.slot.open.Load(); held != nil {
		// Read without the pin lock: declared is written once, before
		// the handle was published into the slot.
		if held.pins.declared != logs {
			return nil, fmt.Errorf("store: the replicated estate is open on this "+
				"node for %d logs, not %d — close it before opening it for another "+
				"count, because its pool was sized for the first", held.pins.declared, logs)
		}
		return held, nil
	}
	db, err := openEstate(ctx, EstateReplicated, path, d.replicatedOptions(logs))
	if err != nil {
		return nil, fmt.Errorf("store: open the replicated estate: %w", err)
	}
	for _, prepare := range before {
		if err := prepare(ctx, db); err != nil {
			return nil, errors.Join(fmt.Errorf("store: prepare the replicated estate before it is read: %w", err),
				db.close())
		}
	}
	db.owner = d
	d.slot.opens.Add(1)
	d.slot.open.Store(db)
	return db, nil
}

// replicatedOptions is the Options the replicated estate's handle is opened
// with: the node's own, with the node's readers — never fewer than
// [replicatedReadFloor] — PLUS the [identityReserve] every handle holds and one
// connection per log ([Options.poolSize]).
//
// THE PINS ARE ADDED, NEVER TAKEN OUT OF THE READERS, configured or not: a
// pool bounded at the configured figure with a writer pinned in it per log
// leaves a read burst queueing behind them — and a figure at or below the pin
// count leaves the last apply loop waiting for a connection none of the
// others will ever give back.
func (d *DB) replicatedOptions(logs int) Options {
	return d.opened.replicated(logs)
}

// replicated is o as the replicated estate's handle opens it for logs logs:
// [DB.replicatedOptions]'s pool, which [Options.NodeConnections] counts too.
func (o Options) replicated(logs int) Options {
	o.Scratch = false
	o.MaxOpenConns = max(replicatedReadFloor, o.readers())
	o.pins = logs
	return o
}

// ReplicatedDB answers the OPEN replicated estate, or [ErrNoEstate].
//
// Named for what it answers, beside [DB.Replicated], which answers the
// long-lived handle: gates match on names, and one name for both could not tell
// a holder that keeps the open file from one that resolves it per call.
//
// NOT OPEN IS A STATE, NOT A BUG, as [ErrNoEstate] says: a node without `data`,
// an adoption between its rename and its reopen, and a node after [DB.Close]
// all answer it, and a goroutine in flight across any of them reaches it
// legitimately. Nothing long-lived keeps the handle this returns; see
// [ReplicatedHandle].
func (d *DB) ReplicatedDB() (*DB, error) {
	// WITHOUT THE LOCK, which is safe here as it is not for a change: a
	// lookup that races a Close answers either the handle — which the
	// Close then takes down, and which then answers ErrNoEstate itself —
	// or the empty slot a closed node keeps.
	if err := d.node("look up the replicated estate"); err != nil {
		return nil, err
	}
	if held := d.slot.open.Load(); held != nil {
		return held, nil
	}
	return nil, fmt.Errorf("%w: the replicated estate is not open on this node", ErrNoEstate)
}

// CloseReplicated closes the replicated estate's handle and stops holding it,
// leaving its file where it is.
//
// ALREADY CLOSED IS NOT AN ERROR: an adoption that failed between its close
// and its rename unwinds by reopening, and an unwind that had to know how far
// it got would need a record of that which nothing keeps.
//
// THE HANDLE LEAVES THE SLOT BEFORE IT CLOSES, so a lookup that races the
// close answers [ErrNoEstate] rather than a handle on its way down.
//
// IT RETURNS ONCE NOTHING READS THE FILE ([DB.Close]), which is what lets an
// adoption fold the file's log and replace it. It waits for a close under way.
func (d *DB) CloseReplicated() error {
	if err := d.node("close the replicated estate"); err != nil {
		return err
	}
	d.slot.mu.Lock()
	defer d.slot.mu.Unlock()
	if err := d.stillOpen("close the replicated estate"); err != nil {
		return err
	}
	return d.slot.close()
}

// close empties the slot and closes what it held. The caller holds mu until it
// returns, so whoever else closes or opens the estate meanwhile waits for the
// file's last reader too.
func (s *replicatedSlot) close() error {
	held := s.open.Swap(nil)
	if held == nil {
		return nil
	}
	if err := held.close(); err != nil {
		return fmt.Errorf("store: close the replicated estate: %w", err)
	}
	return nil
}

// ReplicatedHandle is the replicated estate AS A LONG-LIVED HOLDER KEEPS IT:
// the node, resolved to the open file on every call and never captured.
//
// The file is replaced while the node runs (an adoption closes it, renames a
// peer's artefact over it and reopens it), so a *DB captured at boot would keep
// answering from a file no longer at that name. While no file is open every
// call answers [ErrNoEstate].
//
// It is its own type so the code that reads and writes the estate (the state
// log's framework, the appliers and readers) never holds the node's handle for
// the purpose: that one has Read and Tx too, over a file with none of the
// estate's tables.
type ReplicatedHandle struct{ node *DB }

// Replicated is the handle a holder keeps on this node's replicated estate.
// It need not be open yet, and it may be closed and reopened under the
// handle: every call resolves it afresh.
func (d *DB) Replicated() ReplicatedHandle { return ReplicatedHandle{node: d} }

// IsZero reports a handle on no node: the zero value, which is what a holder
// that was given no estate keeps, and which answers [ErrNoEstate] to
// everything.
func (h ReplicatedHandle) IsZero() bool { return h.node == nil }

// DB is the replicated estate's handle as it is open now, or [ErrNoEstate].
// For the caller that needs the file itself — its path, a backup of it — for
// the length of one operation, and holds it no longer.
func (h ReplicatedHandle) DB() (*DB, error) {
	if h.node == nil {
		return nil, fmt.Errorf("%w: a replicated-estate handle with no node", ErrNoEstate)
	}
	return h.node.ReplicatedDB()
}

// Opening is how often this node has opened the estate: equal before and inside a
// read, both are of one file, since a file closes only once nothing reads it.
func (h ReplicatedHandle) Opening() uint64 {
	if h.node == nil || h.node.slot == nil {
		return 0
	}
	return h.node.slot.opens.Load()
}

// Read is [DB.Read] on the replicated estate as it is open now.
func (h ReplicatedHandle) Read(ctx context.Context, fn func(*sql.Tx) error) error {
	db, err := h.DB()
	if err != nil {
		return err
	}
	return db.Read(ctx, fn)
}

// Tx is [DB.Tx] on the replicated estate as it is open now.
func (h ReplicatedHandle) Tx(ctx context.Context, fn func(*sql.Tx) error) error {
	db, err := h.DB()
	if err != nil {
		return err
	}
	return db.Tx(ctx, fn)
}

// Writer is [DB.Writer] on the replicated estate as it is open now. The
// writer it answers is bound to THAT file, which is why the loop holding it
// is ended before an adoption replaces the file and started again after.
func (h ReplicatedHandle) Writer(ctx context.Context) (*Writer, error) {
	db, err := h.DB()
	if err != nil {
		return nil, err
	}
	return db.Writer(ctx)
}

// Caps answers the open file's capabilities ([DB.Caps]), and the zero value
// while none is open: the caller is sizing a statement, not reading state, and
// [RowsPerInsert] reads a zero limit as one row per statement.
func (h ReplicatedHandle) Caps() Capabilities {
	db, err := h.DB()
	if err != nil {
		return Capabilities{}
	}
	return db.Caps()
}

// Reader is the same estate for a holder that only reads it.
func (h ReplicatedHandle) Reader() ReplicatedReader { return ReplicatedReader{h: h} }

// ReplicatedReader is the replicated estate for a holder that only READS it —
// a domain's reader, its writer's decide, its gates and fence, the search
// indexer over the documents it indexes.
// It has no Tx and no Writer, and the one transaction it can open, Read's,
// runs with the engine refusing every write ([DB.Read]) — so a reader cannot
// become a writer, by accident or through a statement inside its read: the
// rule that only an applier writes the replicated estate is then a property
// of the type such a holder is handed, before any gate reads the code, and
// the gate that does read it (internal/storegate's
// TestOnlyTheApplierWritesTheReplicatedEstate) has only to find who holds the
// other type.
type ReplicatedReader struct{ h ReplicatedHandle }

// IsZero reports a reader on no node — see [ReplicatedHandle.IsZero].
func (r ReplicatedReader) IsZero() bool { return r.h.IsZero() }

// Opening is [ReplicatedHandle.Opening].
func (r ReplicatedReader) Opening() uint64 { return r.h.Opening() }

// Read is [DB.Read] on the replicated estate as it is open now.
func (r ReplicatedReader) Read(ctx context.Context, fn func(*sql.Tx) error) error {
	return r.h.Read(ctx, fn)
}

// Caps is [ReplicatedHandle.Caps]: the open file's capabilities, or the zero
// value while none is open. A reader sizes its own statements by it, which is
// why a read handle carries it.
func (r ReplicatedReader) Caps() Capabilities { return r.h.Caps() }

// ForeignMigrations is [DB.ForeignMigrations] on the replicated estate as it is
// open now: the versions a newer build migrated this copy to before the node
// was rolled back, whose tables this binary cannot read. It reads the ledger
// and writes nothing, so a holder that only reads may ask it — the object
// store's collector, before it calls an object nobody's.
func (r ReplicatedReader) ForeignMigrations(ctx context.Context) ([]string, error) {
	db, err := r.h.DB()
	if err != nil {
		return nil, err
	}
	return db.ForeignMigrations(ctx)
}
