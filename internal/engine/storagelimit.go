package engine

import (
	"context"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/artifactupload"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/collect"
)

// THE COMPANY'S STORAGE LIMIT (coord.OperatorLimits.MaxStorageBytes), held by
// every node's object store as bytes move ([objstore.Room]) against the
// fleet's last count of the rows that name the company's files, which one data
// node takes on a duty ([storageCountDuty]), the bytes this node stored since
// that count read the rows or is storing now, and the upload reservation
// ledger's holds. A company may pass its limit by what other nodes store or
// reserve unseen, never by more (ADR-0199).

// storageCountDuty is the fleet singleton that counts the company's files.
const storageCountDuty = "storage-count"

// storageCountPoll is how often the count is taken.
//
// A MINUTE, the collector's poll: each node already counts what it stored
// since the last count, so the poll bounds only what OTHER nodes store unseen,
// against one statement over the reference tables' key columns a minute.
const storageCountPoll = time.Minute

// storageCountTTL is how long the duty outlives a holder that stopped
// renewing it: three polls, the ratio every other singleton keeps.
const storageCountTTL = 3 * storageCountPoll

// storageRecords is what the limit is read from: the limits, the count and
// the upload reservation ledger.
type storageRecords interface {
	coord.OperatorLimitsRecords
	coord.StorageCounts
	UploadLedger(ctx context.Context) ([]byte, uint64, error)
}

// storageRoom is this node's [objstore.Room]: what it knows the company uses,
// under mu, so a check and the bytes it lets through are one step.
type storageRoom struct {
	records storageRecords
	// now is this node's clock, which whoever tells it a ledger dates the
	// asking on too.
	now func() time.Time
	// clock is the fleet's time the ledger's holds lapse on, the engine's
	// FleetTime() (artifactupload.Reserved).
	clock fleettime.Clock

	mu sync.Mutex

	// limited is whether the last read of the limits found one. With none,
	// nothing is kept: a put is counted only while a limit can need it.
	limited bool

	// count is the newest count read, and took each put this node stored
	// (or bytes it named out of a reservation) since that count read the
	// rows, oldest first, summing to tookBytes.
	count     coord.StorageCount
	took      []tookBytes
	tookBytes int64

	// taking is what open holds have taken and not yet ended.
	taking int64

	// reserved is the upload ledger's live holds at reservedRev, told at
	// reservedAt, counted while reservedHeld reports the last of them still
	// holds.
	reservedAt   time.Time
	reservedRev  uint64
	reserved     int64
	reservedHeld func() bool
}

// tookBytes is one put: when it ended and how many bytes it stored.
type tookBytes struct {
	at time.Time
	n  int64
}

// Hold reads the limit, the last count and the reservation ledger, and opens
// a hold against them; nil where no limit is set. Any of them unread is
// unknown, which refuses the bytes.
func (r *storageRoom) Hold(ctx context.Context) (objstore.Hold, error) {
	limits, found, err := r.records.OperatorLimits(ctx)
	if err != nil {
		return nil, err
	}
	if !found || limits.MaxStorageBytes == nil {
		r.mu.Lock()
		r.limited, r.took, r.tookBytes = false, nil, 0
		r.mu.Unlock()
		return nil, nil
	}
	count, _, err := r.records.StorageCount(ctx)
	if err != nil {
		return nil, err
	}
	asked := r.now()
	raw, rev, err := r.records.UploadLedger(ctx)
	if err != nil {
		return nil, err
	}
	reserved, held, err := artifactupload.Reserved(raw, r.clock)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.limited = true
	r.counted(count)
	r.reserve(asked, rev, reserved, held)
	return &storageHold{room: r, limit: *limits.MaxStorageBytes, backups: limits.StorageCountsBackups}, nil
}

// Reserved keeps the newest ledger this node read or wrote.
func (r *storageRoom) Reserved(asked time.Time, revision uint64, bytes int64, held func() bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reserve(asked, revision, bytes, held)
}

// Named counts bytes a record named out of a reservation, as a put's.
func (r *storageRoom) Named(n int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.add(n)
}

// counted takes c where it read the rows later than the count held, letting
// go of every put it read. Under mu.
func (r *storageRoom) counted(c coord.StorageCount) {
	if !c.CountedAt.After(r.count.CountedAt) {
		return
	}
	r.count = c
	kept := r.took[:0]
	var n int64
	for _, t := range r.took {
		if t.at.After(c.CountedAt) {
			kept = append(kept, t)
			n += t.n
		}
	}
	r.took, r.tookBytes = kept, n
}

