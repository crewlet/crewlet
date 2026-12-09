package kv

import (
	"context"
	"fmt"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the usage totals series ----------------------------------------------- //

// The series the usage totals are counted in, a positions-register class of
// its own (internal/coord's usagetotals.go) with two entries.
var usageTotalsClass = entryClass[coord.UsageTotalsMark]{
	name:   "the usage totals series",
	filter: coord.DocumentFilter(coord.UsageTotalsClass),
	key:    coord.UsageTotalsEntryKey,
	entry:  coord.UsageTotalsEntryOf,
	stored: func(m coord.UsageTotalsMark, _ string, version uint64) coord.UsageTotalsMark {
		m.MintedAt, m.Version = m.MintedAt.UTC(), version
		return m
	},
}

// AgreeUsageTotals records each unrecorded entry and answers the series.
func (f *FleetStore) AgreeUsageTotals(ctx context.Context, proposed coord.UsageTotalsSeries) (
	coord.UsageTotalsSeries, error) {
	if err := proposed.Validate(); err != nil {
		return coord.UsageTotalsSeries{}, err
	}
	source, err := f.agreeUsageTotalsMark(ctx, coord.UsageTotalsSourceEntry, proposed.Source)
	if err != nil {
		return coord.UsageTotalsSeries{}, err
	}
	epoch, err := f.agreeUsageTotalsMark(ctx, coord.UsageTotalsEpochEntry, proposed.Epoch)
	if err != nil {
		return coord.UsageTotalsSeries{}, err
	}
	return coord.UsageTotalsSeries{Source: source, Epoch: epoch}, nil
}

// agreeUsageTotalsMark answers one entry as recorded, creating it first where
// none is: a create that loses to another node's reads the winner back.
func (f *FleetStore) agreeUsageTotalsMark(ctx context.Context, entry string,
	proposed coord.UsageTotalsMark) (coord.UsageTotalsMark, error) {
	var agreed coord.UsageTotalsMark
	settled, err := casRetry(ctx, &f.positionTrips, "agree the usage totals "+entry, func() (bool, error) {
		held, found, err := usageTotalsClass.read(ctx, f, entry)
		switch {
		case err != nil:
			return false, err
		case found:
			agreed = held
			if invalid := coord.ValidateUsageTotalsMark(entry, held); invalid != nil {
				// THE REMEDY A RESTORE BY HAND USES (docs/guides/backup.md):
				// purged, the entry is minted again by the next read.
				return true, fmt.Errorf("%w; purge it and the next read mints one: nats kv purge %s %s",
					invalid, f.positions.Bucket(), coord.UsageTotalsEntryKey(entry))
			}
			return true, nil
		}
		created, ok, err := usageTotalsClass.create(ctx, f, entry, proposed)
		agreed = created
		return ok, err
	})
	switch {
	case err != nil:
		return coord.UsageTotalsMark{}, err
	case !settled:
		return coord.UsageTotalsMark{}, contended("AgreeUsageTotals", entry)
	}
	return agreed, nil
}

// RenewUsageTotalsEpoch replaces the epoch at the version it read.
func (f *FleetStore) RenewUsageTotalsEpoch(ctx context.Context, next coord.UsageTotalsMark) (string, error) {
	entry := coord.UsageTotalsEpochEntry
	if err := coord.ValidateUsageTotalsMark(entry, next); err != nil {
		return "", err
	}
	var previous string
	settled, err := casRetry(ctx, &f.positionTrips, "renew the usage totals epoch", func() (bool, error) {
		held, found, err := usageTotalsClass.read(ctx, f, entry)
		if err != nil {
			return false, err
		}
		var ok bool
		if found {
			_, ok, err = usageTotalsClass.update(ctx, f, entry, next, held.Version)
		} else {
			_, ok, err = usageTotalsClass.create(ctx, f, entry, next)
		}
		previous = held.Value
		return ok, err
	})
	switch {
	case err != nil:
		return "", err
	case !settled:
		return "", contended("RenewUsageTotalsEpoch", entry)
	}
	return previous, nil
}

// SetUsageTotalsEpoch writes the epoch entry at the version it was read at.
func (f *FleetStore) SetUsageTotalsEpoch(ctx context.Context, next coord.UsageTotalsMark) (
	coord.UsageTotalsMark, bool, error) {
	if err := coord.ValidateUsageTotalsMark(coord.UsageTotalsEpochEntry, next); err != nil {
		return coord.UsageTotalsMark{}, false, err
	}
	if next.Version == 0 {
		return usageTotalsClass.create(ctx, f, coord.UsageTotalsEpochEntry, next)
	}
	return usageTotalsClass.update(ctx, f, coord.UsageTotalsEpochEntry, next, next.Version)
}
