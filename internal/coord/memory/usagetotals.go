package memory

import (
	"context"
	"maps"

	"github.com/crewlet/crewlet/internal/coord"
)

// AgreeUsageTotals records each unrecorded entry and answers the series.
func (f *Fleet) AgreeUsageTotals(_ context.Context, proposed coord.UsageTotalsSeries) (coord.UsageTotalsSeries, error) {
	if err := proposed.Validate(); err != nil {
		return coord.UsageTotalsSeries{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := proposed
	for _, slot := range []struct {
		entry string
		mark  *coord.UsageTotalsMark
	}{{coord.UsageTotalsSourceEntry, &out.Source}, {coord.UsageTotalsEpochEntry, &out.Epoch}} {
		if held, found := f.usageTotals[slot.entry]; found {
			held.Totals = maps.Clone(held.Totals)
			*slot.mark = held
			continue
		}
		if f.usageTotals == nil {
			f.usageTotals = map[string]coord.UsageTotalsMark{}
		}
		f.version++
		slot.mark.MintedAt, slot.mark.Version = slot.mark.MintedAt.UTC(), f.version
		f.usageTotals[slot.entry] = *slot.mark
	}
	return out, nil
}

// RenewUsageTotalsEpoch replaces the epoch.
func (f *Fleet) RenewUsageTotalsEpoch(_ context.Context, next coord.UsageTotalsMark) (string, error) {
	if err := coord.ValidateUsageTotalsMark(coord.UsageTotalsEpochEntry, next); err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.usageTotals == nil {
		f.usageTotals = map[string]coord.UsageTotalsMark{}
	}
	previous := f.usageTotals[coord.UsageTotalsEpochEntry].Value
	f.version++
	next.MintedAt, next.Version = next.MintedAt.UTC(), f.version
	f.usageTotals[coord.UsageTotalsEpochEntry] = next
	return previous, nil
}

// SetUsageTotalsEpoch writes the epoch entry at the version it was read at.
func (f *Fleet) SetUsageTotalsEpoch(_ context.Context, next coord.UsageTotalsMark) (coord.UsageTotalsMark, bool, error) {
	if err := coord.ValidateUsageTotalsMark(coord.UsageTotalsEpochEntry, next); err != nil {
		return coord.UsageTotalsMark{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.usageTotals[coord.UsageTotalsEpochEntry].Version != next.Version {
		return coord.UsageTotalsMark{}, false, nil
	}
	if f.usageTotals == nil {
		f.usageTotals = map[string]coord.UsageTotalsMark{}
	}
	f.version++
	next.MintedAt, next.Version = next.MintedAt.UTC(), f.version
	next.Totals = maps.Clone(next.Totals)
	f.usageTotals[coord.UsageTotalsEpochEntry] = next
	return next, true, nil
}
