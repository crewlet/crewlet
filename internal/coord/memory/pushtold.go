package memory

import (
	"context"
	"maps"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- what people were told on their devices ------------------------------ //

// The model retries' class machinery (modelrecords.go), keyed by the person's
// id. A record's maps are copied on the way in and out, as an encoding does.

func newPushTold() entryRecords[coord.PushTold, coord.PushTold] {
	return entryRecords[coord.PushTold, coord.PushTold]{
		stamp: func(v coord.PushTold, version uint64) coord.PushTold {
			v.Version = version
			return copyPushTold(v)
		},
		update: func(v *coord.PushTold, _ string, _ bool) coord.PushTold {
			if v == nil {
				return coord.PushTold{}
			}
			return *v
		},
	}
}

func copyPushTold(v coord.PushTold) coord.PushTold {
	v.Dated, v.Marked = cloneTold(v.Dated), cloneTold(v.Marked)
	return v
}

func cloneTold[V any](told map[string]map[string]V) map[string]map[string]V {
	out := maps.Clone(told)
	for source, entries := range out {
		out[source] = maps.Clone(entries)
	}
	return out
}

// ListPushTold returns every person's record, ordered by person.
func (f *Fleet) ListPushTold(context.Context) ([]coord.PushTold, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	all := f.pushTold.sortedLocked()
	for i := range all {
		all[i] = copyPushTold(all[i])
	}
	return all, nil
}

// PutPushTold writes t at t.Version, zero for a person who has no record.
func (f *Fleet) PutPushTold(_ context.Context, t coord.PushTold) (coord.PushTold, bool, error) {
	if err := t.Validate(); err != nil {
		return coord.PushTold{}, false, err
	}
	if err := holdRecord(coord.PushToldKey(t.Person), t, coord.SmallValueBytes); err != nil {
		return coord.PushTold{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pushTold.records[t.Person].Version != t.Version {
		return coord.PushTold{}, false, nil
	}
	return copyPushTold(f.pushTold.storeLocked(f, t.Person, t)), true, nil
}

// DeletePushTold removes t where it still holds at t.Version.
func (f *Fleet) DeletePushTold(_ context.Context, t coord.PushTold) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	held, ok := f.pushTold.records[t.Person]
	if !ok || t.Version == 0 || held.Version != t.Version {
		return false, nil
	}
	f.pushTold.removeLocked(t.Person)
	return true, nil
}
