package engine

import (
	"context"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/objstore/collect"
)

// THE COMPANY'S STORAGE LIMIT (coord.OperatorLimits.MaxStorageBytes), held by
// every node's object store before a put ([objstore.Room]) against the fleet's
// last count of the rows that name the company's files, which one data node
// takes on a duty ([storageCountDuty]), and the bytes this node put since that
// count read the rows. A company may pass its limit by what the other nodes
// store within one count, never by more.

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

// storageRecords is what the limit is read from: the limits and the count.
type storageRecords interface {
	coord.OperatorLimitsRecords
	coord.StorageCounts
}

// storageRoom is this node's [objstore.Room].
type storageRoom struct {
	records storageRecords
	now     func() time.Time

	// mu guards took: each put this node made, newest last, until a count
	// that read the rows after it.
	mu   sync.Mutex
	took []tookBytes
}

// tookBytes is one put: when it ended and how many bytes it stored.
type tookBytes struct {
	at time.Time
	n  int64
}

// Left is the limit less the last count, the backups where the limits count
// them, and what this node stored since; false where no limit is set. Either
// record unread is unknown, which refuses the put.
func (r *storageRoom) Left(ctx context.Context) (int64, bool, error) {
	limits, found, err := r.records.OperatorLimits(ctx)
	if err != nil {
		return 0, false, err
	}
	if !found || limits.MaxStorageBytes == nil {
		return 0, false, nil
	}
	count, _, err := r.records.StorageCount(ctx)
	if err != nil {
		return 0, false, err
	}
	used := count.Bytes + r.since(count.CountedAt)
	if limits.StorageCountsBackups {
		used += count.BackupBytes
	}
	return *limits.MaxStorageBytes - used, true, nil
}

// Took records a put this node made.
func (r *storageRoom) Took(n int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.took = append(r.took, tookBytes{at: r.now(), n: n})
}

// since is what this node stored after counted, letting go of every put the
// count already read.
func (r *storageRoom) since(counted time.Time) int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	kept := r.took[:0]
	var n int64
	for _, t := range r.took {
		if t.at.After(counted) {
			kept = append(kept, t)
			n += t.n
		}
	}
	r.took = kept
	return n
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
	bytes, complete, err := refs.StoredBytes(ctx)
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
	count := coord.StorageCount{Node: e.id, Bytes: bytes, CountedAt: at}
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
