package kv

import (
	"context"
	"fmt"
	"strconv"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- where the company's files are ----------------------------------------- //

// The record of internal/coord's objectbackends.go, a positions-register class of its own over [entryClass] with its
// one entry.

var objectBackendsClass = entryClass[coord.ObjectBackends]{
	name:   "where the company's files are",
	filter: coord.DocumentFilter(coord.ObjectBackendsClass),
	key:    coord.ObjectBackendsEntryKey,
	entry:  coord.ObjectBackendsEntryOf,
	stored: func(b coord.ObjectBackends, _ string, version uint64) coord.ObjectBackends {
		b.Version = version
		return b
	},
}

// objectBackendsEntry is the class's one entry, as its key names it.
func objectBackendsEntry() string {
	entry, _ := coord.ObjectBackendsEntryOf(coord.ObjectBackendsKey())
	return entry
}

// ObjectBackends reads where the company's files are.
func (f *FleetStore) ObjectBackends(ctx context.Context) (coord.ObjectBackends, bool, error) {
	return objectBackendsClass.read(ctx, f, objectBackendsEntry())
}

// SetObjectBackends writes where they are at the version it was read at.
func (f *FleetStore) SetObjectBackends(ctx context.Context, b coord.ObjectBackends) (coord.ObjectBackends, bool, error) {
	if err := b.Validate(); err != nil {
		return coord.ObjectBackends{}, false, err
	}
	if b.Version == 0 {
		return objectBackendsClass.create(ctx, f, objectBackendsEntry(), b)
	}
	return objectBackendsClass.update(ctx, f, objectBackendsEntry(), b, b.Version)
}

// WatchObjectBackends streams where they are, the marker, then every write.
func (f *FleetStore) WatchObjectBackends(ctx context.Context) (<-chan coord.ObjectBackendsUpdate, error) {
	return watchEntries(ctx, f, objectBackendsClass,
		func(v *coord.ObjectBackends, _ string, current bool) coord.ObjectBackendsUpdate {
			return coord.ObjectBackendsUpdate{Backends: v, Current: current}
		})
}

// ObjectBackendsStand writes the version it is asked about under a key of its own, which the leader takes only while
// the record is at that version, and only with most of the members.
func (f *FleetStore) ObjectBackendsStand(ctx context.Context, version uint64) (bool, error) {
	if version == 0 {
		return false, nil
	}
	h, ok := f.positions.(besideWriter)
	if !ok {
		return false, fmt.Errorf("coord/kv: %s is not a bucket settled where it was opened, so nothing in it is "+
			"written while something else stands", f.positions.Bucket())
	}
	err := h.updateWhile(ctx, coord.ObjectBackendsStandKey(), []byte(strconv.FormatUint(version, 10)),
		coord.ObjectBackendsKey(), version)
	switch {
	case err != nil && lostUpdateRace(err):
		return false, nil
	case err != nil:
		return false, unavailable("ask whether the company's files are still where they were", err)
	}
	return true, nil
}

// besideWriter is a bucket that writes one entry on the condition that another stands ([settledBucket.updateWhile]).
type besideWriter interface {
	updateWhile(ctx context.Context, key string, value []byte, of string, revision uint64) error
}
