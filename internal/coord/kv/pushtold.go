package kv

import (
	"context"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- what people were told on their devices ------------------------------ //

// One record per person with a device, filed in the positions register under a
// class of its own: see internal/coord's pushtold.go. The model retries' verbs
// (modelrecords.go), over the person's id.

var pushToldClass = entryClass[coord.PushTold]{
	name:   "what people were told on their devices",
	filter: coord.DocumentFilter(coord.PushToldClass),
	key:    coord.PushToldKey,
	entry:  coord.PushToldEntryOf,
	stored: func(t coord.PushTold, person string, version uint64) coord.PushTold {
		t.Person, t.Version = person, version
		return t
	},
}

// ListPushTold returns every person's record, ordered by person.
func (f *FleetStore) ListPushTold(ctx context.Context) ([]coord.PushTold, error) {
	return pushToldClass.list(ctx, f)
}

// PutPushTold writes t at t.Version, zero for a person who has no record.
func (f *FleetStore) PutPushTold(ctx context.Context, t coord.PushTold) (coord.PushTold, bool, error) {
	if err := t.Validate(); err != nil {
		return coord.PushTold{}, false, err
	}
	if t.Version == 0 {
		return pushToldClass.create(ctx, f, t.Person, t)
	}
	return pushToldClass.update(ctx, f, t.Person, t, t.Version)
}

// DeletePushTold removes t where it still holds at t.Version.
func (f *FleetStore) DeletePushTold(ctx context.Context, t coord.PushTold) (bool, error) {
	return pushToldClass.remove(ctx, f, t.Person, t.Version)
}
