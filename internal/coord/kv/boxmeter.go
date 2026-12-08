package kv

import (
	"context"
	"strconv"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the box meter's shards -------------------------------------------- //

// boxMeterClass is the box meter's shards, one entry per shard number.
var boxMeterClass = entryClass[coord.BoxMeterShard]{
	name:   "the box meter",
	filter: coord.DocumentFilter(coord.BoxMeterClass),
	key:    coord.BoxMeterEntryKey,
	entry:  coord.BoxMeterEntryOf,
	stored: func(s coord.BoxMeterShard, entry string, version uint64) coord.BoxMeterShard {
		s.Shard, _ = strconv.Atoi(entry)
		s.Version = version
		for i := range s.Boxes {
			s.Boxes[i].Sampled, s.Boxes[i].Gone = s.Boxes[i].Sampled.UTC(), s.Boxes[i].Gone.UTC()
		}
		return s
	},
}

// BoxMeterShard is shard's value, the empty shard at version 0 where none is
// kept: read from the stream leader, so no read answers less than a write
// already acknowledged.
func (f *FleetStore) BoxMeterShard(ctx context.Context, shard int) (coord.BoxMeterShard, error) {
	empty := coord.BoxMeterShard{Shard: shard}
	if err := empty.Validate(); err != nil {
		return coord.BoxMeterShard{}, err
	}
	s, found, err := boxMeterClass.read(ctx, f, strconv.Itoa(shard))
	switch {
	case err != nil:
		return coord.BoxMeterShard{}, err
	case !found:
		return empty, nil
	}
	return s, nil
}

// PutBoxMeterShard writes s at the version it was read at (0 creates it),
// false where another write landed first.
func (f *FleetStore) PutBoxMeterShard(ctx context.Context, s coord.BoxMeterShard) (coord.BoxMeterShard, bool, error) {
	if err := s.Validate(); err != nil {
		return coord.BoxMeterShard{}, false, err
	}
	entry := strconv.Itoa(s.Shard)
	if s.Version == 0 {
		return boxMeterClass.create(ctx, f, entry, s)
	}
	return boxMeterClass.update(ctx, f, entry, s, s.Version)
}
