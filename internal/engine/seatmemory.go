package engine

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/statelog"
)

// SeatMemoryDeleteToolDeps is delete_seat_memory's half on this node: the
// engine as its remover, or the zero value, which omits the tool, on a node
// with no estate router to write the executor log through. Who deletes and the
// chart are set per call.
func SeatMemoryDeleteToolDeps(e *Engine) builtin.SeatMemoryDeleteDeps {
	if e == nil || e.router == nil || e.backends == nil || e.backends.Queue == nil {
		return builtin.SeatMemoryDeleteDeps{}
	}
	return builtin.SeatMemoryDeleteDeps{Remover: e}
}

var _ builtin.SeatMemoryRemover = (*Engine)(nil)

// RemoveSeatMemory deletes, as by, the harness file or entry t names: the
// executor log's record the engine writes for the person, who rides as its
// actor and is kept on the row (ADR-0073's amendment). The ops stay the
// engine's (estate's `executor.remove_harness_file` and
// `executor.remove_harness_entry`). Announced once it lands.
func (e *Engine) RemoveSeatMemory(ctx context.Context, by iam.Actor,
	t builtin.SeatMemoryTarget) (builtin.SeatMemoryRemoved, error) {

	if e.router == nil {
		return builtin.SeatMemoryRemoved{}, errors.New("this node has no estate router to write the executor log through")
	}
	return seatMemoryDelete{
		writes: e.router.ExecutorWrites(), reads: e.router.ExecutorReads(), now: e.now,
		readers: func(ctx context.Context, place bool) string {
			if place {
				return e.executorRecordReaders(ctx, executordomain.HarnessPlaceRecordVersion,
					"a delete of where a seat's harness kept its memory is")
			}
			return e.executorRecordReaders(ctx, executordomain.HarnessRecordVersion,
				"a seat's harness files are")
		},
		announce: e.announceSeatMemoryDeleted,
	}.remove(ctx, by, t)
}

// seatMemoryWrites is the executor log's three deletes: the estate router's.
type seatMemoryWrites interface {
	RemoveHarnessPlace(ctx context.Context, c executordomain.Call,
		handle, harness, dir string) (executordomain.HarnessResult, error)
	RemoveHarnessFile(ctx context.Context, c executordomain.Call,
		handle, harness, path string) (executordomain.HarnessResult, error)
	RemoveHarnessEntry(ctx context.Context, c executordomain.Call,
		handle, harness, path, key string) (executordomain.HarnessResult, error)
}

// seatMemoryReads is the read a refused delete names what it missed by.
type seatMemoryReads interface {
	HarnessSet(ctx context.Context, handle, harness string,
		fresh statelog.Freshness) (executordomain.HarnessRead, error)
}

// seatMemoryDelete is one delete over the log, apart from the engine so a
// suite holds what it records and announces.
type seatMemoryDelete struct {
	writes seatMemoryWrites
	reads  seatMemoryReads
	now    func() time.Time

	// readers is why a seat's harness record (a place's delete, where place)
	// may not be written yet, "" once every node the log counts reads it
	// ([Engine.executorRecordReaders]).
	readers func(ctx context.Context, place bool) string

	// announce publishes a delete that landed.
	announce func(ctx context.Context, ev types.SeatMemoryDeleted)
}