// reserve takes a ledger that was asked for at asked, and read or written at
// revision, unless a newer one is held. Under mu.
//
// A REVISION ORDERS ONLY WHAT WAS ON ITS WAY AT ONCE, where either answer may
// come last. What was asked for after the held one was told is newer whatever
// its revision: a broker put back from an older copy of its store counts on
// from there.
func (r *storageRoom) reserve(asked time.Time, revision uint64, bytes int64, held func() bool) {
	if !asked.After(r.reservedAt) && revision < r.reservedRev {
		return
	}
	r.reservedAt, r.reservedRev, r.reserved, r.reservedHeld = r.now(), revision, bytes, held
}

// add counts n stored bytes until a count names them, where a limit holds.
// Under mu.
func (r *storageRoom) add(n int64) {
	if !r.limited || n <= 0 {
		return
	}
	r.took = append(r.took, tookBytes{at: r.now(), n: n})
	r.tookBytes += n
}

// used is everything this node knows the company holds or is storing. Under
// mu.
func (r *storageRoom) used(backups bool) int64 {
	n := r.count.Bytes + r.tookBytes + r.taking
	if backups {
		n += r.count.BackupBytes
	}
	if r.reservedHeld != nil && r.reservedHeld() {
		n += r.reserved
	}
	return n
}

// storageHold is one writer's [objstore.Hold] against its room.
type storageHold struct {
	room    *storageRoom
	limit   int64
	backups bool

	// n is what the hold has taken, under room.mu.
	n int64
}

// Take holds n more bytes where they fit under the limit beside everything
// else this node knows is used, the company at the limit refused even for
// none.
func (h *storageHold) Take(n int64) bool {
	r := h.room
	r.mu.Lock()
	defer r.mu.Unlock()
	left := h.limit - r.used(h.backups)
	if left <= 0 || n > left {
		return false
	}
	r.taking += n
	h.n += n
	return true
}

// Stored counts what the hold took as stored.
func (h *storageHold) Stored() {
	r := h.room
	r.mu.Lock()
	defer r.mu.Unlock()
	r.taking -= h.n
	r.add(h.n)
	h.n = 0
}

// Release gives back what the hold took.
func (h *storageHold) Release() {
	r := h.room
	r.mu.Lock()
	defer r.mu.Unlock()
	r.taking -= h.n
	h.n = 0
}

// startStorageCount starts the count's duty over refs, beside the collector:
// held by the caller's lock, stopped with it ([Engine.stopObjectCollector]).
func (e *Engine) startStorageCount(ctx context.Context, refs collect.References) *loop {
	claim := e.workerDuty(storageCountDuty, storageCountTTL)
	return startLoop(ctx, sleep, func(ctx context.Context) time.Duration {
		if claim != nil {
			held, err := claim(ctx)
			if err != nil || !held {
				return storageCountPoll
			}
		}
		e.countStorage(ctx, refs)
		return storageCountPoll
	})
}

// countStorage counts the company's files and backups and records the count.
// A count that fails records nothing, so the last one stands: a limit held to
// an older count beats one held to none.
func (e *Engine) countStorage(ctx context.Context, refs collect.References) {
	at := time.Now()
	stored, complete, err := refs.Stored(ctx, objstore.Required)
	var others objstore.Amount
	if err == nil {
		var whole bool
		others, whole, err = refs.Stored(ctx, objstore.Retired, objstore.Derived)
		complete = complete && whole
	}
	if err != nil {
		if ctx.Err() == nil {
			log.WarnContext(ctx, "storage_count_failed", "error", err,
				"detail", "the storage limit is held to the last count until the next one")
		}
		return
	}
	if !complete {
		log.InfoContext(ctx, "storage_count_partial",
			"detail", "this node holds records it could not apply yet, so the count is a floor")
	}
	count := coord.StorageCount{Node: e.id, Files: stored.Objects, Bytes: stored.Bytes,
		OtherFiles: others.Objects, OtherBytes: others.Bytes, CountedAt: at}
	points, err := e.backends.Fleet.BackupPoints(ctx)
	if err != nil {
		if ctx.Err() == nil {
			log.WarnContext(ctx, "storage_count_failed", "error", err,
				"detail", "the backups could not be read; the last count stands")
		}
		return
	}
	for _, p := range points {
		count.BackupBytes += p.Bytes
	}
	if err := e.backends.Fleet.RecordStorageCount(ctx, count); err != nil && ctx.Err() == nil {
		log.WarnContext(ctx, "storage_count_unrecorded", "error", err)
	}
}
