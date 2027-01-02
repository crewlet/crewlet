package engine

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE RUNS WAITING FOR AN OPERATOR, ACROSS THE FLEET: what the executor_resume_blocked alarm
// reads ([statelog.KindExecutorResumeBlocked]), and the runs whose ending can't be finished
// the same way (endingsstuck.go).
//
// Each node says its own in its status record ([coord.NodeStatusRecord.ResumesBlocked], from
// [sandbox.Coordinator.ResumesBlocked]) and every data node raises it from the live records,
// this node's own runs read from its memory: a satellite judges only what it measures of
// itself, so from each node's memory alone the alarm is never raised for a seat it held. A
// live node whose record is not counted keeps its last word at the same epoch
// ([coord.LiveNodeStatusesKept]), and a failed listing stands on the last that answered. The
// package doc's "Whose alarm a status record carries" says why.

// blockedSaid is what [Engine.executorReading] last read of each live node's
// status record, a live node whose record is not counted keeping the one it
// last had.
type blockedSaid struct {
	mu      sync.Mutex
	records map[string]coord.NodeStatusRecord
}

// executorReading fills the alarm reading's runs of seats whose finished job's
// resume waits for an operator, across the fleet: how many, and the one waiting
// longest, by its seat, the node holding it, its condition and how long since
// its first such failure in a row, as of now. Fleet-wide, so every data node
// raises the same alarm whichever node holds the seat. A fleet with no such run
// leaves the fields zero, which the table reads as nothing wrong.
func (e *Engine) executorReading(ctx context.Context, now time.Time, out *statelog.Reading) {
	records := e.executorRecords(ctx, out)
	endingsReading(e.endingsByNode(records), now, out)
	said := make(map[string]*coord.ResumesBlocked, len(records)+1)
	for node, r := range records {
		said[node] = r.ResumesBlocked
	}
	said[e.selfNode()] = e.resumesBlocked()
	var oldest *coord.ResumesBlocked
	holder := ""
	for _, node := range slices.Sorted(maps.Keys(said)) {
		b := said[node]
		if b == nil || b.Runs <= 0 {
			continue
		}
		out.ExecutorResumesBlocked += b.Runs
		if oldest == nil || b.Since.Before(oldest.Since) {
			oldest, holder = b, node
		}
	}
	if oldest == nil {
		return
	}
	out.ExecutorResumeBlockedSeat = oldest.Seat
	out.ExecutorResumeBlockedNode = holder
	out.ExecutorResumeBlockedKind = oldest.Kind
	out.ExecutorResumeBlockedFor = max(now.Sub(oldest.Since), 0)
}

// executorRecords is each live node's status record as the executors' alarms read it,
// by node id, off one listing of the presence leases and one of the
// status records, joined by epoch ([coord.LiveNodeStatusesKept]): a live node
// whose record is not counted keeps its last word at the same epoch, and the
// last listings that answered stand for a pair that failed.
func (e *Engine) executorRecords(ctx context.Context, out *statelog.Reading) map[string]coord.NodeStatusRecord {
	in := &e.blockedSaid
	leases, records, err := e.statusListings(ctx, coord.NodeStatusRead{Endings: true})
	in.mu.Lock()
	defer in.mu.Unlock()
	if err != nil {
		log.WarnContext(ctx, "executor_alarm_records_unread", "error", err.Error(),
			"detail", "the runs of seats waiting for an operator or for their ending are judged on the "+
				"status records this node last read")
		out.Misses(statelog.SourceStatuses, in.records != nil)
	} else {
		in.records = coord.LiveNodeStatusesKept(records, leases, in.records)
	}
	return maps.Clone(in.records)
}

// statusListings is one listing of the presence leases and one of the status
// records, each with the parts read names; neither where this engine has no
// store to list them from.
func (e *Engine) statusListings(ctx context.Context, read coord.NodeStatusRead) ([]coord.Lease,
	[]coord.NodeStatusRecord, error) {
	if e.backends == nil || e.backends.Coord == nil || e.backends.Fleet == nil {
		return nil, nil, nil
	}
	leases, err := e.backends.Coord.ListLive(ctx, coord.ClassNode)
	if err != nil {
		return nil, nil, err
	}
	records, err := e.backends.Fleet.NodeStatusRecords(ctx, read)
	if err != nil {
		return nil, nil, err
	}
	return leases, records, nil
}

// liveStatuses is the live nodes' presence leases and the status records
// counted against them, by node ([coord.LiveNodeStatuses]), each with the parts
// read names. A LIVE NODE WHOSE RECORD IS NOT COUNTED IS IN THE LEASES ALONE: a
// node not saying, never one with nothing to report. Both are empty where this
// engine has no store to list them from.
func (e *Engine) liveStatuses(ctx context.Context, read coord.NodeStatusRead) ([]coord.Lease,
	map[string]coord.NodeStatusRecord, error) {
	leases, records, err := e.statusListings(ctx, read)
	if err != nil {
		return nil, nil, err
	}
	return leases, coord.LiveNodeStatuses(records, leases), nil
}

// resumesBlocked is what this node says of the runs of seats it holds whose
// finished job's resume waits for an operator
// ([sandbox.Coordinator.ResumesBlocked]): read from the PUBLISHED runtime each
// time, never captured, since a runtime may arrive by an apply; nil where no
// coordinator runs here or none of its runs waits.
func (e *Engine) resumesBlocked() *coord.ResumesBlocked {
	rt := e.sandbox.Load()
	if rt == nil || rt.coordinator == nil {
		return nil
	}
	blocked := rt.coordinator.ResumesBlocked()
	if blocked.Runs == 0 {
		return nil
	}
	return &coord.ResumesBlocked{Runs: blocked.Runs, Seat: blocked.Seat, Kind: blocked.Kind,
		Since: blocked.Since}
}
