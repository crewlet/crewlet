package kv

import (
	"context"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- operator limits ------------------------------------------------------ //

// The company's one record of operator limits, a positions-register class of
// its own (internal/coord's operatorlimits.go), over [entryClass] with its one
// entry.

var operatorLimitsClass = entryClass[coord.OperatorLimits]{
	name:   "the operator limits",
	filter: coord.DocumentFilter(coord.OperatorLimitsClass),
	key:    coord.OperatorLimitsEntryKey,
	entry:  coord.OperatorLimitsEntryOf,
	stored: func(l coord.OperatorLimits, _ string, version uint64) coord.OperatorLimits {
		l = l.UTC()
		l.Version = version
		return l
	},
}

// operatorLimitsEntry is the class's one entry, as its key names it.
func operatorLimitsEntry() string {
	entry, _ := coord.OperatorLimitsEntryOf(coord.OperatorLimitsKey())
	return entry
}

// OperatorLimits reads the company's operator limits.
func (f *FleetStore) OperatorLimits(ctx context.Context) (coord.OperatorLimits, bool, error) {
	return operatorLimitsClass.read(ctx, f, operatorLimitsEntry())
}

// SetOperatorLimits writes the limits at the version they were read at.
func (f *FleetStore) SetOperatorLimits(
	ctx context.Context, l coord.OperatorLimits,
) (coord.OperatorLimits, bool, error) {
	if err := l.Validate(); err != nil {
		return coord.OperatorLimits{}, false, err
	}
	if l.Version == 0 {
		return operatorLimitsClass.create(ctx, f, operatorLimitsEntry(), l)
	}
	return operatorLimitsClass.update(ctx, f, operatorLimitsEntry(), l, l.Version)
}

// WatchOperatorLimits streams the record, the marker, then every write.
func (f *FleetStore) WatchOperatorLimits(ctx context.Context) (<-chan coord.OperatorLimitsUpdate, error) {
	return watchEntries(ctx, f, operatorLimitsClass,
		func(v *coord.OperatorLimits, _ string, current bool) coord.OperatorLimitsUpdate {
			return coord.OperatorLimitsUpdate{Limits: v, Current: current}
		})
}