// remove is [Engine.RemoveSeatMemory]: gated on the log's readers, published
// under the request's own operation ([executordomain.HarnessRemoveOpID]), so
// the request sent again is the same record, or under a fresh one where it
// named none.
func (d seatMemoryDelete) remove(ctx context.Context, by iam.Actor,
	t builtin.SeatMemoryTarget) (builtin.SeatMemoryRemoved, error) {

	if why := d.readers(ctx, t.Place); why != "" {
		return builtin.SeatMemoryRemoved{}, &builtin.SeatMemoryNotYet{Why: why}
	}
	ask, asked := t.Ask, t.AskedAt
	if ask == "" {
		ask, asked = uuid.NewString(), d.now()
	}
	call := executordomain.Call{By: by,
		OpID: executordomain.HarnessRemoveOpID(asked, ask, by, t.Handle, t.Harness, t.Path, t.Entry)}
	var res executordomain.HarnessResult
	var err error
	switch {
	case t.Place:
		call.OpID = executordomain.HarnessUnplaceOpID(asked, ask, by, t.Handle, t.Harness, t.Path)
		res, err = d.writes.RemoveHarnessPlace(ctx, call, t.Handle, t.Harness, t.Path)
	case t.Entry == "":
		res, err = d.writes.RemoveHarnessFile(ctx, call, t.Handle, t.Harness, t.Path)
	default:
		res, err = d.writes.RemoveHarnessEntry(ctx, call, t.Handle, t.Harness, t.Path, t.Entry)
	}
	out := builtin.SeatMemoryRemoved{Outcome: res.Outcome, Position: res.Position, Recorded: res.Recorded,
		RecordsKept: res.RecordsKept}
	if errors.Is(err, executordomain.ErrNotFound) {
		return out, d.notHeld(ctx, t, err)
	}
	if err != nil {
		return out, err
	}
	if res.Outcome == statelog.OutcomeApplied {
		d.announce(ctx, types.SeatMemoryDeleted{AgentHandle: t.Handle, Harness: t.Harness, Path: t.Path,
			Entry: t.Entry, Place: t.Place, By: by.Name, ByKind: string(by.Kind), OperatorID: by.OperatorID,
			Position: res.Position.String(), RecordsKept: res.RecordsKept})
	}
	return out, nil
}

// notHeld names the part of t the seat's harness did not hold, read again
// at once, so the refusal says what to check. A read that fails names the
// part the writer's own refusal implies: the entry where one was named.
func (d seatMemoryDelete) notHeld(ctx context.Context, t builtin.SeatMemoryTarget, writeErr error) error {
	part := builtin.SeatMemoryFile
	switch {
	case t.Place:
		part = builtin.SeatMemoryPlace
	case t.Entry != "":
		part = builtin.SeatMemoryEntry
	}
	read, err := d.reads.HarnessSet(ctx, t.Handle, t.Harness, statelog.Freshness{Level: statelog.ReadLinearizable})
	switch {
	case err != nil:
		log.WarnContext(ctx, "seat_memory_delete_unread", "seat", t.Handle, "harness", t.Harness,
			"error", err.Error(), "detail", "the delete found nothing to delete: "+writeErr.Error())
	case len(read.Set.Files) == 0 && len(read.Set.Places) == 0:
		part = builtin.SeatMemoryHarness
	case t.Place:
	case !slices.ContainsFunc(read.Set.Files, func(f executordomain.HarnessFile) bool { return f.Path == t.Path }):
		part = builtin.SeatMemoryFile
	}
	return &builtin.SeatMemoryNotHeld{Part: part}
}

// announceSeatMemoryDeleted publishes a delete whose record landed, best
// effort: the record is the delete, and a missing feed row is not a lost one.
func (e *Engine) announceSeatMemoryDeleted(ctx context.Context, ev types.SeatMemoryDeleted) {
	ev.RoleName = ev.AgentHandle
	if c := e.Company(); c != nil && c.Org != nil {
		if seat := c.Org.AgentSeatByHandle(ev.AgentHandle); seat != nil {
			ev.RoleName = seat.Name
			if id, ok := c.Org.AgentIDFor(seat); ok {
				ev.Agent = id.String()
			}
		}
	}
	published := events.New(ev, events.TraceContext{})
	published.Source = ev.RoleName
	if err := e.backends.Queue.Publish(ctx, topics.Event(published.Type), published); err != nil {
		log.WarnContext(ctx, "seat_memory_deleted_not_announced", "seat", ev.AgentHandle, "error", err.Error(),
			"detail", "the delete itself is recorded; the feed has no row for it")
	}
}
