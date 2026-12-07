package coordtest

import (
	"errors"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- operator limits ------------------------------------------------------ //

var operatorLimitsCases = []fleetCase{{
	// ONE RECORD, WRITTEN AT THE VERSION READ: two operate calls that both
	// read the limits must not both write theirs, and limits no company
	// could be held to are refused before anything is stored.
	name: "the operator limits are written once and rewritten only at their version",
	fn: func(h *fleetHarness) {
		if _, found, err := h.f.OperatorLimits(h.ctx); err != nil || found {
			h.t.Fatalf("an empty store reads limits found=%t (%v)", found, err)
		}
		people, seats := 50, 10
		stored, ok, err := h.f.SetOperatorLimits(h.ctx, coord.OperatorLimits{
			MaxPeople: &people, MaxAgentSeats: &seats, SetAt: h.now()})
		if err != nil || !ok || stored.Version == 0 || *stored.MaxPeople != 50 {
			h.t.Fatalf("SetOperatorLimits = (%+v, %v, %v)", stored, ok, err)
		}
		if _, again, againErr := h.f.SetOperatorLimits(h.ctx, coord.OperatorLimits{
			MaxPeople: &people, SetAt: h.now()}); againErr != nil || again {
			h.t.Fatalf("a write that read no limits wrote over them: (%v, %v)", again, againErr)
		}
		fewer := 20
		moved := stored
		moved.MaxPeople, moved.MaxAgentSeats = &fewer, nil
		written, ok, err := h.f.SetOperatorLimits(h.ctx, moved)
		if err != nil || !ok || written.Version == stored.Version || written.MaxAgentSeats != nil {
			h.t.Fatalf("SetOperatorLimits at its version = (%+v, %v, %v)", written, ok, err)
		}
		if _, stale, staleErr := h.f.SetOperatorLimits(h.ctx, stored); staleErr != nil || stale {
			h.t.Fatalf("a write at a version that moved wrote: (%v, %v)", stale, staleErr)
		}
		held, found, err := h.f.OperatorLimits(h.ctx)
		if err != nil || !found || *held.MaxPeople != 20 || held.MaxAgentSeats != nil ||
			held.Version != written.Version {
			h.t.Fatalf("OperatorLimits = (%+v, %v, %v), want the last write", held, found, err)
		}
		none := 0
		bad := held
		bad.MaxPeople = &none
		if _, _, err := h.f.SetOperatorLimits(h.ctx, bad); !errors.Is(err, coord.ErrInvalidOperatorLimits) {
			h.t.Fatalf("a people limit of zero = %v, want it refused", err)
		}
	},
}, {
	// A STORAGE LIMIT RIDES THE RECORD with whether backups count, and one
	// below zero or past a pebibyte is refused before anything is stored.
	name: "the operator limits carry a storage limit and refuse one no store could hold",
	fn: func(h *fleetHarness) {
		gib := int64(1 << 30)
		stored, ok, err := h.f.SetOperatorLimits(h.ctx, coord.OperatorLimits{MaxStorageBytes: &gib,
			StorageCountsBackups: true, SetAt: h.now()})
		if err != nil || !ok || stored.MaxStorageBytes == nil || *stored.MaxStorageBytes != gib ||
			!stored.StorageCountsBackups {
			h.t.Fatalf("SetOperatorLimits = (%+v, %v, %v)", stored, ok, err)
		}
		for _, bad := range []int64{-1, coord.MaxStorageLimit + 1} {
			next := stored
			next.MaxStorageBytes = &bad
			if _, _, err := h.f.SetOperatorLimits(h.ctx, next); !errors.Is(err, coord.ErrInvalidOperatorLimits) {
				h.t.Errorf("a storage limit of %d = %v, want it refused", bad, err)
			}
		}
	},
}, {
	// THE LAST COUNT IS THE ANSWER, whoever counted: the duty moves between
	// data nodes, and every node's object store reads the latest.
	name: "the storage count is replaced by each count and refuses one nobody could read",
	fn: func(h *fleetHarness) {
		if _, found, err := h.f.StorageCount(h.ctx); err != nil || found {
			h.t.Fatalf("an empty store reads a count found=%t (%v)", found, err)
		}
		east := time.FixedZone("east", 3600)
		for _, c := range []coord.StorageCount{
			{Node: "node-a", Bytes: 10, CountedAt: h.now().In(east)},
			{Node: "node-b", Bytes: 20, BackupBytes: 5, CountedAt: h.now().Add(time.Minute).In(east)},
		} {
			if err := h.f.RecordStorageCount(h.ctx, c); err != nil {
				h.t.Fatalf("RecordStorageCount(%+v) = %v", c, err)
			}
		}
		got, found, err := h.f.StorageCount(h.ctx)
		if err != nil || !found || got.Node != "node-b" || got.Bytes != 20 || got.BackupBytes != 5 ||
			got.CountedAt.Location() != time.UTC {
			h.t.Fatalf("StorageCount = (%+v, %v, %v), want node-b's count in UTC", got, found, err)
		}
		for _, bad := range []coord.StorageCount{
			{Bytes: 1, CountedAt: h.now()},
			{Node: "a", Bytes: -1, CountedAt: h.now()},
			{Node: "a", Bytes: 1},
		} {
			if err := h.f.RecordStorageCount(h.ctx, bad); !errors.Is(err, coord.ErrInvalidStorageCount) {
				h.t.Errorf("RecordStorageCount(%+v) = %v, want it refused", bad, err)
			}
		}
	},
}}
